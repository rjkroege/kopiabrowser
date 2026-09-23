---
id: 013
title: "Release target: Keychain-shared auth + iCloud Keychain sync"
status: done
priority: high
type: feature
created: 2026-08-07
updated: 2026-09-23
tags: [credentialstore, keychain, security, release]
---

## Status, 2026-09-23 (supersedes the checklist below where they differ)

**013 is done.** A/A.0 (file-protection fix), the Keychain backend, the release build
(`make release`, Developer ID + notarized dmg), the two-Mac iCloud sync check and the
docs are all done — see the closed-out items below. The Keychain design moved on: item
3's password-only `CredentialStore` was superseded by
[[095-sync-whole-repository-via-keychain]] (whole repository in iCloud Keychain, no config
file; kopia support in [[096-kopia-open-repository-from-memory]]). `CredentialStore` and the
`KEYCHAIN=0` source-builder variant no longer exist (`c617294b`, `ba3468c9`); the README
"Building without a paid Apple Developer account" section is what remains for
source builders. The runbook has the -34018 troubleshooting entry (§8.1) and the release
flow (§0).

**Closed out:**

1. ~~Fresh release dmg from a clean commit~~ — DONE 2026-09-21: `make release`
   (SIGN=devid, NOTARIZE=1) from clean commit `8e11f889` built
   `releases/KopiaBrowser-8e11f8899acc.dmg`; notarization Accepted (submission
   `ed6d44ca-5835-4e0c-ba8f-ad4fb2789091`), app and dmg stapled, both `spctl` checks
   `accepted, source=Notarized Developer ID`. Copied to the VM 2026-09-22 (see item 2).
2. ~~Manual two-Mac iCloud sync check~~ — DONE 2026-09-22/23, including an unplanned
   deletion/repropagation test:
   - `8e11f8899acc.dmg` installed and launched on the VM (macOS 26.6.2): mounted a
     domain (`moviez`) using the repository connection already present from the
     2026-09-20 run, cross-process (app→Keychain→extension), no token pasted.
     Extension log: `extension init for domain ... rev 8e11f8899acc` →
     `opened domain moviez` → `session opened`.
   - Attempted to test **deletion** in isolation: turned off "Passwords and Keychain"
     sync on the VM, deleted the local Keychain item, turned sync back on, rebooted.
     The item did not come back. A full iCloud sign-out/sign-in on the VM was tried
     next — still absent locally on the VM.
   - **Finding: this Mac's own copy then disappeared too** (confirmed by relaunching
     KopiaBrowser here and seeing the "Pick Backing Repository" sheet, which only
     shows when `hasRepository` is false — it had *not* shown a few minutes earlier).
     **Conclusion: a synchronizable Keychain item's deletion propagates to every
     synced Mac once that device is back in the sync circle — there is no supported
     way to remove only one device's local copy while leaving the item intact
     elsewhere.** Disabling the OS sync toggle before deleting did not prevent this
     (either the toggle never fully disconnected the device, or the delete simply
     queued and went out once sync resumed).
   - **No data was actually at risk**: the production repository itself is
     independent of this app-managed Keychain record — this Mac's separate,
     already-existing `kopia` CLI config (`~/Library/Application Support/kopia/repository.config`)
     stayed connected throughout (confirmed with a plain, non-secret-printing
     `kopia repository status`) and was the recovery path.
   - **Recovery, and the actual sync-propagation proof**: a fresh token
     (`kopia repository status -st` on this Mac) was pasted into KopiaBrowser here,
     re-establishing the Keychain record — and it **propagated to the VM
     automatically** (user-confirmed). This *is* the formal two-Mac sync check: a
     repository connection written on one Mac reached the other via iCloud Keychain
     with no manual copy step. **Verified.**
   - Caveat for later: if a "forget this device" / revoke feature is ever wanted, it
     cannot be built as "delete the local Keychain copy" — that deletes it
     everywhere. It would need a different mechanism entirely.
3. **OPTIONAL, deferred — VM scripting** (`tools/vm/`, `make vm-test`, former items 2 and 4).
   Not on the critical path.

**Also 2026-09-21:** `make test-swift-app` now passes `ENABLE_DEBUG_DYLIB=NO` (Xcode 27's
debug-dylib app left the hosted test bundle unable to load `@rpath/KopiaBrowser.debug.dylib`;
`3313df8e`). Results: `make test` green; `make test-swift` 140 pass, 1 known failure
([[094-enumeratorTests-working-set-batch-size-test-fails]]); `make test-swift-app` 61 pass.
`kopia/` was checked against the fork with the new `tools/vendor-kopia.sh` (runbook §7.1):
identical to `localisms` `b19700a1`.

The "Progress and ordered checklist" below is kept as history; where it names
`CredentialStore`, `KEYCHAIN=0`, or lists item 2/4 as remaining, this section wins.

## Progress and ordered checklist, 2026-09-19 (work through in order — read this first)

**Done (commit `dfc45328`, branch `013-release-keychain-icloud-auth`):**
- **A.0** — `.completeFileProtection` dropped from `CredentialStore.setPassword`
  (`app/KopiaExtension/CredentialStore.swift:44`). Built (`make app`) and
  `make test-swift-app` green (51 tests, 2 skipped, 0 failures). Not yet
  live-verified across a screen lock.
- **Side-quest: single build location.** Every `xcodebuild` in the Makefile
  now passes `SYMROOT=app/build`, so test builds no longer put a second
  registered copy in DerivedData. The DerivedData copy was deleted and its
  stale LaunchServices entries removed (`lsregister -u` on the dead paths;
  `-gc` alone did not remove them). Note DerivedData still holds
  intermediates/index/logs — harmless, no products.
- **Side-quest: quit guard.** `make app|release|test-swift|test-swift-cover|
  test-swift-app` depend on `quit-app` (`tools/quit-app.sh`): graceful quit,
  then a hard stop if any `Provider.appex` is still alive; `FORCE=1`
  overrides (only with nothing mounted). Documented in `runbook.md` and the
  `kopiabrowser-deployment` skill (rule 0).

