---
id: 163
title: "Research: can a file's kopia snapshot history appear as macOS document versions, and what do .strictVersioning and .versionNoLongerAvailable mean for us"
status: backlog
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, versions, fetch, research, 120]
---

## Goal

Answer two separate questions, which 149's G2 proposal ran together:

1. **Consistency (small):** what fetch-time version options actually ask
   of the extension, and whether we should honour `.strictVersioning`.
2. **Feature (large):** whether, and how, a file's older kopia snapshots
   can be offered through Apple's document versions UI (File > Revert To >
   Browse All Versions, `NSFileVersion`). The kopia repository already
   keeps those versions.

## Context

- The user's comment on 2026-11-10 (149, under G2): "the implications are
  not clear to me. the versioning support is to support Apple's versionned
  file scheme? Kopia repo is a natural fit for the versionned file scheme
  as we have... versions. pull this out into its own issue."
- [[149-fp120-fetch-fidelity]] decision proposals F3 and G2.
- What the SDK headers say (MacOSX 27.2, read 2026-11-10). Question 1 only:
  - `NSFileProviderReplicatedExtension.h`,
    `NSFileProviderFetchContentsOptionsStrictVersioning`: "Set by the
    system to inform the provider that any other content version than the
    requested one will be discarded. If the provider cannot supply this
    version, it should fail with NSFileProviderErrorVersionNoLongerAvailable."
  - The same header, `fetchPartialContents`: "If the requested version
    cannot be retrieved, the provider can choose to provide a different
    version of the file, unless …StrictVersioning is set … If some content
    is returned, the item must have the corresponding version. The system
    will detect any mismatch and handle it as a remote update."
  - `NSFileProviderError.h`, `…VersionNoLongerAvailable` (-2009):
    "intended to be returned by fetchPartialContentsForItemWithIdentifier,
    when …StrictVersioning is set, to tell the system that a remote update
    happened to the item that outdated the requested version."
  - So `requestedVersion` and `.strictVersioning` are about fetching
    *the current* version consistently: one read of a file mustn't mix two
    generations. They aren't a way to browse history. With F1
    (`fetchConsistently`) we already return bytes that match the item we
    report.
- None of the FileProvider headers mention `NSFileVersion` or a versions
  browser. How the versions UI works for a FileProvider domain is unknown.
  Possibilities include: Apple's own local version store (`.DocumentRevisions-V100`)
  working on the mount or not; a separate API; or no support at all. This
  needs research.
- Related: `design.md` (snapshots as a read-only browse tree, Put Back,
  prompts/061), and the per-snapshot browsing the app already offers.

## Task

