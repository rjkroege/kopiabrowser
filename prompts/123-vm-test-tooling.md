---
id: 123
title: "Set up VM test tooling: start/restart/use a macOS VM, deploy the host build and the kopia CLI to it, and run KopiaBrowser tests there against a throwaway repo"
status: done
priority: high
type: feature
created: 2026-11-05
updated: 2026-11-05
tags: [testing, vm, tooling, deploy, kopia-cli, ui-automation]
blocks: [075]
---

## Goal

A repeatable workflow for testing KopiaBrowser in a macOS VM instead of on
the host. Live tests then never touch the production kopia repository, the
production iCloud Keychain record, or the host's live FileProvider domains.
Building happens on the host; the VM only runs what the host built.

## Context

- **Blocks [[075-ui-mount-state-stale-when-backing-snapshot-removed]]**
  (branch `075-backing-content-gone-wip`). Its live check needs a mount
  whose snapshots and source can be deleted with the kopia CLI. That can't
  be done on the host: KopiaBrowser holds one repository at a time, as one
  Keychain record (runbook §8.1) that syncs through iCloud Keychain, and
  `--add-test-domain` would overwrite it. On the host that would replace
  the production connection on every Mac. 075's "Pre-step findings
  (2026-11-05)" has the details.
- Earlier VM use in this repo was manual: 095 verified the Keychain-only
  repository on "the macOS VM (26.6.2, iCloud signed in)"
  (`prompts/095-sync-whole-repository-via-keychain.md`). 013/095 left
  scripted `tools/vm/` tooling as optional and never built it. **That guest
  was signed in to iCloud, which this issue forbids** (see Task 3).
- **Existing tooling to obtain, in `../kopiaserver`** (a sibling project
  that has used a UTM VM for FSKit tests since 2026-09):
  - scripts: `../kopiaserver/tools/vm/` — `lib.sh` (shared config:
    `utmctl` path, `VM_NAME`, `SSH_HOST`, `DEPLOY_DIR`), `deploy.sh`,
    `health-check.sh`, `revert.sh` (in-place reboot; clone-based revert
    was dropped), `reenable-extension.sh`,
    `open-fs-extension-settings.swift`, `timing.sh`,
    `reboot-restore-test.sh`, `cleanup-stale-mounts.sh`, plus FSKit-only
    ones (`recover-fskit.sh`, cache-stats scripts) that likely don't apply;
    `../kopiaserver/tools/goldengate/run-on-vm.sh` and its README;
  - notes: `../kopiaserver/prompts/004-fskit-vm-testing.md`,
    `030-script-vm-fskit-extension-reenablement-via-applescript.md`,
    `057-permit-vm-and-container-tool-to-coexist.md`,
    `065-retire-superseded-vm-probe-scripts.md`, the "VM-based testing"
    section of `../kopiaserver/prompts/runbook.md` (around line 1044), and
    `../kopiaserver/walk-testing-howto.md`;
  - the user-level skill `fskit-vm-debugging` (VM provisioning, the
    Provisioning-UDID device-registration gotcha, why clones don't work).
  - Per `lib.sh` (2026-09-23) the current guest is UTM VM "macOS", macOS 27
    "Goldengate", reachable as `goldenmac.local`; the older "macOS 2"
    (26.6.2, ssh alias `macvm`) can be selected through the environment.
    Re-check which guest exists before relying on either.
- KopiaBrowser specifics that differ from kopiaserver: a FileProvider
  extension, not FSKit (enable it under System Settings → Login Items &
  Extensions → File Providers, runbook §0); the app and extension need the
  `keychain-access-groups` entitlement and a provisioning profile that
  covers the guest (runbook §8.1); the Debug build is the only one that
  allows a `filesystem` repository (`RepositoryPolicy`) and has the
  `/tmp/kopiabrowser-testrepo/` sandbox exception (`Provider.entitlements`).
- design.md §9.3 (testing strategy, the P0 test repo), runbook §0 (building,
  enabling), §3 (test repository, `tools/mkrepo.sh`), §8.1 (the Keychain
  record), §9 (end-to-end checks).

## Task

1. **Obtain and adapt the kopiaserver VM tooling.** Copy the reusable
   pieces of `../kopiaserver/tools/vm/` into `tools/vm/` here (no shared
   code across repos), with their notes, and adapt names (app, bundle IDs,
   deploy paths, FileProvider instead of FSKit). Leave out what is
   FSKit-only and say why in `tools/vm/README.md`.
2. **Start / restart / use workflow.** Make targets or scripts, e.g.
   `make vm-start`, `vm-stop`, `vm-restart`, `vm-health`, `vm-ssh`,
   `vm-deploy`, `vm-run <cmd>`. Start and restart go through `utmctl`;
   use is over ssh to `$SSH_HOST`. Health check: the guest is up, ssh
   works, the deployed app's revision matches the host build, and the
   KopiaBrowser File Provider extension is enabled.
3. **No iCloud sign-in on the VM.** The guest must not be signed in to an
   Apple Account / iCloud, so the repository record can never sync to the
   user's real Macs. An on-VM check script (run by `vm-health` and before
   every test run) must fail loudly if the guest is signed in to iCloud
   or iCloud Keychain is on, and the test run must stop. Find a reliable
   signal (e.g. `defaults read MobileMeAccounts`, the `AppleID` /
   `Accounts` state); document what it reads. If the existing guest is
   signed in (the 095 one was), sign it out, or set up a new guest.