**Environment change:** the host is now **macOS 27** (Darwin 27.0.0); the
VM guest is still 26.6.2. Earlier OS-level findings (fileproviderd
respawn/stream-reset behaviour, LaunchServices registration, screen-lock
credential reads) may no longer hold — re-verify live before relying on
them. Observed 2026-09-19: an idle `Provider.appex` is respawned by
`fileproviderd` after `lsregister -f`, so the quit guard can trip even with
nothing mounted; that is why `FORCE=1` was used.

**Item 3 is complete (manual two-Mac iCloud sync check aside); item 1 is done except a
Developer-ID run from a clean commit. 2026-09-20: item 3's password-only design was
superseded by [[095-sync-whole-repository-via-keychain]] (the whole repository in the
Keychain, no config file; kopia support in [[096-kopia-open-repository-from-memory]]) —
`CredentialStore` was removed (c617294b); the VM tooling is now optional (below).

**2026-09-20 — first end-to-end cross-Mac verification (user-reported).** The
notarized Developer-ID `releases/KopiaBrowser-39d1d51eb2a4.dmg` (build 3314, from a clean
commit) was copied to the macOS VM (26.6.2, iCloud signed in), opened as a quarantined
download, and the app picked up the repository from iCloud Keychain and worked — with no
token pasted and no file copied. This shows in one run: the Developer-ID profile and
`keychain-access-groups` work at runtime, iCloud Keychain sync works in a VZ guest, the
whole-repository record (095) round-trips between Macs, and the release passes Gatekeeper
on another machine. **Decision (2026-09-20, user): scripting the VM is an optional,
low-priority fix-up** — the manual test of a notarized dmg in the VM is sufficient, so
items 2 and 4 below (the `tools/vm/` scripts and `make vm-test`) are *optional* and not
on the critical path; pick them up only if repeated manual VM runs become a chore.

**Remaining, in order (item 1 done — see below):**

1. **A.0 live check — DONE 2026-09-20 (locked-screen evidence).**
   `tools/lock-credential-test.sh` (uses `tools/lock-screen.sh`, which locks
   via `pmset displaysleepnow`). Full run 06:01–06:04 on domain `moviez`: with the
   screen locked, `kill -9` of the Provider, then a copy of a dataless file
   made the restarted Provider log `opening session (no cached session)` →
   `session opened` in 4 s with zero `no stored credential` errors; the 1.4 GB
   copy completed. Control (`--control-only`, screen still locked, 06:15):
   the rewritten credential is READABLE, both pre-A.0 credential files are
   DENIED (`Operation not permitted`) — so macOS 27 still enforces
   `.completeFileProtection`, and A.0 is what makes the difference. Caveat:
   the first full run printed a false PASS (its control loop split paths on
   the space in `Group Containers`); fixed, and the control reran cleanly.
   Unlocked control (06:19, `--control-only` with the screen unlocked): all
   three files READABLE, so the denial was caused by the lock, not by the
   files. (The script's verdict text says "under lock"; when unlocked, read
   it as "readable unlocked".) A.0 is closed. (Original item follows.)
   **A.0 live check (optional).** Re-enter a domain's password (rewrites the
   credential file), lock the screen, confirm reads keep working. Old files
   keep their old protection class until rewritten.
2. **Item 3 — Keychain backend — CODE DONE and LIVE-VERIFIED 2026-09-20 (migration + cross-process read).**
   Phase 1 (`aa3e0180`): `CredentialStore` facade over `FileBackend` /
   `KeychainBackend`, `CredentialStorage` (selection, migration that
   **deletes the plaintext file after a verified copy** — decided by the user,
   see memory `keychain-migration-deletes-plaintext-credential`; -34018
   fallback), fakes-based tests. `FileBackend` takes an injectable directory
   because on macOS 27 an unhosted xctest is refused the App Group container
   (TCC `kTCCServiceSystemPolicyAppData`). Phase 2 (this commit):
   `keychain-access-groups` = `$(AppIdentifierPrefix)org.liqui.kopiabrowser`
   in both entitlements files, `KEYCHAIN_SHARING` defined on the
   KopiaExtension framework target (Debug and Release), and
   `-allowProvisioningUpdates` in the Makefile. Xcode satisfied the
   entitlement with its existing wildcard "Mac Team Provisioning Profile: *"
   (`keychain-access-groups: L3UL39T9CD.*`) — no new App ID/profile needed
   for Debug. Real-keychain tests hosted in the app
   (`KeychainBackendTests`, throwaway service, never synchronizable): pass.
   Accessibility is `AfterFirstUnlock`, *not* `...ThisDeviceOnly` (a
   synchronizable item cannot be ThisDeviceOnly). **Not yet done:** run the
   new build against a live domain (first read migrates the production
   credential file into the Keychain and deletes it), the settings switch to
   turn iCloud sync off, `KEYCHAIN=0` source-builder variant, and the
   `runbook.md` -34018 entry.
   **Leftovers done 2026-09-20 (separate commits):** D docs (runbook §8.1,
   design §8); A test isolation (tests use service `org.liqui.kopiabrowser.test`,
   non-synchronizable; a stray production-service item `wrong-password` left by
   earlier hosted runs was deleted); B sync switch (toolbar "Password" menu,
   `Shared.syncCredentialsViaICloud`, `CredentialStorage.rewrite`, confirmation
   on turning off since deletion syncs to other Macs); C `make KEYCHAIN=0`
   (`*.nokeychain.entitlements`, `ENTITLEMENTS_SUFFIX` / `KEYCHAIN_CONDITION`,
   `tools/check-entitlements.sh`, README section). Verified: an unentitled build
   with the Keychain code compiled in gets `unavailable` (-34018) from the real
   OS and the facade falls back to the file store. The UI toggle (toolbar
   key icon > "Sync password via iCloud Keychain") was confirmed by the user
   in the running app on 2026-09-20, iCloud Keychain being enabled on this Mac.
   Not exercised: turning sync off against the production credential (it would
   delete the synced copy from other Macs; user chose to skip it for now).
   **Live result, 07:04:** launching the new build migrated the production
   credential (app process: `migrated credential from the file store to the
   keychain`) and deleted `credentials/<b64 …/kopia/config>`; then mounting a
   small subdomain made the *Provider* (a different process) open its session
   at 07:04:36 by reading the Keychain item the app wrote — the app↔extension
   sharing works — and files materialized. Transient
   `no DomainConfig for domain …` / `item(for:) failed … notAuthenticated`
   lines during the ~4 s before `session opened` are the domain-creation race
   seen earlier at 05:21:38 (DomainConfig not yet visible to a freshly spawned
   Provider), unrelated to the credential. The migrated item is
   synchronizable (default-on), so it now syncs via iCloud Keychain if enabled
   on this Mac. An earlier Sep 18 test-container credential file
   (`…/Data/tmp/kopiabrowser-test-container/kopia/config`) also vanished
   before this run — most likely migrated by an app-hosted test reading that
   account through the new Keychain-primary store; unverified. Follow-up: make
   hosted tests use throwaway accounts only. `make test-swift` (138, 55 skipped) and
   `make test-swift-app` (55) green.
   (Original item text follows.) **Item 3 — Keychain backend** (Debug first; needs no Developer ID).
   Backend protocol; `KEYCHAIN_SHARING` compilation condition + xcconfig;
   `keychain-access-groups` entitlement (automatic signing covers Debug);
   data-protection keychain; `kSecAttrSynchronizable` default-on; -34018
   fallback to the file store; migration from the legacy file; unit tests
   against an in-memory fake, distinct service namespace, never synchronizable
   in tests.