1. **Question 1.** Write 2–3 sentences for the user on what
   `.strictVersioning` changes in practice: when fileproviderd sets it
   (a partial fetch of a file that's already partly materialized), and
   what goes wrong if we ignore it (mixed bytes on disk, which F1 already
   prevents for whole fetches). Then recommend a course: honour it (149's
   ~5-line proposal), or leave it. The user decides.
2. **Question 2, research only:**
   - On the guest, check whether Browse All Versions is offered for a file
     on a KopiaTest mount, and what it shows.
   - Search Apple's documentation, WWDC sessions, and the SDK
     (`Foundation/NSFileVersion.h`, FileProvider) for any provider hook
     that supplies versions.
   - If one exists, sketch how kopia snapshots of a file (same path across
     manifests, deduplicated by ObjectID) would map onto it.
   - If none exists, say so, and list the alternatives: the app's snapshot
     browser, a "Show Versions" custom action, or Put Back.
3. Write the findings here, and propose next steps for the user.

## Acceptance criteria

- Question 1 is answered in plain terms, and the user has decided on
  `.strictVersioning`.
- Question 2 is answered with evidence (guest observation plus the source
  documentation), and a recommendation is written for the user.

## Notes

- Research only. Any implementation is filed separately.
- Guest only for live checks. Never write to the production repository.

### Findings

Branch `worktree-agent-a84469511ada28a9a` (from main 47db0afc), 2026-11-10.
Work group I of prompts/164: decisions 9, 10, 11 and 15.

#### Question 1: what `.strictVersioning` means for us

fileproviderd always passes a `requestedVersion` to `fetchPartialContents`:
the version it already holds on disk, so it never writes bytes from two
versions into one file. It sets `.strictVersioning` when part of that
file is already on disk. Then any bytes from another version get thrown
away. The header (`NSFileProviderReplicatedExtension.h`) asks for
`.versionNoLongerAvailable` instead, which fileproviderd handles as a
remote update: the reading app gets ESTALE, and the next try asks for the
new version. The flag isn't set on the first fetch of a fully dataless
file ("The system tolerates a version mismatch for the first
materialization"). Before this change we ignored the flag and served the
current bytes with the current item. Because of F1 the bytes and the
item match. fileproviderd then saw a mismatch and dropped them, so a read
cost one wasted repository fetch and still ended in the same remote-update
handling. The user decided to honour the flag (164 decision 9).

#### Decisions 9–11 (implemented)

- **9, `.strictVersioning`** (`Extension.fetchPartialContents`). With the
  flag set, the item's `itemVersion.contentVersion` (the same value
  `Item` reports) is compared with `requestedVersion.contentVersion`
  inside `fetchConsistently`'s read closure, **before** any bytes are
  read. If they differ, the fetch fails with
  `NSFileProviderError(.versionNoLongerAvailable)` and logs
  `strict version mismatch`. An edit during the read makes
  `fetchConsistently` start over, and that attempt fails the same check,
  so other bytes are never served. Without the flag nothing changes.
- **10, `fetchContents` never answers `.versionNoLongerAvailable`.** This
  was already true: `fetchContents` ignores `requestedVersion` (the header
  says it "is currently always set to nil"), and `mapError` never makes
  -2009. A test now pins it (nil, stale and current version, plus an edit
  during the fetch), and a doc comment records it.
- **11, `.knownSparseRanges`.** It is set exactly when the reported range
  is `[0, size)`, including `[0,0)` for an empty file. The header says
  the flag "is ignored if the provided range doesn't cover the entire
  file".
- Tests (`ExtensionTests.swift`, commit ce44af15, written before the fix
  in 0ac67752):
  `testFetchPartialContentsStrictVersioningRefusesAnotherVersion`,
  `testFetchContentsServesTheCurrentVersionWhateverWasRequested`,
  `testFetchPartialContentsKnownSparseRangesOnlyForTheWholeFile`.
  VM results: see "VM runs" below.
- `gokopiafp/session/partialrange.go` didn't need a change.
- The runbook §2 fetch entry documents the new log line and the flag.

#### Question 2: kopia snapshots as macOS document versions (decision 15, research only)

**How the versions UI gets its versions.** The Browse All Versions view
(NSDocument) lists `NSFileVersion.otherVersionsOfItem(at:)`, the local
versions, plus `NSFileVersion.getNonlocalVersionsOfItem(at:)`, the
versions held by a cloud provider (`Foundation/NSFileVersion.h`, MacOSX27.2
SDK).
- *Local versions* live in the volume's GenerationStore
  (`/System/Volumes/Data/.DocumentRevisions-V100`), keyed by the file's
  document ID. The system or an app adds them through NSDocument autosave
  or `NSFileVersion.addOfItem(at:withContentsOf:)`. The provider plays no
  part. Host check (scratch file, not a mount): `addOfItem` stored a
  version at `.DocumentRevisions-V100/PerUID/501/…/com.apple.documentVersions/…`
  with persistent ID `docid:15149844 on device …`.
- *Nonlocal versions* go to FileProvider. On a plain local file,
  `getNonlocalVersionsOfItem` fails with `NSFileProviderInternalErrorDomain`
  0 "No valid file provider found from URL", so Foundation asks the
  file's provider for them.

**Is there a provider hook? Yes, but it's private.**
- The **public** headers have none. Neither
  `FileProvider.framework/Headers/*.h` nor `Foundation/NSFileVersion.h`
  (MacOSX27.2) declares a way for a replicated extension to list or serve
  versions. `fetchContents`' `requestedVersion` is always nil, and
  `fetchPartialContents`' is the on-disk version (Question 1). Neither one
  browses history.
- The **SDK `.tbd` stubs and the host's dyld shared cache** show the
  plumbing, all private (read with `grep -a`, nothing executed):
  - Foundation: `getNonlocalVersionsOfItemFromFPAtURL:options:completionHandler:`
    (and `…FromBRAtURL…` for the legacy iCloud Drive path);
  - FileProvider.framework: `FPListRemoteVersionsOperation`,
    `FPFileVersion`, `_FPFetchLatestRemoteVersionOfItemAtURL`,
    `supportsRemoteVersions`;
  - fileproviderd (`FileProviderDaemon.tbd`):
    `FPDDomainFPFSBackend.listRemoteVersionsOfItem(at:includeCached:request:completionHandler:) -> [FPFileVersion]`,
    `GSRemoteVersionsManager`, `fetchThumbnails(at:versions:size:…)`;
  - the extension side: the **underscored protocols**
    `_NSFileProviderVersionListing` (selector
    `enumeratorForVersionsOfItemWithIdentifier:request:error:`, which
    returns a `_NSFileProviderVersionEnumerator`) and
    `_NSFileProviderVersionThumbnailing`.
- So an FPFS extension that conforms to `_NSFileProviderVersionListing`
  can list an item's versions for the versions browser. Contents are then
  presumably fetched through `fetchContents(for:version:)` with a non-nil
  `requestedVersion`. That is SPI: no header, no documentation, no
  guarantee across OS releases. The enumerator's methods and the version
  object's fields aren't visible without a class dump, and are guesses.
  It is probably what iCloud Drive uses.

**How kopia would map onto it (if we went the SPI route).**
- One version per distinct ObjectID of the item's path across the kTLD's
  manifests, newest first. Walk the manifests from `snapshot.list` and
  resolve the path in each (`snapshotfs` lookup, O(depth) per manifest).
  Collapse runs with the same ObjectID. Date = manifest start time (or
  the DirEntry mtime). Name = host:path of the manifest.
- Version identifier = the ObjectID, so `contentVersion` matches what we
  already report for the current version. Fetch = `Repo.ReadFile` on that
  ObjectID into a scratch file. Nothing needs storing: snapshots are
  immutable.
- Limits: the path is the key, so a moved or renamed file loses its
  history at the rename (kopia keeps no item identity across snapshots).
  Thinning removes versions as manifests go. "Restore" in the versions UI
  writes the old bytes into the live file, which is an ordinary
  `modifyItem` and next commit.

**Cost.**
- SPI route: reverse-engineer `_NSFileProviderVersionListing` and its
  enumerator (class-dump, trial and error on the guest), plus a
  `version.list` op in Go (manifest walk with a per-path cache) and a
  version-aware fetch. About 1–2 weeks with an unknown risk. It can break
  silently on any macOS update, has no App Store future (decision Q11
  aside), and fileproviderd may still gate it on something we can't see,
  such as `supportsRemoteVersions` or an entitlement.
- Local-versions route (copy kopia versions into `.DocumentRevisions-V100`
  with `addOfItem`): no SPI, but it duplicates bytes into a second store,
  would have to run for every file (or on demand, with no trigger the UI
  gives us), and the user would see them as "this Mac" versions. Not
  sensible.

**Alternatives that exist today.**
- "Restore from…" (prompts/054): mount a past snapshot r/o and copy out.
- Put Back (prompts/061): graft an old version back by reference, with no
  re-upload.
- A new **"Show Versions" custom action** (`NSExtensionFileProviderActions`,
  as "Fetch now" does): list the item's distinct versions (the mapping
  above, a public `version.list` op) in the app, and offer Open (r/o
  mount at that snapshot, revealing the file) or Put Back. Public API
  only, reuses 054/061, and costs a few days.

