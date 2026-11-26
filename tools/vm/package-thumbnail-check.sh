#!/bin/bash
# Does showing an evicted package in Finder bring it back? (prompts/182)
# QuickLook's ThumbnailsAgent takes a coordinated read of a package root to
# draw its icon, and fileproviderd answers it by materializing the whole
# package ("forcing recursive materialize of demoted package").
#
#   tools/vm/package-thumbnail-check.sh prep        put t182/Thumb182.rtfd (TXT.rtf + 1 GB
#                                                   big.bin) in the KopiaTest mount, wait
#                                                   for the snapshot that has it
#   tools/vm/package-thumbnail-check.sh run MODE    evict it, then MODE, wait, report
#   tools/vm/package-thumbnail-check.sh stubtype    install /Applications/T182Type.app, which only
#                                                   exports org.liqui.t182.vm (.t182vm, a
#                                                   com.apple.package, declared like UTM's
#                                                   com.utmapp.utm) and has no QuickLook
#                                                   extension; needed for KIND=vm
#
# MODE: icon   open t182 in a Finder window in icon view (the reported case)
#       list   the same in list view
#       ql     qlmanage -t on the package (QuickLook directly, no Finder)
#       live   open t182 in icon view first, then evict while it shows (the host's
#              case: ThumbnailsAgent redraws the icon of the changed item)
#       coord  a coordinated read of the package root with NSFileCoordinator
#              (no options), what ThumbnailsAgent did on the host (options 0x1,
#              range full): tests fileproviderd's answer without depending on
#              what makes the thumbnailer read
#       none   do nothing (control: does anything else read it?)
#
# PASS when the package is still dataless 30 s later and fileproviderd
# logged no recursive materialize. Adds a snapshot to the fixture source;
# make vm-fixture restores it.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

SRC="test@kopiabrowser:$GUEST_TESTREPO/source"
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
# PKGSRC=cli: the package is written straight into the source tree and
# snapshotted by the kopia CLI, as an app writing on a real disk would (the
# host's .utm bundles). It then has no packageType xattr, and the mount
# reports it as a plain folder. The default puts it in through the mount
# (the writer), which records it as a package.
PKGSRC=${PKGSRC:-mount}
# KIND=vm: a .t182vm package laid out like a UTM bundle (config.plist,
# screenshot.png, Data/disk.img), of a type with no QuickLook extension,
# as .utm is on the host. The default, KIND=rtfd, is a .rtfd, which
# TextThumbnailExtension thumbnails without reading the package root
# (Update 2026-11-25).
KIND=${KIND:-rtfd}
if [ "$KIND" = vm ]; then
  EXT=t182vm
  BIG=Data/disk.img
else
  EXT=rtfd
  BIG=big.bin
fi
if [ "$PKGSRC" = cli ]; then
  DIR=t182cli
  NAME=${NAME:-ThumbCLI.$EXT}
else
  DIR=t182
  NAME=${NAME:-Thumb182.$EXT}
fi
PKG="$MNT/$DIR/$NAME"
# In /Applications, like UTM on the host (made no difference, 2026-11-26).
STUB_APP=/Applications/T182Type.app
WORK="$GUEST_TESTREPO/t182"
T="perl -e 'alarm 120; exec @ARGV'"

fail() { echo "PACKAGE-THUMBNAIL: FAIL: $*" >&2; exit 1; }

latest() {
  tools/vm/vkopia.sh snapshot list "$SRC" --json |
    /usr/bin/python3 -c 'import json,sys; m=json.load(sys.stdin); print(m[-1]["id"] if m else "")'
}

# 1 when the package is dataless (SF_DATALESS, 0x40000000), else 0: the root
# for a package item, the big member ($BIG) for a package reported as a
# folder. Each path component is only looked at when its parent isn't
# dataless, since a lookup in a dataless directory would materialize it.
dataless() {
  guest "isdl() { f=\$(stat -f %Xf \"\$1\") && echo \$(( (0x\$f >> 30) & 1 )); }
    p=$PKG; for c in '' \$(echo $BIG | tr / ' '); do
      p=\$p\${c:+/\$c}; [ \$(isdl \$p) = 1 ] && { echo 1; exit 0; }; done; echo 0"
}