3. **Item 1 — Release build — CODE DONE 2026-09-20 (three commits), Developer ID
   path UNVERIFIED (no certificate / notary profile yet).** Done: revision
   stamping in all three bundles + Go archive + extension init log
   (`9c0ea0a8`); entitlements generated from the base files, Release without the
   `/tmp` exception, verified with `codesign` (`352d3ec8`); `make release`
   preflight, `xcodebuild archive`+`-exportArchive` (`tools/ExportOptions.plist`),
   `tools/package-release.sh` (notarize + staple app, `.dmg` with `/Applications`
   link, sign + notarize + staple dmg, spctl checks), `SIGN=dev|devid`,
   `NOTARIZE=0|1`, runbook §0 (this commit). Verified: default `make release`
   fails fast with a plain preflight message; `make release SIGN=dev` builds a
   dmg; the devid packaging steps were only dry-run (`DRY_RUN=1`).
   **Still to do once the signing prerequisites exist:** run `make release`
   end to end, fix whatever Developer ID export/notarization rejects, and run
   the Gatekeeper check on another Mac / the VM (item 2).
   (Original item text follows.) **Item 1 — Release build (code parts).** `REV` stamping (Makefile, three
   `Info.plist`s incl. Provider's hardcoded `1.0`/`1`, Go `-X main.revision`,
   `dist/KopiaBrowser-$(REV).dmg`); per-config entitlements without the
   `/tmp` exception; `.dmg` packaging; preflight; sign/notarize/staple steps
   stubbed behind preflight until the signing prerequisites exist.
4. **OPTIONAL, low priority — Item 2, VM tooling.** Copy/adapt `../kopiaserver/tools/vm/`
   (`lib.sh`, `deploy.sh`, `health-check.sh`, `revert.sh`); Makefile
   `vm-deploy`/`vm-health`/`vm-revert`. Needs 2 and 3. Re-check VM facts
   (macOS 26.6.2 guest, `ssh macvm`, `utmctl` path) first.
5. **OPTIONAL, low priority — Item 4, automated tests.** Real-`SecItem*` test hosted in the app; cross-process
   VM test `tools/vm/keychain-test.sh` (`make vm-test`); manual runbook
   checklist for iCloud sync and screen-lock.
6. **Docs.** `runbook.md` §0 release flow + revision lookup, -34018
   troubleshooting entry, first-run note that the password syncs via iCloud
   Keychain, source-builder (no paid account) note in `README.md`.

**Blocked on the user (signing — see Briefing):** Developer ID Application
certificate; App IDs with App Groups + Keychain Sharing; three Developer ID
provisioning profiles (tell me the names); `xcrun notarytool
store-credentials` (user runs it); choice of second Mac for the iCloud test.
These gate only the signed/notarized parts of item 1 and the iCloud check —
steps 1–2 and the code parts of 3 can proceed without them.

## Restart instructions, 2026-09-19 (013 planning session — read this first)

State at the end of the planning session: **planning only, no code changed.**

- Branch `013-release-keychain-icloud-auth`, cut from `main` after `main`
  was fast-forwarded to include `evict-hierarchy-proposal` (091/092/076).
  Only this file has been edited; commits `fe3bd96a` and `2a54b923`. Confirm
  with `git status --short` (expect clean) and `git log --oneline -3`.
- Everything decided is in "Decisions" and "Work plan" below. Settled: release
  is for the user **and other people** (notarized Developer ID `.dmg`
  mandatory), iCloud sync **default-on**, Keychain in **Debug too**, paid
  account (team `L3UL39T9CD`). Do not re-ask these.

**Next steps, in order:**

1. **A.0** — one-liner in `app/KopiaExtension/CredentialStore.swift:44`:
   drop `.completeFileProtection` from the `Data.write` options. Add/adjust a
   test if one covers it; run `make test-swift-app`. Safe to run only after
   `ps aux | grep -i -E "kopiabrowser|Provider.appex" | grep -v grep` shows no
   live Provider (skill `kopiabrowser-deployment` rules 1, 4) — building is
   what's risky, not editing.
2. **Work item 1** (release build: `REV` stamping, Provider `Info.plist`
   version keys, per-config entitlements dropping the `/tmp` exception,
   `.dmg` + notarize + staple) and **item 3** (Keychain backend, both
   configs, -34018 fallback, migration, data-protection keychain, sync
   default-on) — parallelizable. Then item 2 (`tools/vm/` copied from
   `../kopiaserver/tools/vm/`), then item 4 (tests).
3. **Signing is blocked on the user** (briefing section, items 1–4): a
   Developer ID Application certificate (none in the keychain as of
   2026-09-19 — check `security find-identity -v -p codesigning`), Developer
   ID provisioning profiles for the three bundle IDs, and a notarytool
   keychain profile (the user runs `xcrun notarytool store-credentials`
   themselves). Until these exist, do the code/unit-test parts and stub the
   sign/notarize steps behind preflight; ask the user for the profile names.

