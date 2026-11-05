#!/bin/bash
# Run the Swift unit tests (KopiaExtensionTests and the app-hosted
# KopiaBrowserTests) on the VM guest, built on the host.
#
#   tools/vm/test-swift.sh [--fixture] [--no-build] [ext|app]
#
#   --fixture   rebuild the guest's test repo and KopiaTest domain first
#               (make vm-fixture). Some tests count the fixture's snapshots,
#               which live tests on the guest delete.
#   --no-build  reuse build/vm-tests from the last run.
#   ext | app   run only that suite (default: both).
#
# Why it works this way:
#   - The guest has no Xcode, and its Command Line Tools ship Swift Testing
#     but not XCTest. The host's XCTest runtime (about 23 MB: the platform's
#     Library/Frameworks, Library/PrivateFrameworks, usr/lib and the xctest
#     agent) is copied to ~/Deploy/xctest-runtime/Developer, keeping Xcode's
#     layout, so xctest's own rpaths resolve.
#   - KopiaExtensionTests isn't hosted: Apple's xctest loads it. xctest is a
#     platform binary, so dyld ignores DYLD_FRAMEWORK_PATH for it. The bundle
#     finds KopiaExtension.framework through a symlink in
#     Library/Xcode/Frameworks, which is on xctest's rpath.
#   - KopiaBrowserTests is hosted in KopiaBrowser.app. Like xcodebuild, this
#     launches the app with DYLD_INSERT_LIBRARIES=libXCTestBundleInject.dylib
#     and XCTestBundlePath. The Debug build's get-task-allow lets dyld honor
#     DYLD_* despite the hardened runtime. Never put a platform binary
#     (timeout, env -i, …) between the shell and the app: dyld strips DYLD_*
#     from a platform binary's environment, so its children never see them.
#     A background sleep+pkill is the watchdog instead.
#   - The test copy of the app has its Provider.appex removed and is
#     unregistered from LaunchServices after the run, so PlugInKit on the
#     guest never sees a second Provider next to ~/Deploy/KopiaBrowser.app.
#   - The host build is build-for-testing into build/vm-tests, with
#     CFBundleVersion 1, unregistered right after, like build.sh (rule 2 in
#     README.md). No quit-app, no app/build.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

FIXTURE=0 BUILD=1 SUITES="ext app"
for a in "$@"; do
  case "$a" in
    --fixture) FIXTURE=1 ;;
    --no-build) BUILD=0 ;;
    ext|app) SUITES="$a" ;;
    *) die "usage: $0 [--fixture] [--no-build] [ext|app]" ;;
  esac
done

ROOT="$PWD"
OUT=build/vm-tests
PRODUCTS="$OUT/Debug"
TEST_APP="$PRODUCTS/KopiaBrowser.app"
G_TESTS='$HOME/Deploy/tests'
G_RT='$HOME/Deploy/xctest-runtime/Developer'
XC_PLATFORM="$(xcode-select -p)/Platforms/MacOSX.platform/Developer"
TIMEOUT=${TIMEOUT:-900}

icloud_guard >/dev/null

if [ "$BUILD" = 1 ]; then
  REV=$(git describe --always --dirty --abbrev=12)
  echo "== host before =="
  host_live_state
  BEFORE_PATHS=$(host_provider_paths)

  unregister() {
    [ -d "$ROOT/$TEST_APP" ] || return 0
    pluginkit -r "$ROOT/$TEST_APP/Contents/PlugIns/Provider.appex" 2>/dev/null || true
    "$LSREGISTER" -u "$ROOT/$TEST_APP" 2>/dev/null || true
  }
  trap unregister EXIT

  make check-entitlements build/libkopiafp.a
  for scheme in KopiaExtensionTests KopiaBrowserTests; do
    echo "== build-for-testing $scheme -> $OUT (revision $REV, CFBundleVersion 1) =="
    (cd app && xcodebuild build-for-testing -project KopiaBrowser.xcodeproj \
      -scheme "$scheme" -configuration Debug -destination 'platform=macOS,arch=arm64' \
      SYMROOT="$ROOT/$OUT" OBJROOT="$ROOT/$OUT/obj" -derivedDataPath "$ROOT/$OUT/dd" \
      -allowProvisioningUpdates ENABLE_DEBUG_DYLIB=NO \
      MARKETING_VERSION=1.0 CURRENT_PROJECT_VERSION=1 KOPIA_GIT_REVISION="$REV") \
      >"$OUT-$scheme.log" 2>&1 || { tail -30 "$OUT-$scheme.log"; die "build failed; log: $OUT-$scheme.log"; }
  done

  echo "== unregister the build/vm-tests copy from the host =="
  unregister
  trap - EXIT
  echo "== host after =="
  host_live_state
  [ "$BEFORE_PATHS" = "$(host_provider_paths)" ] ||
    die "FAIL: the host's PlugInKit registrations changed (before/after above)"
