# tools/vm — testing KopiaBrowser in a macOS VM

Live tests that create, delete or garbage-collect snapshots run in a UTM
guest against a synthetic (throwaway) kopia repository, never on the host.
On the host, KopiaBrowser holds exactly one repository connection, as one
iCloud-synced Keychain record, and the host's mounted domains are production.
Background: `prompts/123-vm-test-tooling.md`; the runbook's §10 "VM-based
testing" covers the workflow.

## The rules

1. **The guest is never signed in to iCloud.** `guest-icloud-check.sh` runs
   before anything touches the guest's app, Keychain or test repo, and stops
   the run if the guest is signed in. It reads `~/Library/Accounts/Accounts4.sqlite`
   for `com.apple.account.AppleAccount` / `idms` / `AppleIDAuthentication` /
   `CloudKit` rows and fails closed if it can't read them. `defaults read
   MobileMeAccounts` doesn't work on macOS 27: the domain is missing even on a
   signed-in Mac.
2. **The guest never builds.** `build.sh` builds Debug on the host into
   `build/vm/`. It never runs `quit-app` and never writes `dist/export` or
   `app/build`. Xcode always registers what it builds with LaunchServices, so
   the build gets CFBundleVersion 1, which can't outrank the live Release.
   build.sh unregisters that copy right after the build, then checks that the
   host's Provider processes and PlugInKit registrations are unchanged.
3. **Tests use the synthetic repo only.** The fixture is `tools/mkrepo.sh`'s
   P0 repo at `/tmp/kopiabrowser-testrepo` on the guest (password
   `test-password`). It's the only filesystem repo the Debug build's sandbox
   exception and `--add-test-domain` accept. Never run `--add-test-domain` on
   the host: it replaces the production repository record on every Mac.
4. **UI automation runs on the guest only.**

## Before merging to main

Every integration test passes on the branch's own build, deployed to the
guest, before the branch merges: `make test`, `make vm-test-swift
ARGS=--fixture`, `make vm-ui-smoke`, `make vm-package-roundtrip`, `make
vm-e2e`, and the rest of the list in runbook §10 "Before merging any branch to main".

## Commands

| make target | script | what it does |
|---|---|---|
| `vm-start` | `vm.sh start` | `utmctl start`, wait for ssh, restore the fixture if a reboot wiped it, health check |
| `vm-stop` | `vm.sh stop` | power off (`utmctl stop --force`) |
| `vm-restart` | `vm.sh restart` | in-place reboot + start; the deployed app is kept |
| `vm-health` | `health-check.sh` | reachable, not iCloud, revision matches the host build, Provider registered, KopiaTest serving |
| `vm-ssh` | `vm.sh ssh` | shell on the guest |
| `vm-run CMD='…'` | `vm.sh run` | one command on the guest, after the iCloud check |
| `vm-build` | `build.sh` | host Debug build into `build/vm` (see rule 2) |
| `vm-deploy` | `deploy.sh` | build, then rsync the app to `~/Deploy/KopiaBrowser.app`, register it, unregister other copies, stop KopiaWriter again and check a relaunched one runs the new build (`guest-writer-check.sh`), copy `/usr/local/bin/kopia` to `~/Deploy/bin/kopia` (`NOBUILD=1` skips the build) |
| `vm-make-repo` | `make-repo.sh [--fresh]` | `tools/mkrepo.sh` on the guest with the deployed CLI (`KOPIA_BIN`) |
| `vm-attach` | `attach.sh [--reset]` | `--add-test-domain` on the guest; waits for the KopiaTest mount |
| `vm-fixture` | `vm.sh fixture` | fresh repo + `attach --reset` |
| `vm-kopia ARGS='…'` | `vkopia.sh …` | the deployed kopia against the test repo, e.g. `snapshot delete <id> --delete`, `maintenance run --full --safety=none` |
| `vm-ui-smoke` | `ui-smoke.sh [--dump]` | launch the app, check its window lists KopiaTest |
| `vm-test-swift` | `test-swift.sh [--fixture] [--no-build] [ext\|app]` | host build-for-testing into `build/vm-tests`, copy Xcode's XCTest runtime and the bundles to the guest, run KopiaExtensionTests (`xctest`) and the app-hosted KopiaBrowserTests there |
| (none) | `race124.sh setup\|slow\|mutate\|analyze\|status` | prompts/124 A2: S3 repo on gofakes3 (127) with configurable latency/bandwidth, one r/w subdomain per fixture directory, deterministic mutator, snapshot analyzer |
| (none) | `readbench.sh prep\|run\|cold\|who` | prompts/124 B4: uncached parallel download benchmark through the R124-media mount; `WRITER=off` for the in-process baseline |
| `vm-package-roundtrip` | `package-roundtrip.sh` | prompts/139: write a package into the KopiaTest mount, check the snapshot with `kopia restore`, unmount and remount (`attach.sh --reset`), copy it back out (fetchContents → `package.materialize` through the writer), compare, and check the log for fetchContents failures and writer sandbox denials. Adds a snapshot to the fixture |
| `vm-e2e` | `e2e.sh [accept\|write-accept]` | prompts/141: `tools/e2e.sh`'s live phases. accept: a CLI snapshot that adds, edits and deletes files in the fixture source reaches the mount after `--poll-now`; deleting that manifest again doesn't roll the mount back. write-accept: on a fresh mount, append to `README.txt`, create `newfile.txt`, delete `empty.txt`, wait for the debounced snapshot and assert its `kopia diff` holds exactly those. Runs `vm-fixture` on exit |
| (none) | `fpstate-probe.sh install\|snap\|diff\|rows\|sql` | prompts/080 W4: one read-only capture of the four states of a guest domain (fileproviderd database clone, `fswalk` of the mount, `kvdump` of a `store.bbolt` clone, `kopia snapshot list`, extension log) into `build/fpstate/<label>`; `diff` two captures, `rows` one line per item; `install` copies `fswalk`, `kvdump`, `fpstate` (prompts/145) and `fpaudit` to the guest's `~/Deploy/bin`, and `tools/fp120-scenario.sh` with its table to `~/Deploy` (prompts/151) |
| (none) | `fpstate-sample.sh [dur] [interval]` | prompts/080: clone the guest domain's fileproviderd database every `interval` seconds and print only what changed (rows not at rest, jobs, throttles, tombstones); `AGG=1` for histograms |
| `vm-enable-extension` | `enable-extension.sh` | detect a user-disabled File Provider; open System Settings for it |

Config is in `lib.sh`: `VM_NAME` (default `macOS`) and `SSH_HOST` (default
`goldenmac.local`), both overridable from the environment.

## One-time guest setup

- The guest's **Provisioning UDID** must be in the team's development
  profile (`keychain-access-groups` is a restricted entitlement).
  `deploy.sh` checks it. The current guest (UDID `72abe764…`) is.
- Automatic login and key-based ssh (kopiaserver set both up for this guest).
- **UI scripting over ssh:** System Settings → Privacy & Security →
  Accessibility: add `/usr/libexec/sshd-keygen-wrapper`. Allow it to control
  System Events when the Automation consent dialog appears.
- **File Provider enabled:** System Settings → General → Login Items &
  Extensions → Extensions → File Providers → KopiaBrowser. It stays on across
  redeploys of the same signing identity.

## Gotchas found while building this (2026-11-05)

- `/tmp` is cleared at boot, and the test repo has to live there (sandbox
  exception). After a reboot the KopiaTest domain still exists and serves
  files it had already downloaded, but the repo behind it is gone.
  `vm-start` notices and runs `vm-fixture`; `vm-health` reports it.
- `utmctl stop --request` only raises loginwindow's "Shut down?" alert, which
  waits for a click, so `vm-stop` powers off instead.
- Apple events from ssh (`osascript … to quit`) need the Automation grant and
  otherwise block on a consent dialog. The scripts quit the guest's UI app
  with SIGTERM (`GUEST_QUIT_APP`). They never signal the Provider.
- The guest locks its screen after a few hours idle, and a locked screen
  hides every window from System Events. `ui-smoke.sh` checks
  `CGSSessionScreenIsLocked` and stops with "unlock it in the UTM window".
- The guest's Command Line Tools have Swift Testing but no XCTest;
  `test-swift.sh` copies the host Xcode's XCTest runtime over. dyld strips
  `DYLD_*` from a platform binary's environment, so wrapping the test host
  in `timeout` silently disables the XCTest injection (the app just sits
  with no window). The Debug build's `get-task-allow` is enough for the
  injection; no re-signing.
- A connected guest Provider makes launchd relaunch KopiaWriter as soon as
  it is stopped, from whatever files are in place (prompts/130,
  2026-11-07). Stopping it only before the rsync left it running the old
  build. `deploy.sh` stops it again after the rsync and lsregister, then
  `guest-writer-check.sh` compares the running writer's start time, the
  inodes it maps (`lsof`) and its `go archive revision` log line with the
  deployed build. `strings` on the deployed file can't tell: it reads the
  new file, not what the process mapped. `build.sh` stamps the Go archive
  with the revision so that log line means something in a Debug build.
- kopia saving its password to the guest's login keychain fails over ssh
  (locked keychain, exit status 36). `make-repo.sh` sets
  `KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false`; every caller passes
  `KOPIA_PASSWORD`.

## Not ported from ../kopiaserver/tools/vm

- `recover-fskit.sh`, `cleanup-stale-mounts.sh`, `guest_mount_probe`,
  `guest_stray_extensions`: FSKit-specific (fskitd wedges, mount(8) probes).
  A File Provider domain is checked through its CloudStorage folder instead.
- `sample-cache-stats.sh`, `watch-cache-stats.sh`, `timing.sh`,
  `reboot-restore-test.sh`: kopiaserver's eviction tracker and mount timing.
- `open-fs-extension-settings.swift`, `reenable-extension.sh` (toggle part):
  that API covers FSKit modules only. Toggling the File Provider by UI
  scripting isn't automated: the extension stayed enabled throughout 123,
  so the script could never have been tested. Port it the first time a
  guest shows `user-disabled`.
- `sync_git`: the guest needs no git, because it never builds.