**VM facts** (`macOS 2`, macOS 26.6.2): UTM VZ guest, running as of
2026-09-19; `ssh -o BatchMode=yes macvm` works (192.168.64.14, key auth);
`utmctl` is at `/Applications/UTM.app/Contents/MacOS/utmctl` (not on PATH).
`~/Deploy` in the guest holds only kopiaserver apps. The workflow model is
`../kopiaserver/prompts/runbook.md` "VM-based testing"; the global
`fskit-vm-debugging` skill is FSKit-specific and mostly not applicable.

**Rules for this session's successor:** never build/rebuild/kill against a
live domain without checking `ps aux` first; `log` is shadowed — use
`/usr/bin/log`; use `editinacme -nw <files>` to open files for the user;
don't publish as an Artifact unless asked; the prompt's earlier
"Session handoff, 2026-09-19" section below is about the 091/092 Debug
install and is independent of this work.

## Session handoff, 2026-09-19 (restart + install the pending update — read this first)

Written so the user can restart the assistant (and, if wanted, the app) and
pick up exactly where the 2026-09-18 session ended. This issue's own design
below is untouched; the handoff lives here only because the user asked for
it to be recorded in 013.

**Code state.** Branch `evict-hierarchy-proposal` (not merged to `main`).
Everything from the 091/092 work is committed in one commit (subject starts
`092:`; `git log -1`). Nothing is left uncommitted except whatever you do next.

**What "the update" is, and where it already is.** The update is the subpath
fix set, and it is **already built and installed** — no install step is
outstanding for the Debug flow:

- `app/build/Debug/KopiaBrowser.app` was built 2026-09-18 21:11 (`make app`),
  registered with LaunchServices (`lsregister -f -R -trusted`, never `-u`),
  and launched. The `make test-swift-app` run right after also refreshed the
  DerivedData copy (`~/Library/Developer/Xcode/DerivedData/KopiaBrowser-*/Build/Products/Debug`);
  **both registered copies carry the new code**, so whichever one
  LaunchServices resolves for `Provider.appex` is fine.
- Contents: slices rebase onto their own subtree (`DescendVia`), the
  subpath commit refreshes the read+upload handles before splicing, a
  commit-only guard refuses a slice whose store root *is* the whole source's
  root object (mounting is never refused), the full-source toggle ignores
  slices (`fullSourceReadWriteDomain`), the `DomainRegistry` seam, and a
  bordered "Unmount" button with a confirmation dialog in the picker, slice
  rows placed under their source.
- Live state at handoff: **no domains mounted**, `DomainConfig` is `[]`, no
  `Provider.appex` running, only the KopiaBrowser UI app (pid changes per
  launch). Repo `rjkroege@adaskin:/a` is clean (latest snapshot `kb02d0c2…`,
  9.1TB, 0 whole-source copies) after the user's own cleanup.

**After a restart, first steps** (in order):

1. `git log -1 --stat` and `git status --short` to confirm the commit.
2. `ps aux | grep -i -E "kopiabrowser|Provider.appex" | grep -v grep` —
   expect only the UI app, no Provider. If the app isn't running:
   `open app/build/Debug/KopiaBrowser.app`. If a rebuild is ever needed with
   slices mounted, **unmount every slice first** (skill
   `kopiabrowser-deployment` rules 1, 4 and 10); never `kill` a Provider.
3. Live verification that has **not yet been done** (deployed, never tried
   live): mount one slice from the picker. Expect the row under its source,
   a visible "Unmount" button, and a confirmation dialog on click. Then
   `ps aux | grep Provider.appex` to see which copy serves it, the log line
   `opened domain <name>`, and `fileproviderctl dump` showing
   `stream reset: no`. Read the picker/extension log lines with
   `/usr/bin/log show --last 10m --info --predicate 'subsystem == "org.liqui.kopiabrowser"'`
   (bare `log` is shadowed on this machine).
4. Read `prompts/092-improve-subpath-mounting-ui.md` (why it all happened,
   incl. the still-open Finder-sidebar "Unmount" item) and the memory note
   `project_092_subpath_lineage_corruption.md`.

