---
id: 013
title: "Release target: Keychain-shared auth + iCloud Keychain sync"
status: backlog
priority: high
type: feature
created: 2026-08-07
updated: 2026-09-19
tags: [credentialstore, keychain, security, release]
---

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

1. Enable the Keychain Sharing App ID capability for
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
5. **Open question for the user, not resolved unilaterally**: default-on
   vs. an explicit opt-in toggle ("Sync repository password via iCloud
   Keychain"), given the sandbox-boundary tradeoff in item 4.
6. Testing: no automated test is meaningful (needs two Macs on the same
   iCloud account) — scope as a manual QA checklist in `runbook.md`.

**Sequencing:** A.1–A.7 first (A.1 is most likely to surface an unexpected
blocker — verify before writing Keychain code). B is smaller in code but
carries a product decision (B.5) that should go back to the user before
implementation starts.

## Acceptance criteria

- A: repo password readable/writable from both app and extension via a
  shared Keychain item under the release build only; Debug still uses the
  file store; migration from file → Keychain verified on first Release
  launch.
- B: user has made the default-on-vs-opt-in decision; sync verified across
  two Macs on the same iCloud account per the manual QA checklist.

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
