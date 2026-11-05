#!/bin/bash
# mkrepo.sh — create the KopiaBrowser test repository (prompts/design.md P0).
#
# Creates a filesystem-backed kopia repository with a deterministic fixture
# tree and exactly three snapshots with documented edits between them.
# Idempotent: if a completed test repo already exists, exits 0 without
# touching it. Use rmrepo.sh to remove and rebuild.
#
# Layout produced under /tmp/kopiabrowser-testrepo:
#   repo/           kopia repository (filesystem backend)
#   config          kopia config file (pass via --config-file / KOPIA_CONFIG)
#   cache/          kopia cache directory
#   logs/           kopia CLI logs
#   source/         the snapshotted fixture tree (see tools/README.md)
#   bin/kopia       kopia CLI built from the kopia fork module pinned in gokopiafp/go.mod
#                   (or a copy of $KOPIA_BIN when that is set: the VM, prompts/123,
#                   has no Go toolchain and uses the deployed CLI instead)
#   snapshots.json  `kopia snapshot list --json` output (manifest IDs for tests)
#   .complete       marker: repo fully built

set -euo pipefail

TESTREPO=/tmp/kopiabrowser-testrepo
REPOROOT="$(cd "$(dirname "$0")/.." && pwd)"

export GOMODCACHE="${GOMODCACHE:-/Users/rjkroege/.go-mod}"
export KOPIA_PASSWORD=test-password
export KOPIA_LOG_DIR="$TESTREPO/logs"
export KOPIA_CHECK_FOR_UPDATES=false

CONFIG="$TESTREPO/config"
KOPIA="$TESTREPO/bin/kopia"
SRC="$TESTREPO/source"

if [ -f "$TESTREPO/.complete" ]; then
    echo "mkrepo: $TESTREPO already complete; nothing to do (rmrepo.sh to rebuild)."
    exit 0
fi

echo "mkrepo: (re)building $TESTREPO"
rm -rf "$TESTREPO"
mkdir -p "$TESTREPO/bin" "$TESTREPO/logs" "$TESTREPO/cache"

# ---------------------------------------------------------------- kopia CLI
# The CLI is the exact kopia the extension links against: the rjkroege/kopia
# fork version that gokopiafp/go.mod's replace pins (prompts/112). It is built
# inside that module's cache directory, with the fork's own go.mod, because
# gokopiafp's go.sum only covers the packages the library imports, not the CLI's.
if [ -n "${KOPIA_BIN:-}" ]; then
    # prompts/123: tools/vm/make-repo.sh runs this on the guest, which has no
    # Go toolchain, with the kopia CLI that tools/vm/deploy.sh copied there.
    echo "mkrepo: using $KOPIA_BIN ($("$KOPIA_BIN" --version | head -1))"
    cp "$KOPIA_BIN" "$KOPIA"
else
    KOPIA_MOD=$(cd "$REPOROOT/gokopiafp" && go mod download github.com/kopia/kopia &&
        go list -m -f '{{.Dir}}' github.com/kopia/kopia)
    echo "mkrepo: building kopia from $KOPIA_MOD..."
    (cd "$KOPIA_MOD" && go build -o "$KOPIA" .)
fi

kopia() { "$KOPIA" --config-file="$CONFIG" "$@"; }

# ------------------------------------------------- deterministic content gen
# genbytes SIZE SEED OUTFILE: SIZE bytes, fully determined by SEED.
genbytes() {
    local key
    key=$(printf '%s' "$2" | shasum -a 256 | cut -c1-32)
    head -c "$1" /dev/zero |
        openssl enc -aes-128-ctr -K "$key" -iv 00000000000000000000000000000000 -nosalt >"$3"
}

# ------------------------------------------------------------- fixture tree
echo "mkrepo: populating fixture tree..."
mkdir -p "$SRC/media" "$SRC/docs/notes/日本語" "$SRC/code/src" "$SRC/code/build"

printf 'KopiaBrowser test fixture. See tools/README.md in the source repo.\n' >"$SRC/README.txt"
: >"$SRC/empty.txt" # 0-byte file
ln -s README.txt "$SRC/link-to-readme"

# one large "media asset" (64 MiB) to exercise ranged reads
genbytes $((64 * 1024 * 1024)) media-bigasset "$SRC/media/bigasset.bin"