**If the intent is a *Release* install** (this issue's own subject): no
Release build was made in this session. When wanted: check `ps aux` first,
quit the running Debug app gracefully (Cmd-Q or `osascript -e 'tell
application id "org.liqui.kopiabrowser" to quit'`), `make release`, then
`open app/build/Release/KopiaBrowser.app --args --reload-domains` — a reload,
not a fresh install, because Debug and Release share bundle IDs and the App
Group (skill rule 8). Verify with `fileproviderctl dump` (rule 5). Note that
013 Task A.0 (relax `.completeFileProtection`) is still not done and still
the top item in this issue.

**Also filed this session:** 093 (Go fixture-count tests broken by Swift
tests writing snapshots) and 094 (`EnumeratorTests` batch-size test fails).
Open coverage gap: extension framework 72.4% and Go total 73.7% vs the 80%
"logic only" bar the user set — needs seams (XPC, `performAction`,
scripting hooks, `cmd/` mains); `DomainModel` 80.9% and Go core 86.1% are done.

> **2026-09-19 update:** `main` was fast-forwarded to include the
> `evict-hierarchy-proposal` work (091/092, 076); the "not merged to `main`"
> remark above is now stale. 013 work happens on branch
> `013-release-keychain-icloud-auth`, cut from that `main`.

## Decisions, 2026-09-19 (from the user — these are settled)

- **Release audience: the user *and other people*.** The `.dmg` produced by
  `make release` must install and run on an arbitrary other Mac. Developer ID
  signing, notarization and stapling are therefore **mandatory**, not
  optional, in the default `make release`.
- **iCloud Keychain sync is on by default** (Task B.5 resolved; no opt-in).
- **Keychain sharing applies to Debug too** (Task A.4 resolved).
- The user has a paid developer account (see the work plan).

## Work plan, 2026-09-19 (supersedes the ordering under "Task" where they differ)

**Changed premise: the user has a paid Apple Developer Program account**
(team `L3UL39T9CD`; the keychain already holds "Apple Development" and
"iPhone Distribution" certs for it). This resolves Task A.1's
verify-first risk ("does Keychain Sharing work on the free personal team?") —
it is moot for this project's own builds. It does **not** remove the need to
support source builders who lack a paid account; see "Note for users who
compile from source without a paid account" below.

End state: **one `make release`** produces a signed, version-stamped release
build; a scripted VM deployment installs it in the macOS VM; the repository
password lives in a shared Keychain item; an automated test proves it.

Order: A.0 (interim one-liner, independent) → 1 → 3 → 2 → 4. Items 1 and 3
can be developed in parallel, but 2 and 4 need both.

### 1. Release build — a single `make release`

Today `make release` (012) builds the Go archive with `KFPTAGS=release` and
an Xcode `Release` configuration, signed with the automatic "Apple
Development" identity — fine for this Mac, not deployable elsewhere. Goal: one
command, no manual steps between source and a deployable artifact.

- **Git-revision tagging (required).** Every release build records the
  revision it was built from, computed once in the Makefile as
  `REV := $(shell git describe --always --dirty --abbrev=12)` (yields
  `bebdbdf3a1c2` or `bebdbdf3a1c2-dirty`; will yield `v1.2-3-gabc…` for free
  once the later tagging scheme lands — deliberately no tag logic now).
  Stamp it in all of:
  - `CFBundleVersion` = `git rev-list --count HEAD` (monotonic integer),
    `CFBundleShortVersionString` = `1.0`, plus a custom Info.plist key
    `KopiaGitRevision` = `$(REV)`, on **all three** bundles. Note the
    Provider's `Info.plist` hardcodes `1.0`/`1` today
    (`app/Provider/Info.plist:19-22`) — switch to `$(MARKETING_VERSION)` /
    `$(CURRENT_PROJECT_VERSION)` so `xcodebuild` command-line overrides reach it.
  - The Go archive: `-ldflags "-s -w -X main.revision=$(REV)"` (or the FFI
    package equivalent), logged once at extension startup so the running
    revision is visible in unified logging and in `fileproviderctl`-era
    triage (the skill's rule 3/6 "which binary is actually live?" question
    becomes a one-line `defaults`/log lookup instead of `strings`).
  - The artifact name: `dist/KopiaBrowser-$(REV).dmg`.
  - A dirty tree is allowed but visibly `-dirty`; `make release` prints the
    revision at start and end.
- **Signing.** Release configuration signs with **Developer ID Application**
  (the proper identity for a Mac app distributed outside the App Store,
  needed to run cleanly on any Mac, and — unlike an Apple Development
  profile — not locked to a device list, so the VM in item 2 needs no device
  registration). Hardened runtime is already on (`ENABLE_HARDENED_RUNTIME =
  YES`). Requires the account-side setup in the briefing below.
- **Package as a `.dmg`** (app plus an `/Applications` symlink; `hdiutil`,
  or `create-dmg` if we accept the dependency), sign the dmg with the
  Developer ID identity, then **notarize + staple** (`xcrun notarytool
  submit --keychain-profile … --wait`, `xcrun stapler staple` on both the
  app and the dmg). This is the default — the release must pass Gatekeeper
  on someone else's Mac. `make release NOTARIZE=0` exists only to skip the
  (minutes-long) notarization for local iteration and prints that its output
  is not distributable. Final check inside the target:
  `spctl -a -t open --context context:primary-signature -v <dmg>` and
  `spctl -a -vv <app>` must both report `accepted, source=Notarized Developer ID`.
- **Entitlements for distribution.** Both entitlements files carry a
  "Development convenience … Remove for distribution builds" `/tmp/kopiabrowser-testrepo/`
  read-write temporary exception. Release must build without it (per-config
  `CODE_SIGN_ENTITLEMENTS`, or a Release-only file). Consequence for item 2:
  in the VM the test repository is reached through the normal
  user-selected-file path, not the `/tmp` exception.
- **Preflight** fails fast with a plain message if the Developer ID
  identity, provisioning profiles, or notarytool profile are missing —
  rather than a deep `codesign` error.
- **Other people's Macs — the Developer-ID-specific traps to design for:**
  every executable in the bundle (app, `Provider.appex`, framework, any
  bundled CLI such as 031's `kopia-paths`) must be signed with hardened
  runtime and a secure timestamp or notarization rejects it; the embedded
  Developer ID provisioning profiles must match the entitlements exactly;
  and nothing in the build may assume this Mac's team-local state (paths,
  DerivedData, `/tmp` fixtures).
- Extend `runbook.md` §0 "Release build" with the one-command flow and the
  revision-stamp lookup.

### 2. VM deployment

The project already has a macOS VM (UTM/VZ, `macOS 2`, macOS 26.6.2,
guest running, `ssh macvm` works — alias in `~/.ssh/config`, key auth) and a
proven workflow in the sibling project: `../kopiaserver/prompts/runbook.md`
"VM-based testing" and `../kopiaserver/tools/vm/{lib,deploy,health-check,revert}.sh`.
This repo has no `tools/vm/` yet and its own skill
(`kopiabrowser-deployment`) is host-only; the global `fskit-vm-debugging`
skill covers the same VM but is FSKit-specific (this project is FileProvider,
no `fskitd`), so its device-registration/`fskitd` parts mostly don't apply —
its deploy/revert/health-check *shape* does.

- Add `tools/vm/` here (copy + adapt from kopiaserver): `lib.sh` (host alias,
  `ssh_reachable`), `deploy.sh`, `health-check.sh`, `revert.sh`; Makefile
  targets `vm-deploy` (= `make release NOTARIZE=0` then rsync — or the
  notarized zip), `vm-health`, `vm-revert`.
- Deploy = `rsync -a --delete app/build/Release/KopiaBrowser.app
  macvm:~/Deploy/`, `xattr -cr`, `open`. **Quit any running guest instance
  gracefully first** — kopiaserver hit a real two-instance bug (2026-09-16)
  when `rsync --delete` replaced a live bundle; and here a live
  `Provider.appex` replaced under `fileproviderd` triggers the same
  stream-reset the `kopiabrowser-deployment` skill warns about (the guest's
  domains are disposable, but the test would then measure the wrong thing).
- **Test the artifact the way another Mac receives it.** `rsync` does not set
  `com.apple.quarantine`, so an rsync'd app never exercises Gatekeeper. For
  the release check, copy the `.dmg` to the guest, set the quarantine
  attribute (`xattr -w com.apple.quarantine "0081;$(date +%s);Safari;" file.dmg`),
  mount it, drag/copy the app out, and `open` it — this is the closest
  scripted approximation of a download, and it verifies the notarization
  ticket end to end. Keep the plain rsync path for fast dev iteration.
- Guest test repository: adapt kopiaserver's `sync_testrepo` idea (rsync a
  small fixture repo into the guest); `tools/mkrepo.sh` here already builds
  the deterministic 3-snapshot fixture.
