#!/bin/bash
# Build KopiaBrowser.app on the host for the VM guest (prompts/123 Task 4),
# without disturbing the host's live FileProvider domains.
#
# How this differs from `make app`, and why each difference matters:
#   - No quit-app. Nothing on the host is quit or checked for; the build
#     never touches the live app's files.
#   - SYMROOT/OBJROOT=build/vm. The live app (dist/export) and app/build are
#     never written, so no running binary is replaced (deployment skill
#     rules 1 and 4).
#   - CFBundleVersion 1. xcodebuild always registers what it builds with
#     LaunchServices (`lsregister -f -R -trusted`, Xcode's LSRegisterURL
#     task; it has no off switch), which hands the embedded Provider.appex to
#     PlugInKit as a second org.liqui.kopiabrowser.provider. The live
#     Release has a build number in the thousands, so this copy can't
#     outrank it if PlugInKit prefers the higher version.
#   - Unregistered right after the build (lsregister -u, pluginkit -r), also
#     on failure. Safe here: deployment rule 10 is about unregistering the
#     copy a domain is being served from, and this copy never serves one.
#   - Plain `build`, not `archive`: an archive registers its
#     ArchiveIntermediates copy too.
# KopiaGitRevision still carries the real `git describe`, and health-check.sh
# compares that, not the build number.
#
# Before and after, prints the host's Provider processes and PlugInKit
# registrations, and fails if a build/vm copy is still registered or the
# live Provider set changed.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

ROOT="$PWD"
REV=$(git describe --always --dirty --abbrev=12)

echo "== host before =="
host_live_state
BEFORE_PATHS=$(host_provider_paths)
BEFORE_PIDS=$(pgrep -f 'KopiaBrowser\.app/Contents/PlugIns/Provider\.appex' | sort || true)

unregister() {
  local app="$ROOT/$LOCAL_APP"
  [ -d "$app" ] || return 0
  pluginkit -r "$app/Contents/PlugIns/Provider.appex" 2>/dev/null || true
  "$LSREGISTER" -u "$app" 2>/dev/null || true
}
trap unregister EXIT

echo "== FFI archive + entitlements check (no quit-app) =="
# Stamp the Go archive with REV, as `make release` does, so the Provider's
# and KopiaWriter's logs say which build they run ("go archive revision",
# checked by guest-writer-check.sh; prompts/130). make's mtime rule can't see
# a flag change, so rebuild unless this script built the archive last with
# the same REV. The stamp records REV and the archive's mtime, so `make app`
# or `make release` rebuilding it in between also forces a rebuild.
STAMP=build/libkopiafp.rev
archive_id() { echo "$REV $(stat -f %m build/libkopiafp.a 2>/dev/null)"; }
[ "$(cat "$STAMP" 2>/dev/null)" = "$(archive_id)" ] || rm -f build/libkopiafp.a
make check-entitlements build/libkopiafp.a GOEXTRA="-ldflags '-X main.revision=$REV'"
archive_id >"$STAMP"

# KB_SWEEP_SECONDS=N (prompts/190 guest test): the writer sweeps staging
# every N s and treats entries older than N s as abandoned. Unset: hourly,
# 10 min (the only setting any other build has). vm-deploy rebuilds, so
# give it there too: `KB_SWEEP_SECONDS=5 make vm-deploy`.
echo "== xcodebuild Debug -> $VM_BUILD (revision $REV, CFBundleVersion 1${KB_SWEEP_SECONDS:+, KB_SWEEP_SECONDS=$KB_SWEEP_SECONDS}) =="
(cd app && xcodebuild -project KopiaBrowser.xcodeproj \
  -target KopiaBrowser -configuration Debug \
  SYMROOT="$ROOT/$VM_BUILD" OBJROOT="$ROOT/$VM_BUILD/obj" \
  -allowProvisioningUpdates \
  MARKETING_VERSION=1.0 CURRENT_PROJECT_VERSION=1 KOPIA_GIT_REVISION="$REV" \
  KB_SWEEP_SECONDS="${KB_SWEEP_SECONDS:-}" \
  build) >"$VM_BUILD.log" 2>&1 || {
  tail -30 "$VM_BUILD.log"
  die "xcodebuild failed; full log: $VM_BUILD.log"
}
grep -E '^(RegisterWithLaunchServices|\*\* BUILD)' "$VM_BUILD.log" || true

echo "== unregister the build/vm copy from the host =="
unregister
trap - EXIT

echo "== host after =="
host_live_state
AFTER_PATHS=$(host_provider_paths)
AFTER_PIDS=$(pgrep -f 'KopiaBrowser\.app/Contents/PlugIns/Provider\.appex' | sort || true)

if echo "$AFTER_PATHS" | grep -qF "$ROOT/$VM_BUILD/"; then
  die "FAIL: the build/vm Provider is still registered on the host; run: pluginkit -r '$ROOT/$LOCAL_APP/Contents/PlugIns/Provider.appex'"
fi
[ "$BEFORE_PATHS" = "$AFTER_PATHS" ] ||
  die "FAIL: the host's PlugInKit registrations changed (before/after above)"
[ "$BEFORE_PIDS" = "$AFTER_PIDS" ] ||
  echo "WARNING: the host's Provider pids changed during the build (before: $(echo $BEFORE_PIDS); after: $(echo $AFTER_PIDS)). An idle Provider may exit on its own; check fileproviderctl dump for 'stream reset'." >&2

echo "built $LOCAL_APP, revision $(app_revision "$LOCAL_APP")"
