---
id: 013
title: "Release target: Keychain-shared auth + iCloud Keychain sync"
status: backlog
priority: medium
type: feature
created: 2026-08-07
updated: 2026-08-12
tags: [credentialstore, keychain, security, release]
---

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

## Task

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