- Open guest questions to answer while building this, not assumed: does a
  Developer-ID build register its `Provider.appex` without the manual
  System Settings step (FileProvider extensions normally don't need one,
  unlike FSKit — verify), and does the guest's keychain behave with the
  login password removed (item 3 depends on it).

### 3. Keychain password saving

Implements Task A below, with these decisions/changes from the original text:

- **A.1 resolved** (paid account) — proceed; do no "surface to user" step.
- **A.4 changed (decided by the user):** enable Keychain in **both** Debug
  and Release, not Release only — the motivating outage
  (`.completeFileProtection` while locked) hit a Debug build. Debug uses
  automatic signing (Xcode manages the profile); Release uses the Developer ID
  profiles. Tests must use a distinct keychain service/account namespace and
  never write synchronizable items, so a Debug/test run can't pollute the
  user's real iCloud-synced item.
- **Task B default (decided):** `kSecAttrSynchronizable: true` on write, on by
  default. Practical consequences to build in: sync only actually happens if
  the user has iCloud Keychain enabled (otherwise the item stays local — no
  error, log it once); other users get the same default, so the first-run UI
  and `runbook.md` must state plainly that the repository password syncs via
  the user's iCloud Keychain; and I recommend (not required) a small
  "Sync via iCloud Keychain" switch in settings so someone can turn it off
  and have the item rewritten device-only. Migration from the legacy file
  writes the synchronizable item.
- **Fallback for unentitled builds:** `CredentialStore` selects its backend
  at build time via a compilation condition (`KEYCHAIN_SHARING`, set by an
  xcconfig together with the `keychain-access-groups` entitlement) and at
  runtime treats `errSecMissingEntitlement` (-34018) as "use the file store"
  with one clear log line — so a build without the entitlement degrades
  instead of failing (see the source-builder note).
- Use the data-protection keychain (`kSecUseDataProtectionKeychain: true`)
  — required for `kSecAttrSynchronizable` later, and avoids legacy
  login-keychain ACL prompts.
- Keep the two-function public interface; Task A.5 (migration from the
  legacy file) and A.6 (-34018 runbook entry) unchanged.
- Do A.0 first regardless.

### 4. Automated test

- **Unit (pure logic, host):** put the backend behind a small protocol;
  test selection, migration (file present + Keychain miss → copy → stop
  reading file), -34018 fallback, and key derivation with an in-memory
  fake. Runs in `make test-swift-app`.
- **Real Keychain (host):** a test hosted in the signed app
  (`TEST_HOST`/`BUNDLE_LOADER`, as `test-swift-app` already does) doing real
  `SecItem*` add/read/update/delete with the entitlement.
- **Cross-process, in the VM (the one that actually proves the feature):**
  `tools/vm/keychain-test.sh` — deploy the release build; launch with a
  password-setting hook (a `--set-test-credential` launch arg beside
  `--reload-domains`/`--add-domain`); add a domain against the guest test
  repo; assert the **extension** process opened the repo (log
  `opened domain …`), i.e. it read the app-written item; assert no file was
  written under `credentials/`; then seed a legacy file in a second pass and
  assert migration. Wire as `make vm-test`.
- **Not automatable:** iCloud sync between two Macs (Task B.6) — manual
  checklist in `runbook.md`. The VM is a candidate second Mac, but iCloud
  sign-in/iCloud Keychain inside a VZ guest is unproven — see risk below.
  Screen-lock behavior (`AfterFirstUnlock`) is likewise a manual check.

## Briefing: actions Robert needs to take (app signing etc.)

Things only the account holder can do. None require code; 1–4 block item 1's
signed build, 5 blocks Task B's tests. Current state, checked 2026-09-19:
the keychain has "Apple Development: Robert Kroeger (5MYWGZ84LW)" and
"iPhone Distribution: … (L3UL39T9CD)" — **no "Developer ID Application"
identity**, and the iPhone Distribution cert is not usable for a Mac app.

1. **Create a Developer ID Application certificate** for team L3UL39T9CD
   (Xcode → Settings → Accounts → Manage Certificates → + → Developer ID
   Application; or developer.apple.com → Certificates). Account Holder role
   is required for this certificate type. Confirm with
   `security find-identity -v -p codesigning`.
2. **Register/confirm the App IDs** (the release goes to other people, so
   these Developer ID profiles/certs are on the critical path) at developer.apple.com → Identifiers:
   `org.liqui.kopiabrowser`, `org.liqui.kopiabrowser.provider`,
   `org.liqui.kopiabrowser.extension`, each with **App Groups**
   (`L3UL39T9CD.org.liqui.kopiabrowser`) and **Keychain Sharing** enabled.
   (For Debug builds, Xcode's automatic signing will do this on its own
   once the entitlement is added; Developer ID does not.)
3. **Create three Developer ID provisioning profiles** (Profiles →
   + → Distribution → Developer ID, one per App ID) and download/install
   them. On macOS a Developer ID app using `keychain-access-groups` must
   embed one. I will wire them into the build by name; tell me the profile
   names (or place them in `~/Library/Developer/Xcode/UserData/Provisioning
   Profiles/`).
4. **Set up notarization credentials** once:
   `xcrun notarytool store-credentials kopiabrowser-notary --apple-id <id>
   --team-id L3UL39T9CD --password <app-specific-password>`
   (app-specific password from appleid.apple.com → Sign-In and Security).
   I will not handle the password; run this yourself (`! xcrun notarytool …`
   in the prompt is fine).