# The members' state, one line each, without looking inside a dataless
# directory: flags (0x40000000 dataless) and size.
members() {
  guest "walk() { local f; f=\$(stat -f %Xf \"\$1\"); echo \"  0x\$f \${1#$PKG}\";
      [ -d \"\$1\" ] && [ \$(( (0x\$f >> 30) & 1 )) = 0 ] && for c in \"\$1\"/*; do [ -e \"\$c\" ] && walk \"\$c\"; done; return 0; }
    walk $PKG"
}

# A UTM-like bundle: small config and screenshot, a big disk image.
make_vm_bundle() {
  local stage=$1
  guest "cd $stage && mkdir Data &&
    printf '<?xml version=\"1.0\"?><plist version=\"1.0\"><dict><key>Name</key><string>t182</string></dict></plist>\n' >config.plist &&
    sips -s format png -z 64 64 /System/Library/CoreServices/CoreTypes.bundle/Contents/Resources/GenericDocumentIcon.icns --out screenshot.png >/dev/null &&
    head -c 1073741824 /dev/urandom >Data/disk.img"
}

stubtype() {
  guest "app=$STUB_APP; rm -rf \$app && mkdir -p \$app/Contents/MacOS &&
    printf '#!/bin/sh\nexit 0\n' >\$app/Contents/MacOS/T182Type && chmod +x \$app/Contents/MacOS/T182Type &&
    cat >\$app/Contents/Info.plist <<'PLIST'
<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<plist version=\"1.0\"><dict>
  <key>CFBundleIdentifier</key><string>org.liqui.t182type</string>
  <key>CFBundleName</key><string>T182Type</string>
  <key>CFBundleExecutable</key><string>T182Type</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>LSUIElement</key><true/>
  <key>UTExportedTypeDeclarations</key><array><dict>
    <key>UTTypeIdentifier</key><string>org.liqui.t182.vm</string>
    <key>UTTypeDescription</key><string>t182 test VM</string>
    <key>UTTypeConformsTo</key><array><string>com.apple.package</string></array>
    <key>UTTypeTagSpecification</key><dict><key>public.filename-extension</key><array><string>t182vm</string></array></dict>
  </dict></array>
  <key>CFBundleDocumentTypes</key><array><dict>
    <key>CFBundleTypeName</key><string>t182 test VM</string>
    <key>CFBundleTypeRole</key><string>Editor</string>
    <key>LSHandlerRank</key><string>Owner</string>
    <key>LSItemContentTypes</key><array><string>org.liqui.t182.vm</string></array>
  </dict></array>
</dict></plist>
PLIST
    $LSREGISTER -f \$app"
  guest "cat >/tmp/t182uti.swift <<'SWIFT'
import UniformTypeIdentifiers
let t = UTType(filenameExtension: \"t182vm\", conformingTo: .directory)
print(t?.identifier ?? \"nil\", t.map { \$0.conforms(to: .package) } ?? false)
SWIFT
    swiftc -o /tmp/t182uti /tmp/t182uti.swift 2>/dev/null && /tmp/t182uti" | tee /dev/stderr |
    grep -qx 'org.liqui.t182.vm true' || fail "t182vm doesn't resolve to a package type"
  echo "stub type registered"
}

prep() {
  guest "[ -f $GUEST_TESTREPO/.complete ]" || fail "no test repo on the guest; run make vm-fixture"
  guest "$T ls $MNT/README.txt >/dev/null" || fail "KopiaTest isn't mounted; run make vm-fixture"
  guest "for i in \$(seq 40); do pgrep -x KopiaWriter >/dev/null && exit 0; sleep 1; done; exit 1" ||
    fail "KopiaWriter isn't running: the mount would be read-only"

  # Each prep costs about 3 GB on the guest (staging copy, repository,
  # mount copy). A full disk makes reads fail with ETIMEDOUT while
  # fileproviderd logs ENOSPC (2026-11-26); make vm-fixture frees it.
  guest "[ \$(df -g /System/Volumes/Data | awk 'NR==2 {print \$4}') -ge 4 ]" ||
    fail "under 4 GB free on the guest; run make vm-fixture"
  local stage=$WORK/$NAME
  [ "$PKGSRC" = cli ] && stage=$GUEST_TESTREPO/source/$DIR/$NAME
  guest "rm -rf $WORK $stage && mkdir -p $WORK $stage"
  if [ "$KIND" = vm ]; then
    make_vm_bundle "$stage"
  else
    guest "cd $stage && printf '{\\\\rtf1 thumbnail check}\\n' >TXT.rtf && head -c 1073741824 /dev/urandom >big.bin"
  fi
  local before id=
  before=$(latest)
  if [ "$PKGSRC" = cli ]; then
    tools/vm/vkopia.sh snapshot create "$GUEST_TESTREPO/source" --no-progress >/dev/null
    # Polling runs every 15 min in the Provider; --poll-now asks for it now.
    guest "$GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now"
  else
    guest "$T mkdir -p $MNT/$DIR && $T ditto $stage $PKG"
  fi
  for i in $(seq 60); do
    sleep 5
    cur=$(latest)
    if [ -n "$cur" ] && [ "$cur" != "$before" ] &&
       tools/vm/vkopia.sh ls "$cur/$DIR" 2>/dev/null | grep -qx "$NAME"; then
      id=$cur
      break
    fi
  done
  [ -n "$id" ] || fail "no snapshot containing $DIR/$NAME within 300 s"
  echo "snapshot $id has $DIR/$NAME"
  if [ "$PKGSRC" = cli ]; then
    for i in $(seq 60); do
      guest "$T ls $MNT/$DIR 2>/dev/null | grep -qx $NAME" && { echo "mounted"; return; }
      sleep 5
    done
    fail "$DIR/$NAME didn't show up in the mount within 300 s"
  fi
}

# EVICT=hierarchy: the Evict custom action on the package's folder, as the
# user ran it on the host (prompts/182); it evicts what's evictable under the
# folder one item at a time. The default is FileManager.evictUbiquitousItem
# on the package (Finder's Remove Download).
evict() {
  if [ "${EVICT:-}" = hierarchy ]; then
    guest "$GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --evict-hierarchy $MNT/$DIR"
    for i in $(seq 30); do
      sleep 2
      [ "$(dataless)" = 1 ] && { echo "evicted (EvictHierarchy on $DIR)"; return; }
    done
    fail "EvictHierarchy on $DIR left the package materialized after 60 s"
  fi
  guest "cat >$WORK/evict.swift <<'SWIFT'
import Foundation
let u = URL(fileURLWithPath: CommandLine.arguments[1])
for tries in 1...60 {
    do { try FileManager.default.evictUbiquitousItem(at: u); print(\"evicted\"); exit(0) } catch {
        if tries == 60 { print(\"evict: \\(error)\"); exit(1) }
        Thread.sleep(forTimeInterval: 1)
    }
}
SWIFT
swift $WORK/evict.swift $PKG"
}

finder_show() {
  local view=$1
  ssh -o BatchMode=yes "$SSH_HOST" "perl -e 'alarm 60; exec @ARGV' osascript - '$DIR' '$view'" <<'APPLESCRIPT'
on run argv
  set d to (POSIX path of (path to home folder)) & "Library/CloudStorage/KopiaBrowser-KopiaTest/" & item 1 of argv
  tell application "Finder"
    activate
    close every window
    set w to make new Finder window to (POSIX file d as alias)
    if item 2 of argv is "icon" then
      set current view of w to icon view
      set shows icon preview of icon view options of w to true
    else
      set current view of w to list view
    end if
  end tell
end run
APPLESCRIPT
}

run() {
  local mode=$1 since d0 d1
  guest "$T ls -ld $PKG" >/dev/null || fail "$PKG missing; run prep"
  # A locked screen makes Finder's window events time out (-1712).
  if [ "$mode" = icon ] || [ "$mode" = list ] || [ "$mode" = live ]; then
    if guest "ioreg -n Root -d1 -a | grep -A1 CGSSessionScreenIsLocked | grep -q true"; then
      die "the guest's screen is locked: unlock it in the UTM window, then rerun"
    fi
  fi
  # Finder must not show the folder while we evict.
  guest "osascript -e 'tell application \"Finder\" to close every window'" || true
  # Make sure it's materialized first, so the evict is real.
  # Every member, as on the host, where UTM had read the whole bundle (the
  # package is small and on the guest's test mount, so find is fine here).
  guest "$T find $PKG -type f -exec cat {} + >/dev/null"
  echo "before evict:"; members
  if [ "$mode" = live ]; then
    finder_show icon
    sleep 10
  fi
  since=$(guest "date '+%Y-%m-%d %H:%M:%S'")
  evict
  sleep 2
  d0=$(dataless)
  [ "$d0" = 1 ] || fail "the package isn't dataless after the evict"
  echo "evicted: dataless=$d0"

  case $mode in
    icon|list) finder_show "$mode" ;;
    ql) guest "rm -rf $WORK/ql && mkdir -p $WORK/ql && $T qlmanage -t -s 256 -o $WORK/ql $PKG" || true ;;
    coord) guest "cat >$WORK/coord.swift <<'SWIFT'
import Foundation
let u = URL(fileURLWithPath: CommandLine.arguments[1])
var err: NSError?
NSFileCoordinator(filePresenter: nil).coordinate(readingItemAt: u, options: [], error: &err) { url in
    print(\"coordinated read granted: \\(url.path)\")
}
if let err { print(\"coordinate: \\(err)\"); exit(1) }
SWIFT
$T swift $WORK/coord.swift $PKG" || true ;;
    none|live) ;;
    *) fail "unknown mode $mode" ;;
  esac
  sleep 30
  d1=$(dataless)

  echo "== log since $since =="
  guest "/usr/bin/log show --info --debug --style compact --start '$since' --predicate \
    '(process == \"fileproviderd\" AND (eventMessage CONTAINS \"demoted package\" OR eventMessage CONTAINS \"recursive download\" OR eventMessage CONTAINS \"thumbnail\")) OR (process == \"filecoordinationd\" AND eventMessage CONTAINS \"kopiabrowser\") OR (subsystem == \"org.liqui.kopiabrowser\" AND (eventMessage CONTAINS \"fetchContents start\" OR eventMessage CONTAINS \"fetchThumbnails\"))' \
    2>/dev/null | grep -v '^Timestamp' | cut -c1-260 | tail -40" || true

  guest "osascript -e 'tell application \"Finder\" to close every window'" || true
  echo "after $mode: dataless=$d1"; members
  [ "$d1" = 1 ] || fail "$mode brought the package back (it is no longer dataless)"
  echo "PACKAGE-THUMBNAIL: PASS ($mode)"
}

case ${1:-} in
  prep) prep ;;
  stubtype) stubtype ;;
  run) run "${2:?usage: $0 run icon|list|live|ql|coord|none}" ;;
  *) echo "usage: $0 prep | stubtype | run icon|list|live|ql|coord|none" >&2; exit 2 ;;
esac
