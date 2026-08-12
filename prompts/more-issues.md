# Assorted Issues

Goal: to verify or fix a number of issues.

## Reading list

Read in this order before touching anything below:

1. **`design.md` §4, §5.1, §8** — domain/data model, the metadata store, and
   repository access/config/secrets. Establishes why there is deliberately
   **one** shared kopia config for every domain ("one repository at a
   time"), which is the root of issue 1.
2. **`runbook.md` §0** (build/enable, including the new restart procedure),
   **§1** (App Group container layout — `kopia/config`, `credentials/`,
   `domains/<id>/`), **§8** (pointing the tool at your own repository,
   including how to get a reconnection token via `kopia repository status
   -s -t`). §8 is exactly the recovery procedure used twice this session.

## Issues To Fix / Explain

1. why is there a .Trash folder? **RESOLVED — not ours, and inert.**

   `~/Library/CloudStorage/<domain>/.Trash` is system scaffolding, not
   application data. Every `NSFileProviderReplicatedExtension` domain gets a
   reserved trash container from the FileProvider framework itself
   (`NSFileProviderItemIdentifier.trashContainer`); `fileproviderd` creates
   the on-disk `.Trash` folder as part of the standard domain layout and
   tags it with the `com.apple.fileprovider.trash` xattr (verified via
   `mdls`/`xattr -l` on a live mount) — this happens independent of whether
   the extension implements trashing.

   KopiaBrowser explicitly opts out (design.md Q9, "no trash — feature
   cut"): `Extension.swift` returns `.noSuchItem` for
   `item(for: .trashContainer)` (line ~146) and an `EmptyEnumerator` for
   enumerating it (line ~474), and `capabilities` never advertises
   `.allowsTrashing`. So `.Trash` exists (system boilerplate) but stays
   permanently empty — nothing ever gets routed into it. Deletes in Finder
   go straight through `deleteItem`/`DomainSession.deleteItem` as real
   deletes; recovery is via `.snapshots/<older-timestamp>/` instead (Q3),
   not the trash can. Covered by
   `testItemForTrashContainerReturnsNoSuchItemWithoutTouchingFFI` and
   `testEnumeratorDispatchForWorkingSetTrashAndDirectory` in
   `ExtensionTests.swift`.

2. are the .kopiaignore files obeyed while snapshotting? write a test to show
that they are. **RESOLVED — yes.**

   `Repo.CreateSnapshot` (`gokopiafp/createsnapshot.go`) calls kopia's own
   `snapshotfs.Uploader.Upload(ctx, root, policyTree, si)` with the standard
   `policy.TreeForSource` policy tree. `Uploader.Upload` unconditionally
   wraps whatever root it's given in `ignorefs.New(...)` (see
   `kopia/snapshot/snapshotfs/upload.go`, `wrapIgnorefs`) unless
   `DisableIgnoreRules` is set, which it isn't here — and the default policy
   sets `DotIgnoreFiles: [".kopiaignore"]`
   (`kopia/snapshot/policy/policy_tree.go`). KopiaBrowser's overlay tree
   (`gokopiafp/overlay.go`, `BuildOverlay`) is a synthetic `fs.Directory`
   merging the base snapshot with the delta store, but it serves
   `.kopiaignore` like any other file, so `ignorefs` can read and apply it
   with no special-casing needed on our side.

   Test: `TestSnapshotObeysKopiaignore`
   (`gokopiafp/createsnapshot_test.go`) creates a new directory with a
   `.kopiaignore` listing `ignored.txt`, plus `ignored.txt` and `kept.txt`
   siblings, snapshots it, and asserts the uploaded tree contains
   `.kopiaignore` and `kept.txt` but not `ignored.txt`. It also confirms a
   side effect worth knowing about operationally: since the ignored file
   never appears in the uploaded manifest, `commitSnapshotToStore` can't
   resolve it and leaves its store record dirty forever — the file stays
   visible/editable locally in Finder, it just never leaves the domain
   inside a snapshot (`DirtyCount` stays 1 after commit). Passes:
   `go test ./gokopiafp/... -run TestSnapshotObeysKopiaignore -v`.

3. write a make target to build a release target: optimization, etc. show that it builds. graceful switch to it. **RESOLVED.**

   Added `make release` (`Makefile`): forces a fresh `build/libkopiafp.a`
   built with `KFPTAGS=release` (cloud-SDK storage backends,
   `gokopiafp/backends_release.go`) plus `-trimpath -ldflags "-s -w"`
   (strips symbols/DWARF), then builds the Xcode `KopiaBrowser` target with
   `-configuration Release` (Swift `-O`, vs. `-Onone` for Debug — confirmed
   via `xcodebuild -showBuildSettings`). Needed a new `GOEXTRA` make
   variable threaded into the existing `$(BUILD)/libkopiafp.a` recipe
   because Debug and Release Xcode configs both link the *same*
   `build/libkopiafp.a` path (`LIBRARY_SEARCH_PATHS` in
   `project.pbxproj` isn't per-configuration), so `make release` always
   forces a rebuild rather than relying on the file-mtime rule.

   **Builds successfully:** `make release` → `** BUILD SUCCEEDED **`,
   produces `app/build/Release/KopiaBrowser.app` (and its `.appex`/
   `.framework`). Measured effect of the release flags: archive size ~40 MB
   (release, stripped, more backends compiled in) vs. ~64 MB (dev, symbols
   intact, fewer backends) — confirms both the stripping and the backend
   swap took effect; `strings build/libkopiafp.a` shows S3/Azure/Storj
   markers only in the release build.

   **Graceful switch:** Debug and Release configurations produce identical
   bundle IDs (`org.liqui.kopiabrowser` / `.provider` / `.extension` —
   verified with `PlistBuddy` on both `Info.plist`s) and share the same App
   Group container, so switching a running Debug instance to the new
   Release build is mechanically identical to the existing "pick up a
   rebuild" procedure (runbook.md §0): quit the Debug app normally (never
   `kill -9` — see the stream-reset warning in §0), then
   `open app/build/Release/KopiaBrowser.app --args --reload-domains`, which
   disconnects/reconnects every domain in `DomainConfig.loadAll()` (App
   Group `UserDefaults`, not tied to which `.app` registered them).
   Documented in `runbook.md` §0 under "Release build (`make release`)".

4. propose (insert here) sub-work items for the release target to read the kopia
auth from keychain. And sync the auth used in KopiaBrowser to icloud keychain.
**RESOLVED — proposal below, not implemented** (this issue asks for planning,
not code; two separable capabilities: local Keychain sharing for the release
target, and iCloud-Keychain sync on top of it).

   Current state (`app/*/CredentialStore.swift`, design.md §8): the P5 dev
   deviation stores the repo password as a `0600` file under
   `credentials/<b64-account>` in the App Group container, because sharing a
   real Keychain item between the app and the `Provider` extension needs a
   `keychain-access-groups` entitlement, which needs a provisioning profile
   — more than the bare "Apple Development" cert `make app` currently signs
   with. `CredentialStore`'s public surface is already minimal
   (`setPassword(_:account:)` / `password(account:)`), by design, so a
   backing-store swap doesn't ripple into `DomainModel`/session code.

   **A. Local Keychain sharing (app ↔ extension), gated to the release target**

   1. Enable the App ID capability: in the Apple Developer portal (or via
      Xcode's "Signing & Capabilities" if automatic-signing can mint it),
      add Keychain Sharing to the `org.liqui.kopiabrowser`,
      `.provider`, and `.extension` App IDs. **Risk/verify-first item**:
      confirm this works under the free "Apple Development" personal-team
      signing already in use (`runbook.md` §0), since design.md flagged
      provisioning as the actual blocker, not the entitlement syntax itself
      — if it needs a paid Apple Developer Program membership, that's a
      prerequisite to surface to the user before writing any code.
   2. Add `keychain-access-groups` to `Provider.entitlements` and
      `KopiaBrowser.entitlements`, both set to
      `$(AppIdentifierPrefix)org.liqui.kopiabrowser` (a plain string
      constant works too once resolved, matching the existing
      `application-groups` entitlement's team-prefixed style).
   3. New `CredentialStore` backend using `SecItemAdd` /
      `SecItemCopyMatching` / `SecItemUpdate` /  `SecItemDelete` against
      `kSecClassGenericPassword`, `kSecAttrAccessGroup` = the group from
      step 2, `kSecAttrAccount` = the existing per-account key (kopia
      config path). Keep the two-function interface unchanged.
      `kSecAttrAccessible = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`
      for this slice (no sync yet — see part B).
   4. **Gate to the release target, not Debug**: keep the file-backed store
      for `make app` (Debug) so day-to-day dev iteration stays signable
      without provisioning-profile friction; switch to the Keychain backend
      only for `make release` (added in issue 3 above). Mechanism: a Swift
      active-compilation-condition set per Xcode configuration (mirrors the
      Go side's `KFPTAGS=release` convention), `#if RELEASE_BUILD` inside
      `CredentialStore.swift` selecting the backend.
   5. **Migration**: on first Release launch, if a Keychain lookup misses
      but the legacy `credentials/<b64-account>` file exists, read it,
      write it into Keychain, and stop reading the file — so a tester
      moving from a Debug to a Release build doesn't get silently logged
      out of their repository.
   6. Error-path coverage: `errSecMissingEntitlement` (-34018) is the
      specific failure design.md already hit once verifying this
      constraint — classify it explicitly (rather than a generic Keychain
      failure) and add a runbook troubleshooting entry, since it's the most
      likely first-run failure mode if provisioning is misconfigured.
   7. Testing: real `SecItem*` calls need the actual entitlements +
      provisioning to work, so this can't be a plain `swift test` unit
      (same constraint `test-swift-app` already works around via
      `TEST_HOST`/`BUNDLE_LOADER` — reuse that hosted-in-the-app pattern,
      or fall back to a protocol-abstracted mock for the pure logic and
      leave real-Keychain verification to a manual runbook checklist item).

   **B. Sync the release target's auth to iCloud Keychain**

   Layered on top of A, not a replacement — treat as a separate follow-on
   slice with a different risk profile (needs a second Mac to actually
   verify, and a real security-posture decision, not just code).

   1. Scope decision **(needs the user, not a default)**: only the
      repository *password* can travel via Keychain sync
      (`kSecAttrSynchronizable`). The kopia *config* (backend params —
      bucket, keys, endpoint for cloud backends) lives in the App Group
      container and does **not** sync via iCloud Keychain; a second Mac
      still needs the existing import flow (`runbook.md` §8 — token or
      config-file import) to get the config itself. Worth stating
      explicitly so "sync the auth" doesn't get mis-read as "a second Mac
      just works with no setup."
   2. Set `kSecAttrSynchronizable: true` when writing (a parameter on the
      Keychain-backed `setPassword`, off by default — see the toggle
      question in item 5).
   3. Read with `kSecAttrSynchronizable: kSecAttrSynchronizableAny` so a
      lookup finds either a pre-existing device-only item (from A) or a
      synced one — needed so turning sync on later doesn't orphan
      passwords already stored device-only.
   4. Security-posture note to put in front of the user before defaulting
      this on: an iCloud-synced item leaves the App Group sandbox boundary
      and is instead protected by the user's iCloud account + device
      passcode/Advanced Data Protection. design.md §8 already treats the
      repository password/token as a secret worth deliberate handling
      (`runbook.md` §8's "no CLI flag for the token" reasoning) — the same
      care should apply here.
   5. **Open question to raise with the user, not resolve unilaterally**:
      default-on (convenience — the presumed point of asking for this) vs.
      an explicit opt-in toggle in the app UI ("Sync repository password
      via iCloud Keychain"), given the sandbox-boundary tradeoff in item 4.
   6. Testing: no automated test is meaningful here (requires two Macs
      signed into the same iCloud account with iCloud Keychain enabled) —
      scope as a manual QA checklist appended to `runbook.md`, not a
      `make test`/`make test-swift` target.

   **Sequencing**: A.1–A.7 first (one focused slice; A.1 is the item most
   likely to surface an unexpected blocker, so verify it before writing
   any Keychain code). B is smaller in code (largely one boolean
   attribute) but larger in verification effort and carries a product
   decision (B.5) that should go back to the user before implementation
   starts.