5. **For the iCloud-sync tests (Task B):** decide which second Mac to use.
   If the VM: sign an Apple ID into the guest (System Settings) and enable
   iCloud Keychain — this may not work in a VZ guest; if it doesn't, a real
   second Mac (or dropping automated iCloud verification) is the fallback.
6. **Decisions:** all settled 2026-09-19 — see "Decisions" above (release
   is for others too, so notarization and a `.dmg` are mandatory; iCloud sync
   default-on; Keychain in Debug too). Nothing outstanding here.
7. **Before I run anything against a live domain:** I will follow the
   `kopiabrowser-deployment` skill — no `make app`/`make release` while
   `Provider.appex` is live for a real domain unless you say so, and item 2's
   `vm-deploy` only ever touches the VM.

## Note for users who compile from source without a paid Apple Developer account

The project owner has a paid Apple Developer Program account, and the
official release build (Developer ID signed, notarized, Keychain-backed) needs
one. **Anyone building from source without one can still build and run it**,
with these differences — this must be documented in `README.md` and
`runbook.md` §0 when item 1 lands:

- A free account ("Personal Team", Xcode → Settings → Accounts → sign in
  with an Apple ID) can sign an Apple Development build for **their own Mac
  only**. It cannot notarize or produce a Developer ID build, and Apple
  Development profiles are locked to registered devices, so the result will
  not run on other Macs.
- **Change the team:** `DEVELOPMENT_TEAM = L3UL39T9CD` (the
  `project.pbxproj`) and the `L3UL39T9CD.org.liqui.kopiabrowser` App Group
  string (both `.entitlements` files and `Shared/SharedConstants.swift`) must
  be replaced with your own team ID; bundle IDs may also need a unique
  prefix, since `org.liqui.*` belongs to another team.
- **No Keychain sharing.** `keychain-access-groups` needs a provisioning
  profile a free account can't get for this entitlement set, so build without
  the `KEYCHAIN_SHARING` condition/entitlement (a build variable, e.g.
  `make release KEYCHAIN=0`, planned in item 1/3); the repository password
  then stays in the `0600` App Group file store, which is the existing
  behaviour. (Also add the runtime fallback on -34018 described in item 3, so
  a wrong configuration degrades rather than fails.) Consequently: no iCloud
  Keychain sync of the password either.
- **`make release` for free-account builders** should use `SIGN=dev
  NOTARIZE=0` (or equivalent) and skips Developer ID/notarization
  preflight; the revision stamp still applies.
- The App Group container on macOS needs the Team-ID-prefixed form above;
  a free team supports that for Debug/dev builds.

## Goal

Move the release target's repository password off the P5 dev file-store and
onto a real, app↔extension-shared Keychain item, then (separately) offer
iCloud Keychain sync of that password across the user's Macs.

## Context

Current state (`app/*/CredentialStore.swift`, design.md §8): the P5 dev
deviation stores the repo password as a `0600` file under
`credentials/<b64-account>` in the App Group container, because sharing a
real Keychain item between the app and the `Provider` extension needs a
`keychain-access-groups` entitlement, which needs a provisioning profile —
more than the bare "Apple Development" cert `make app` currently signs with.
`CredentialStore`'s public surface is already minimal
(`setPassword(_:account:)` / `password(account:)`), so a backing-store swap
doesn't ripple into `DomainModel`/session code. This is the planning
resolution for what was originally "propose sub-work items for the release
target to read the kopia auth from keychain, and sync the auth used in
KopiaBrowser to iCloud keychain" — two separable capabilities below.

**Priority raised to high, 2026-09-04, after a live incident makes the
urgency concrete.** `CredentialStore.setPassword` (`CredentialStore.swift:44`)
writes the file with `.completeFileProtection`
(`Data.write(to:options:)`, `[.atomic, .completeFileProtection]`) — this
protection class makes the file's encryption key unavailable **for as long
as the device stays locked**, not just at boot. Domain "a" hit this live:
the Mac's screen was locked overnight; every `item.create`/session-open call
for that entire window failed with `"no stored credential for account"` /
`"no stored repository password"`, from **both** the extension and the app
process (confirmed identical failure from both — same `CredentialStore`
code, ruling out an extension-specific sandbox issue). The moment the user
unlocked the screen (`loginwindow`'s `LWScreenLock startUnlock`, confirmed
in the unified log at 05:39:02), the very next credential read succeeded
and a real snapshot committed 26 seconds later (05:39:26) — file-for-file
proof of the mechanism, not a guess. Matches
[[project_credentialstore_test_hang]] (a memory note from an earlier
session), which hit the same `.completeFileProtection`-needs-an-unlocked-
session cause in a different context (a test hang, not a live outage).

**Why this defeats the point of a FileProvider extension**: it's meant to
keep materializing/syncing content in the background, including while the
screen is locked (that's the whole value of a background daemon vs. a
foreground app). `.completeFileProtection` is the most restrictive Data
Protection class — appropriate for the most sensitive data, but wrong for
something a background process must keep reading. This task's own plan
already specifies the right class for the Keychain replacement (Task A.3
below, `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly` — available after
the *first* unlock post-boot and stays available across subsequent
locks) — landing A as originally scoped would have prevented this incident
entirely.

**Scoping gap worth resolving explicitly**: Task A.4 gates the Keychain
backend to `#if RELEASE_BUILD`, leaving Debug on the file store
indefinitely — but the live domain in this incident, like all of this
project's day-to-day development, runs Debug builds (`app/build/Debug` /
the DerivedData copy), not Release. As scoped, landing A wouldn't actually
fix the incident that motivated raising this issue's priority. Options: (a)
extend Task A to both configurations (Keychain sharing has no reason to be
Release-only, unlike the iCloud-sync half in Task B, which is more clearly
a release-quality feature), or (b) as a cheap interim mitigation
independent of the full Keychain migration, change the *existing* file
store's protection class from `.completeFileProtection` to
`.completeFileProtectionUnlessOpen` or drop the file-protection option
entirely (the `0600` POSIX permission bit is already the access control for
this dev-only store — Data Protection was defense-in-depth, not the
primary guard) — small, safe, immediately deployable, and orthogonal to
whether/when the full Keychain work lands.

