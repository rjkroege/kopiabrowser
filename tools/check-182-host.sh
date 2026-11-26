#!/bin/bash
# prompts/182, read-only host check: are the "software" domain's .utm bundles
# reported as packages or as plain folders, and what does the system see
# for them? Reads metadata only. It never lists a dataless directory, opens
# a member file, or takes a coordinated read, so nothing is materialized.
#
#   tools/check-182-host.sh [OUTDIR]     (default: a fresh mktemp -d)
#
# 1. store: kvdump on a cp -c clone of the domain's store.bbolt (prompts/122):
#    the virtual-machines folder's children (do the .utm records carry
#    packageType?), and the records registered under each .utm (members
#    fileproviderd knows as separate items).
# 2. fs: stat flags of each .utm root, SF_DATALESS (0x40000000) or not. The
#    members are stat'ed only when the root is not dataless.
# 3. URL resource values of each .utm root: contentType, isPackage,
#    isDirectory, ubiquitousItemDownloadingStatus (what QuickLook and Finder
#    see). Answered from metadata and fileproviderd, with no download.
# 4. QuickLook: whether a thumbnail or preview extension or generator for
#    .utm is installed (is it UTM's, or the system's?).
set -euo pipefail
cd "$(dirname "$0")/.."

DOMAIN_PREFIX=C67C81C8
FOLDER_ID=i5
OUT=${1:-$(mktemp -d "${TMPDIR:-/tmp}/check182.XXXXXX")}
mkdir -p "$OUT"
GC="$HOME/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/domains"

dom=$(ls "$GC" | grep "^$DOMAIN_PREFIX" | head -1)
[ -n "$dom" ] || { echo "no domain directory $DOMAIN_PREFIX* under $GC" >&2; exit 1; }
echo "domain $dom; output in $OUT"

echo "== 1. store (clone + kvdump) =="
(cd gokopiafp && go build -o "$OUT/kvdump" ./cmd/kvdump)
cp -c "$GC/$dom/store/store.bbolt" "$OUT/store.bbolt"
"$OUT/kvdump" -store "$OUT/store.bbolt" -children "$FOLDER_ID" > "$OUT/folder-children.ndjson"
/usr/bin/python3 - "$OUT/folder-children.ndjson" <<'PY' | tee "$OUT/utm-records.txt"
import json, sys
for line in open(sys.argv[1]):
    line = line.strip()
    if not line:
        continue
    r = json.loads(line)
    if r.get("name", "").endswith(".utm"):
        print(r.get("id"), r.get("type"), repr(r.get("name")), "packageType=%r" % r.get("packageType"))
PY
while read -r id _; do
  echo "-- children registered under $id"
  "$OUT/kvdump" -store "$OUT/store.bbolt" -children "$id" |
    /usr/bin/python3 -c 'import json,sys
for l in sys.stdin:
    l=l.strip()
    if l: r=json.loads(l); print(" ", r.get("id"), r.get("type"), repr(r.get("name")), "dirty=%s" % r.get("dirty", False))'
done < "$OUT/utm-records.txt" | tee "$OUT/utm-children.txt"
rm -f "$OUT/store.bbolt"

echo "== 2. fs flags =="
mnt=$(ls -d "$HOME"/Library/CloudStorage/KopiaBrowser-software* 2>/dev/null | head -1)
[ -n "$mnt" ] || { echo "no KopiaBrowser-software mount; skipping 2 and 3"; mnt=; }
if [ -n "$mnt" ]; then
  vm="$mnt/virtual-machines"
  # Listing virtual-machines itself is safe only if it isn't dataless.
  f=$(stat -f %Xf "$vm")
  if [ $(( (0x$f >> 30) & 1 )) = 1 ]; then
    echo "virtual-machines is dataless; not listing it"; mnt=
  fi
fi
if [ -n "$mnt" ]; then
  for p in "$vm"/*.utm; do
    f=$(stat -f %Xf "$p")
    dl=$(( (0x$f >> 30) & 1 ))
    echo "$(basename "$p"): flags=0x$f dataless=$dl"
    if [ "$dl" = 0 ]; then
      # A materialized root: stat'ing its members can't fault anything in.
      find "$p" -mindepth 1 -maxdepth 2 -exec stat -f '   %Xf %z %N' {} + 2>/dev/null | sed "s|$p/||"
    fi
  done | tee "$OUT/fs.txt"

  echo "== 3. URL resource values =="
  cat > "$OUT/rv.swift" <<'SWIFT'
import Foundation
for p in CommandLine.arguments.dropFirst() {
    let u = URL(fileURLWithPath: p)
    let keys: Set<URLResourceKey> = [.contentTypeKey, .isPackageKey, .isDirectoryKey,
                                     .ubiquitousItemDownloadingStatusKey, .isUbiquitousItemKey]
    do {
        let v = try u.resourceValues(forKeys: keys)
        print("\(u.lastPathComponent): contentType=\(v.contentType?.identifier ?? "nil") isPackage=\(v.isPackage.map(String.init) ?? "nil") isDirectory=\(v.isDirectory.map(String.init) ?? "nil") ubiquitous=\(v.isUbiquitousItem.map(String.init) ?? "nil") downloadingStatus=\(v.ubiquitousItemDownloadingStatus?.rawValue ?? "nil")")
    } catch {
        print("\(u.lastPathComponent): \(error)")
    }
}
SWIFT
  swift "$OUT/rv.swift" "$vm"/*.utm | tee "$OUT/resource-values.txt"
fi

echo "== 4. QuickLook extensions and generators for .utm =="
{
  echo "-- pluginkit thumbnail/preview extensions mentioning utm"
  pluginkit -m -v -p com.apple.quicklook.thumbnail 2>/dev/null | grep -i utm || echo "  (none)"
  pluginkit -m -v -p com.apple.quicklook.preview 2>/dev/null | grep -i utm || echo "  (none)"
  echo "-- qlmanage generators mentioning utm"
  qlmanage -m plugins 2>/dev/null | grep -i utm || echo "  (none)"
  echo "-- UTType for .utm"
  swift -e 'import UniformTypeIdentifiers; let t = UTType(filenameExtension: "utm"); print(t?.identifier ?? "nil", t.map { $0.conforms(to: .package) } ?? false)' 2>/dev/null || true
} | tee "$OUT/quicklook.txt"