# 30 "photos", 10 KiB .. ~50 KiB, deterministic
for i in $(seq -w 1 30); do
    genbytes $((10240 + 10#$i * 1370)) "photo-$i" "$SRC/media/photo-$i.jpg"
done

# 10 notes (text)
for i in $(seq -w 1 10); do
    printf 'meeting notes %s\nline two of note %s\n' "$i" "$i" >"$SRC/docs/notes/meeting-$i.md"
done
printf 'unicode filename fixture\n' >"$SRC/docs/notes/日本語/ファイル.txt"
printf 'umlaut fixture\n' >"$SRC/docs/notes/über-notes.txt"

# binary "report" (1 MiB) and build artifact (5 MiB)
genbytes $((1024 * 1024)) docs-report "$SRC/docs/report.pdf"
genbytes $((5 * 1024 * 1024)) code-artifact "$SRC/code/build/artifact.bin"

# 10 small "source" files
for i in $(seq -w 1 10); do
    printf 'package src\n\n// file %s\nfunc F%s() int { return %s }\n' "$i" "$i" "$i" >"$SRC/code/src/file$i.go"
done

# item metadata (prompts/112): an xattr, a Finder tag, an executable, and an
# old-style .nib bundle (a directory whose FinderInfo has kHasBundle). The
# fork's default policy captures xattrs, flags and birth time.
mkdir -p "$SRC/meta/English.lproj/MainMenu.nib"
printf 'has an xattr\n' >"$SRC/meta/xattr.txt"
xattr -w org.example.fixture "fixture value" "$SRC/meta/xattr.txt"
printf 'tagged red\n' >"$SRC/meta/tagged.txt"
# the binary plist Finder writes for the single tag "Red" (colour 6)
tags=$(printf '<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><array><string>Red\n6</string></array></plist>' |
    plutil -convert binary1 -o - - | xxd -p | tr -d '\n')
xattr -wx com.apple.metadata:_kMDItemUserTags "$tags" "$SRC/meta/tagged.txt"
printf '#!/bin/sh\necho fixture\n' >"$SRC/meta/run.sh"
chmod 0755 "$SRC/meta/run.sh"
for f in classes info keyedobjects; do
    printf '%s.nib of the fixture bundle\n' "$f" >"$SRC/meta/English.lproj/MainMenu.nib/$f.nib"
done
# FinderInfo: 32 bytes, kHasBundle (0x2000) in the Finder flags at offset 8
xattr -wx com.apple.FinderInfo 0000000000000000200000000000000000000000000000000000000000000000 \
    "$SRC/meta/English.lproj/MainMenu.nib"

nfiles=$(find "$SRC" -type f | wc -l | tr -d ' ')
if [ "$nfiles" -lt 50 ]; then
    echo "mkrepo: FIXTURE BUG: only $nfiles files (need >=50)" >&2
    exit 1
fi
echo "mkrepo: fixture has $nfiles files"

# ------------------------------------------------------------- repository
echo "mkrepo: creating repository..."
kopia repository create filesystem \
    --path="$TESTREPO/repo" \
    --cache-directory="$TESTREPO/cache" \
    --override-username=test --override-hostname=kopiabrowser \
    --no-progress

# -------------------------------------------------- snapshot 1: initial tree
echo "mkrepo: snapshot 1 (initial tree)"
kopia snapshot create "$SRC" --no-progress

# ---------------------------------------- edit A (documented in tools/README.md)
printf 'appended after snapshot 1\n' >>"$SRC/docs/notes/meeting-01.md"
printf 'package src\n\n// added after snapshot 1\nfunc NewFeature() {}\n' >"$SRC/code/src/newfeature.go"
rm "$SRC/media/photo-30.jpg"

echo "mkrepo: snapshot 2 (edit A: modify meeting-01.md, add newfeature.go, delete photo-30.jpg)"
kopia snapshot create "$SRC" --no-progress

# ---------------------------------------- edit B (documented in tools/README.md)
mv "$SRC/docs/report.pdf" "$SRC/docs/report-final.pdf"
mkdir -p "$SRC/docs/archive"
printf 'archived after snapshot 2\n' >"$SRC/docs/archive/old.txt"
genbytes $((10240 + 5 * 1370)) photo-05-v2 "$SRC/media/photo-05.jpg"

echo "mkrepo: snapshot 3 (edit B: rename report.pdf, add docs/archive/old.txt, rewrite photo-05.jpg)"
kopia snapshot create "$SRC" --no-progress

# ------------------------------------------------------------------ record
kopia snapshot list --json "$SRC" >"$TESTREPO/snapshots.json"
count=$(grep -c '"id"' "$TESTREPO/snapshots.json" || true)
echo "mkrepo: $count snapshot manifests recorded in $TESTREPO/snapshots.json"

touch "$TESTREPO/.complete"
echo "mkrepo: done. Config: $CONFIG  Source: $SRC"
echo "mkrepo: inspect with: KOPIA_PASSWORD=test-password $KOPIA --config-file=$CONFIG snapshot list"