## Task

### A.0. Interim mitigation (new, 2026-09-04) — do this first, independent of A/B

Before the full Keychain migration lands, stop the existing file store from
going dark on every screen lock: change `CredentialStore.setPassword`
(`CredentialStore.swift:44`) off `.completeFileProtection`. This is a
one-line, low-risk change orthogonal to the Keychain work — the `0600` POSIX
permission is the store's actual access control; Data Protection was
defense-in-depth on top of it, not the primary guard, so relaxing it doesn't
meaningfully weaken the dev-store's security posture while fixing a
background-availability bug that currently affects every Debug build (i.e.
the domain running today). Also resolve the Task A.4 scoping decision below
(extend Keychain sharing to Debug too, vs. leave Debug on the file store
permanently) so this interim fix has a defined end state rather than staying
interim forever.

### A. Local Keychain sharing (app ↔ extension), gated to the release target

1. *(Resolved 2026-09-19: paid account — see "Work plan".)* Enable the Keychain Sharing App ID capability for
   `org.liqui.kopiabrowser`/`.provider`/`.extension`. **Risk/verify-first:**
   confirm this works under the free "Apple Development" personal-team
   signing already in use — if it needs a paid Developer Program membership,
   surface that to the user before writing code.
2. Add `keychain-access-groups` to `Provider.entitlements` and
   `KopiaBrowser.entitlements`, both `$(AppIdentifierPrefix)org.liqui.kopiabrowser`.
3. New `CredentialStore` backend using `SecItemAdd`/`SecItemCopyMatching`/
   `SecItemUpdate`/`SecItemDelete` against `kSecClassGenericPassword`,
   `kSecAttrAccessGroup` = the group from step 2,
   `kSecAttrAccessible = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`
   (no sync yet). Keep the two-function interface unchanged.
4. **Gate to [[012-release-build-make-target]], not Debug**: `#if
   RELEASE_BUILD` in `CredentialStore.swift` selecting the backend, mirroring
   the Go side's `KFPTAGS=release` convention.
5. **Migration**: on first Release launch, if a Keychain lookup misses but
   the legacy `credentials/<b64-account>` file exists, read it, write it
   into Keychain, stop reading the file.
6. Classify `errSecMissingEntitlement` (-34018) explicitly and add a
   `runbook.md` troubleshooting entry — the most likely first-run failure
   mode if provisioning is misconfigured.
7. Testing: real `SecItem*` calls need real entitlements/provisioning, so
   reuse the hosted-in-the-app `TEST_HOST`/`BUNDLE_LOADER` pattern
   `test-swift-app` already uses, or fall back to a protocol-abstracted mock
   for pure logic and leave real-Keychain verification to a manual runbook
   checklist item.

### B. Sync the release target's auth to iCloud Keychain

Layered on A, not a replacement.

1. Scope decision **(needs the user)**: only the repository *password*
   travels via Keychain sync — the kopia *config* (backend params) stays in
   the App Group container and does not sync; a second Mac still needs the
   existing import flow (`runbook.md` §8).
2. `kSecAttrSynchronizable: true` when writing (off by default).
3. Read with `kSecAttrSynchronizable: kSecAttrSynchronizableAny` so a lookup
   finds either a device-only item (from A) or a synced one.
4. Security-posture note for the user: an iCloud-synced item leaves the App
   Group sandbox boundary, protected instead by the iCloud account + device
   passcode/Advanced Data Protection.
5. **Resolved 2026-09-19: default-on** (see "Decisions"). Original question:
   default-on
   vs. an explicit opt-in toggle ("Sync repository password via iCloud
   Keychain"), given the sandbox-boundary tradeoff in item 4.
6. Testing: no automated test is meaningful (needs two Macs on the same
   iCloud account) — scope as a manual QA checklist in `runbook.md`.

**Sequencing:** A.1–A.7 first (A.1 is most likely to surface an unexpected
blocker — verify before writing Keychain code). B is smaller in code but
carries a product decision (B.5) that should go back to the user before
implementation starts.

## Acceptance criteria

Original criteria (A, B) plus how they landed:

- A: repository connection readable/writable from both app and extension via a shared
  Keychain item, under the release build — **met** (now the whole repository, 095/096;
  live-verified 2026-09-20). The Debug file-store fallback and the file → Keychain
  migration were removed with `CredentialStore`.
- B: sync verified across two Macs on the same iCloud account — **met**. First shown
  2026-09-20 (VM picked up the repository from iCloud Keychain on install, no token
  pasted). Formally closed 2026-09-22/23: a fresh token pasted on this Mac propagated
  to the VM automatically, confirming the sync path in the direction that matters
  (a write here reaches another Mac) — see the "Status" section above for the full
  incident, including the discovery that a *deletion* propagates the same way (to
  every synced Mac, not just one). The default-on-vs-opt-in decision was superseded
  by 095 (one repository, permanently, synced).
- Release: `make release` produces a Developer ID signed, notarized, stapled dmg that
  passes Gatekeeper — **met** 2026-09-20; rebuilt from a clean commit 2026-09-21.

## Notes

Blocks [[030-kopia-paths-phase2-auth]] (`kopia-paths`'s own Phase 2 auth
depends on this landing first). Referenced by [[028-kopia-paths-cli]] §12 as
"the production release" trigger.

**Personal-skill cross-reference, 2026-09-04**: the "is the user logged
in?" check in the `troubleshooting-checklist` skill
(`~/.claude/skills/troubleshooting-checklist/SKILL.md`) exists *because of*
this issue's motivating incident — it's a workaround for exactly the gap
this issue closes (`.completeFileProtection` / a `kSecAttrAccessibleWhenUnlocked`-class
Keychain item being unreadable while locked). Once Task A lands with
`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly` (and A.0's interim fix
lands even sooner), credential reads for this project stop depending on
session-unlock state, and that checklist item stops being relevant *for
this specific failure mode* — it's still worth keeping in the general
skill for other Data-Protection-gated resources elsewhere, but this
project's own auth debugging shouldn't need it once A/A.0 ship. Revisit the
skill's KopiaBrowser-specific incident note (in its own "Notes" section)
if this project stops being the motivating example.