**Recommendation.** Don't build on the private `_NSFileProviderVersionListing`.
If per-file history in Finder is wanted, do the "Show Versions" custom
action backed by a `version.list` op (file it separately). Revisit the
native versions browser only if Apple publishes the protocol. Check each
SDK's `NSFileProviderReplicatedExtension.h` for a `VersionListing`
protocol without the underscore.

#### VM runs

Guest goldenmac, macOS 27.2, 2026-11-10.

- **Red, on ce44af15 (tests only):** ext had 203 tests, 1 skipped, 7
  failures, all in the two new tests:
  - `testFetchPartialContentsStrictVersioningRefusesAnotherVersion`:
    `stale strict fetch: nil` (no error; the url and item were served),
    and `edited strict fetch: nil`;
  - `testFetchPartialContentsKnownSparseRangesOnlyForTheWholeFile`:
    flags `rawValue: 0`, expected `rawValue: 1`, for README `[0,size)`
    and for the dirty `[0,10000)`.

  The decision-10 pin test passed, as expected: the behaviour was
  already right. app had 91 tests, 0 failures.
- **Green, on bdf91e61 (fix):** `vm-deploy` deployed bdf91e613ad2;
  `vm-health` was healthy. In `vm-test-swift ARGS=--fixture`, ext had 203
  tests, 1 skipped, 0 failures; app had 91 tests, 0 failures. `vm-fixture`
  ran after.
- **NSFileVersion on the KopiaTest mount** (the scratchpad tool
  `versionprobe`, on a new `versionprobe-163/doc.txt` and on `README.txt`):
  - `getNonlocalVersionsOfItem` fails with
    `NSCocoaErrorDomain 3328` (`NSFeatureUnsupportedError`, "the feature is
    not supported"), on both files. On a local file the error was
    "No valid file provider found". So on a mount the request does reach
    the FileProvider machinery, which answers "unsupported" for our
    provider: we don't adopt the private `_NSFileProviderVersionListing`.
  - Local versions work on the mount: `addOfItem` stored one in
    `/System/Volumes/Data/.DocumentRevisions-V100/…` (`docid:164530`), and
    `otherVersionsOfItem` listed it. It was removed again afterwards.
    These are versions an app saves on this Mac (NSDocument autosave).
    They don't come from kopia, and they aren't in the snapshots.
  - Not checked: the Browse All Versions UI in TextEdit, because the guest
    screen was locked (the coordinator said to skip it). Going by the API
    results, it would show only this Mac's local versions.

### New bugs

None.