4. **Build here, deploy the built artifact.** The VM never builds
   (decided again 2026-11-05: Xcode was briefly installed on the guest, then
   removed in favour of the host build described under Implementation). The host
   builds the app (Debug, for the `filesystem` test repo, or Release), and
   `vm-deploy` copies the built `KopiaBrowser.app` to the guest, installs
   it where LaunchServices will register it, and unregisters older copies
   (the stale-registration gotchas in runbook §7 and
   `feedback_launchservices_stale_appex_registration` apply on the guest
   too). Building on the host must still go through the
   kopiabrowser-deployment rules for the host's own live domains: build
   into a location that does not replace the host's live `dist/export`
   app, and never trigger `quit-app` on a live host Provider.
5. **Deploy the kopia CLI.** Copy `/usr/local/bin/kopia` from the host to
   the guest (e.g. `~/Deploy/bin/kopia`), and record its version. This is
   the same CLI the user uses for the production repo; on the guest it
   only ever sees the throwaway repo.
6. **A script to invoke kopia on the VM.** e.g. `tools/vm/vkopia.sh <args…>`:
   runs the deployed kopia on the guest against the throwaway repo, with
   its own `--config-file` and password (`test-password`, as in
   `tools/mkrepo.sh`), so a test can create, list and delete snapshots
   and run `kopia maintenance run --full`. Include a `make-repo` step that
   builds the throwaway repo and fixture on the guest (port
   `tools/mkrepo.sh`, using the deployed CLI rather than building one), and
   one that attaches it to the deployed app (the guest's Keychain only).
7. **UI automation is permitted on the VM.** Tests may drive the app's UI
   on the guest (AppleScript/`osascript`, Accessibility, XCUITest), e.g.
   to check 075's Unavailable rows and Remove, and to enable the File
   Provider extension in System Settings (kopiaserver 030 did the
   equivalent for FSKit). Never do this on the host.
8. **Docs.** `tools/vm/README.md` and a new runbook section "VM-based
   testing": provisioning, the iCloud rule, deploy, kopia wrapper, the
   start/restart/use workflow, recovery.

## Acceptance criteria

- From a clean host checkout: one command starts the VM and reports
  health, and fails if the guest is signed in to iCloud.
- One command builds on the host and deploys the app and the kopia CLI to
  the guest; the guest runs the host-built revision (`KopiaGitRevision`
  matches).
- On the guest, the wrapper creates a throwaway repo, the app attaches it,
  a domain mounts, and the wrapper can delete a snapshot and run full
  maintenance against it.
- A UI-automation smoke test runs on the guest (launch the app, see the
  mounted domain in the picker).
- The host's production repo, Keychain record and live domains are
  untouched throughout (check `ps aux | grep kopiabrowser` and the host
  log before and after).
- Restart works (`vm-restart`, then `vm-health` green) without re-deploying.
- runbook and `tools/vm/README.md` updated.

## Notes

- Then unblock 075: run its "Remaining" item 2 (the live check, including
  how fileproviderd treats `.cannotSynchronize` once content is collected)
  with this tooling.
- If provisioning the guest needs a device registration or profile change,
  ask the user first; kopiaserver hit the Provisioning-UDID gotcha
  (`fskit-vm-debugging` skill) and the same Apple-side rule may apply to a
  FileProvider extension that uses `keychain-access-groups`.
- Don't assume the guest's macOS version: kopiaserver moved from 26.6.2 to
  27 in 2026-09; this host is on 27 (`project_macos27_upgrade_reverify_os_issues`).

## Implementation (2026-11-05)

Done on branch `123-vm-test-tooling`. Scripts in `tools/vm/`
(`tools/vm/README.md`), `make vm-*` targets, runbook §10 "VM-based testing"
(plus pointers in §0, §3 and §9: live tests run in the VM against the
synthetic repo, never next to the host's production domains).
`tools/mkrepo.sh` gained `KOPIA_BIN`, so the guest uses the deployed CLI
instead of building one.

### Why building on the host is safe for the live Provider

Building on the host doesn't have to interfere with the host's running
FileProvider. Three things that come with a build can, and `tools/vm/build.sh`
avoids each:

1. `quit-app` in `make app`/`release`/`test-swift*`: a Makefile rule, not part
   of building. build.sh doesn't run it.
2. Replacing the running binary on disk (the cause of the past stream resets):
   the live Provider runs from `dist/export`; build.sh writes only `build/vm`
   (SYMROOT and OBJROOT).
3. Xcode's LaunchServices registration of the product (the `LSRegisterURL`
   task, `lsregister -f -R -trusted`; there is no setting to turn it off).
   That gives the host a second `org.liqui.kopiabrowser.provider`. Whether
   PlugInKit would elect a higher-versioned copy for the live domain is
   unverified, so the build gets `CURRENT_PROJECT_VERSION=1` (the live Release
   is 3387) and is unregistered (`pluginkit -r`, `lsregister -u`) right after
   the build, and on failure too. Rule 10 of the deployment skill doesn't
   apply: this copy never serves a domain. Plain `build`, not `archive`
   (an archive also registers its ArchiveIntermediates copy).

build.sh prints the host's Provider processes and PlugInKit registration
before and after, and fails if a `build/vm` copy stays registered or the
registrations changed. First run: same pids, same single `dist/export`
registration, nothing in the host log.

### Findings

- **iCloud signal.** `defaults read MobileMeAccounts` doesn't exist on macOS
  27, even on the signed-in host, so it reads as "signed out" either way.
  The accounts database works: the host has `com.apple.account.AppleAccount`,
  `idms`, `AppleIDAuthentication` and `CloudKit` rows; the guest has none.
  `guest-icloud-check.sh` checks for them and fails closed. Checked both
  ways, plus an unreadable database. The guest (macOS 27.2, 26B123) is not
  signed in.
- The guest's Provisioning UDID (`72abe764…`) was already in the team
  profile; no device registration needed.
- The File Provider was already enabled on the guest (from earlier use), so
  `--add-test-domain` mounted on the first try.
- `/tmp` is cleared at boot and the repo must live there (sandbox exception).
  After a reboot the domain kept serving already-downloaded files with no
  repo behind it. `vm-start` now rebuilds the fixture and re-attaches;
  `vm-health` flags it.
- `utmctl stop --request` only raises a "Shut down?" alert that waits for a
  click; `vm-stop` powers off.
- `osascript … to quit` from ssh needs the Automation grant; the scripts quit
  the guest UI app with SIGTERM instead (never the Provider).
- kopia couldn't save its password to the guest's login keychain over ssh
  (exit status 36); `KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false` there.
- UI scripting needed a one-time Accessibility grant for
  `/usr/libexec/sshd-keygen-wrapper` on the guest (given by the user).

### Acceptance

- [x] One command starts the VM and reports health, and fails if the guest is
  signed in (`make vm-start`; verdict `icloud`, exit 4).
- [x] One command builds on the host and deploys the app and kopia CLI
  (`make vm-deploy`); guest `KopiaGitRevision` = host build (`7a25aaabda05-dirty`).
- [x] Throwaway repo created on the guest, attached, KopiaTest mounted and
  serving; `vm-kopia` deleted a snapshot and ran `maintenance run --full`.
- [x] UI smoke test passes (`make vm-ui-smoke`: the window lists KopiaTest).
- [x] Host untouched by the tooling: build.sh's before/after checks matched.
  But see the note below.
- [x] `vm-restart` then healthy without re-deploying (27 s, fixture rebuilt).
- [x] runbook and `tools/vm/README.md` updated.

Not done: automating the File Provider toggle in System Settings.
`make vm-enable-extension` detects `user-disabled` and opens System Settings
on the guest; the extension was never disabled during this work, so the
toggle script would have been untested. Port kopiaserver's
`reenable-extension.sh` the first time a guest shows it.

**Host note, 2026-11-05 02:47 EST.** The user removed the host's
KopiaBrowser domains and quit the host app as a precaution while this
tooling was being built (UI events 02:47:28–31, the 003 guard's
`saveAll: clearing a non-empty domains key without intentionalClear` fault
at 02:47:39, app exit 02:47:41). Not caused by the tooling. The host domains
are still unmounted; re-adding them is the user's call.