fi

[ -d "$TEST_APP/Contents/PlugIns/KopiaBrowserTests.xctest" ] ||
  die "no test build in $OUT; run without --no-build"

if [ "$FIXTURE" = 1 ]; then
  echo "== fresh fixture on the guest =="
  tools/vm/vm.sh fixture
fi

echo "== XCTest runtime -> guest ~/Deploy/xctest-runtime =="
guest "mkdir -p $G_RT/Library/Xcode/Agents $G_RT/Library/Xcode/Frameworks $G_TESTS"
rsync -a "$XC_PLATFORM/Library/Frameworks" "$XC_PLATFORM/Library/PrivateFrameworks" \
  "$SSH_HOST:Deploy/xctest-runtime/Developer/Library/"
rsync -a "$XC_PLATFORM/usr" "$SSH_HOST:Deploy/xctest-runtime/Developer/"
rsync -a "$XC_PLATFORM/Library/Xcode/Agents/xctest" "$SSH_HOST:Deploy/xctest-runtime/Developer/Library/Xcode/Agents/"

echo "== test bundles -> guest ~/Deploy/tests =="
rsync -a --delete "$PRODUCTS/KopiaExtensionTests.xctest" "$PRODUCTS/KopiaExtension.framework" \
  "$TEST_APP" "$SSH_HOST:Deploy/tests/"
guest "cd $G_TESTS && rm -rf KopiaBrowser.app/Contents/PlugIns/Provider.appex &&
  xattr -cr . $G_RT &&
  ln -sfn $G_TESTS/KopiaExtension.framework $G_RT/Library/Xcode/Frameworks/KopiaExtension.framework"

# run_suite NAME CMD: runs CMD on the guest under a watchdog, copies the log
# to build/vm-tests-NAME.log, prints the totals.
FAILED=0
run_suite() {
  local name=$1 cmd=$2
  local log="$OUT-$name.run.log"
  echo "== run $name on the guest (watchdog ${TIMEOUT}s) =="
  # By PID: a pkill -f pattern would match this shell's own command line.
  guest "cd $G_TESTS
    $cmd > $name.log 2>&1 & P=\$!
    # The watchdog's fds go to /dev/null, and its sleep is killed after:
    # a leftover sleep holding ssh's stdout keeps ssh open until it ends.
    (sleep $TIMEOUT; kill \$P 2>/dev/null) </dev/null >/dev/null 2>&1 & W=\$!
    wait \$P; rc=\$?
    pkill -P \$W 2>/dev/null; kill \$W 2>/dev/null; exit \$rc" || true
  scp -q "$SSH_HOST:Deploy/tests/$name.log" "$log"
  grep -E ': error: ' "$log" | sed 's/^/  /' || true
  local total
  total=$(grep -E '^[[:space:]]*Executed [0-9]+ tests' "$log" | tail -1 | sed 's/^[[:space:]]*//')
  if [ -z "$total" ]; then
    echo "FAIL: $name: no XCTest summary (crash, load error or watchdog); log: $log" >&2
    tail -5 "$log" >&2
    FAILED=1
    return
  fi
  echo "$name: $total"
  echo "$total" | grep -qE '[ ,]0 failures' || FAILED=1
}

if [[ " $SUITES " == *" ext "* ]]; then
  run_suite ext "$G_RT/Library/Xcode/Agents/xctest $G_TESTS/KopiaExtensionTests.xctest"
fi

if [[ " $SUITES " == *" app "* ]]; then
  guest "$GUEST_QUIT_APP"
  run_suite app "DYLD_INSERT_LIBRARIES=$G_RT/usr/lib/libXCTestBundleInject.dylib \
    XCTestBundlePath=$G_TESTS/KopiaBrowser.app/Contents/PlugIns/KopiaBrowserTests.xctest \
    DYLD_FRAMEWORK_PATH=$G_TESTS:$G_RT/Library/Frameworks:$G_RT/Library/PrivateFrameworks \
    DYLD_LIBRARY_PATH=$G_RT/usr/lib \
    $G_TESTS/KopiaBrowser.app/Contents/MacOS/KopiaBrowser"
  guest "$LSREGISTER -u $G_TESTS/KopiaBrowser.app 2>/dev/null; true"
fi

[ "$FAILED" = 0 ] && echo "PASS" || die "FAIL (logs: $OUT-*.run.log)"
