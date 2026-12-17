---
id: 149
title: "120 sub-prompts F and G: prove fetchContents and fetchPartialContents return bytes, item and range that agree with each other"
status: done
priority: high
type: research
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, fetchContents, partial-fetch, item-version, 120]
---

## Goal

Prove fetchContents and fetchPartialContents return bytes, item and range that agree with each other. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompts F,
  G; invariants I4, I8; its drift check (050 fixed version churn, 136 fixed
  size-0 partial, fetch goes through the writer: packages 139, prefetch
  clones 132).
- [[050-seed-prefetch-cache-from-delta-file]], [[136-empty-file-partial-fetch-no-such-file]],
  [[139-package-materialize-through-writer-sandbox]].
- `design.md` §6, §5.2, Q6; `runbook.md` §2 (per-request overhead), §3
  (prefetch).
- SDK: `fetchContents`, `NSFileProviderPartialContentFetching`,
  `NSFileProviderMaterializationFlags`, `NSFileProviderFetchContentsOptions`.
- Code: `Extension.swift` :443-592, `DomainSession.swift` :460-512,
  `gokopiafp/session` read/content.ensure/package.materialize ops.
  Tests: `commit_refetch_test.go`, `content_ensure_test.go`, `package_test.go`.
- 145 finding: `FP_snapshot` keeps directories' old version/size/mtime
  (`dir-version`, info-only in fpstate). Decide: contract problem or not.

## Task

1. F step 1: the item-before-bytes race (edit or commit between `item.get`
   and the read). Go test first; **fix it if confirmed** (re-read the item
   after the bytes, or a generation check).
2. F step 2: does the package tree match `pkg:<gen>`?
3. F step 4 is largely settled by 050. Record what residual churn is left
   (Base ObjectID changed, other-writer bytes).
4. G step 1: a property test over (size, location, length, alignment).
5. **Decision proposals:** `.versionNoLongerAvailable`, `.strictVersioning`,
   `.knownSparseRanges` (G 2-3), and the `dir-version` question.

## Acceptance criteria

- Race test (and fix if confirmed); partial-range property test in
  `make test`.
- Decision proposals in Findings.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### Findings

Branch `worktree-agent-ad13f3a6593ee0bfd` (from 32e5df17), 2026-11-09.

**F1. The item-before-bytes race: confirmed and fixed.**
- `gokopiafp/session/fetch_fidelity_test.go` (d4a9f93e) drives the op
  sequence the Swift side uses. Three races each hand back bytes that don't
  match the item:
  - an edit between `item.get` and `kfp_read`: the item says `local:1`
    size 4000, and the bytes are the first 4000 of `local:2`;
  - an edit between two `kfp_read` chunks: one read returned `aaaa…bbbb`,
    a mix of two generations;
  - a rebase between `item.get` and `content.ensure`: the item names the
    old Base, and the bytes are the new Base's.

  In all three, an `item.get` after the read sees a different version. A
  commit in between keeps both the version and the bytes (050), so it costs
  no retry: `TestFetchCommitBetweenItemGetAndReadKeepsVersionAndBytes`.
- The fix is in Swift (37c19a68). `Extension.fetchConsistently` runs
  item.get, then the read, then item.get again. If the content version,
  size or type moved, it drops the bytes and reads again. After 3 attempts
  it fails with `.serverUnreachable`. A failed read is retried if the item
  changed (a replaced delta file, or `content.ensure` refusing an item that
  just went dirty). The fetch returns the item from after the read. This
  costs one extra `item.get` per fetch. The runbook §2 entry documents the
  new log lines.
- Swift tests (c83fff64, red on that commit, green on 37c19a68):
  `testFetchContentsReturnsTheItemOfTheBytesWhenEditedMidFetch` and
  `testFetchPartialContentsReturnsTheItemOfTheBytesWhenEditedMidFetch`.
  `fetchHookBeforeRead` is a test-only hook. **VM run (2026-11-09):**
  - on c83fff64 plus the hook's compile fix (b82117dc; a9c55dc4 on the
    branch): 9 failures, all in the three new tests. They returned
    `local:1`/size 1000 with 5000 bytes of `local:2`, `{0,1000}` instead
    of `{0,4096}`, and lengths -3 and -7192 past EOF;
  - on a9c55dc4: ext 175 tests (1 skipped) with 0 failures, app 91 tests
    with 0 failures.

**F2. Does the package tree match `pkg:<gen>`? No, in two ways.**
- (a) **Confirmed and fixed (d4a9f93e):** `package.materialize` could run
  while a contents modify had cleared the children but not yet imported the
  bundle or bumped the generation. It returned an empty tree as `pkg:1`.
  `Session.muPackage` (an RWMutex) now orders `replacePackageContents`
  against `package.materialize`. The test is
  `TestPackageMaterializeDuringReplaceMatchesItsVersion`: red before the
  fix, green after. A design.md §5.2 line was added.
- (b) **Confirmed, not fixed (New bugs):** a rebase that changes a
  package's tree keeps `pkg:<gen>`.

**F3 and F4. Residual version churn after 050**
(`TestCommitResidualVersionChurn`, 7da91dad, real repository). Over one
commit:

| Item | Before | After |
|------|--------|-------|
| file | `local:1` | `local:1` |
| package | `pkg:1` | `pkg:1` |
| locally created dir | `local:0` | ObjectID |
| locally created symlink | `local:0` | ObjectID |

- Files keep their version as long as the Base ObjectID equals the
  committed one. kopia is content-addressed, so a metadata-only recommit,
  or another writer uploading identical bytes, also keeps it.
- A different ObjectID from another writer changes the version. That's
  correct: the bytes changed.
- Remaining churn:
  - symlinks: fileproviderd never fetches them, so this costs at most a
    placeholder rewrite;
  - directories: see the `dir-version` decision below;
  - not churn but cost: the skipped 050 step 2, a re-read from the repo
    after an eviction.
- Proposal: keep `local:<gen>` for symlinks across a commit, like files.
  Low priority.

**G1. Partial ranges: property tests in `make test`. Two bugs confirmed and
fixed.**
- **Wrong bytes on disk (35dd173b).**
  `prefetch.TestEnsurePropertyRegionsHoldRealBytes` found that a request
  reaching past both ends of a cached region was extended forward only, yet
  recorded as the whole new region. The shape is a partial fetch deep in a
  file (a seek), then `fetchContents` for the whole file. The clone handed
  to fileproviderd then held zeros in `[0, region start)`. Live this needs a
  file over ~32 MiB with a partial fetch past 32 MiB. `growthTarget` now
  extends one direction per step, and `grow` loops. The named regression
  test is `TestEnsureWholeFileAfterSeekReadsBothSides`.
- **Ranges past EOF and misaligned regions (8d443333).**
  `session.TestContentEnsurePartialRangeProperty` runs 400 requests over
  (size 0 to 10 windows, location in the file / at EOF / past EOF, length,
  alignment in {1, 512, 4096, 16384} mixed on the same files). Before the
  fix:
  - a raw request past EOF failed (`grown region unexpectedly does not
    cover request`);
  - a region cached under one alignment came back off another. The header
    says the alignment "should not be expected to be stable across
    reboots", and the regions persist in `prefetch.bbolt`.

  The fix: `content.ensure` takes `alignment`, rounds and clamps the
  request (`alignedRequest`), and trims the region to the alignment
  (`alignedRegion`, `session/partialrange.go`). Swift passes the raw range
  (37c19a68).
- **Swift's dirty path (37c19a68).** It used to report a negative length
  for a request past EOF. It now mirrors `alignedRequest`. The test is
  `testFetchPartialContentsPastEOFReturnsALegalRange` (Swift: red, then green in the VM).
- Live context: the host log has **no** `fetchPartialContents` calls in 14
  days and 9 `fetchContents` calls. G mostly matters for media previews
  that haven't happened here yet.

**Decision proposals (awaiting the user):**
- **F3, `.versionNoLongerAvailable` in `fetchContents`:** no. Its header
  never mentions it (`requestedVersion` is nullable). We hold only the
  current version. Return it with the matching item, which F1 now
  guarantees. The header for partial fetch says the system "will detect any
  mismatch and handle it as a remote update".
- **G2, `.strictVersioning`:** honour it.
  - Today it is ignored, so with the flag set we return another version,
    and the header says "the provider should fail with
    NSFileProviderErrorVersionNoLongerAvailable".
  - Proposal: in `fetchPartialContents`, when `options` contains
    `.strictVersioning` and the consistent item's version differs from
    `requestedVersion.contentVersion`, fail with
    `NSFileProviderError(.versionNoLongerAvailable)`.
  - Without the flag (the first materialization of a dataless file), keep
    returning the current version.
  - About 5 lines on top of `fetchConsistently`, plus a Swift test with the
    hook.

the implications are not clear to me. the versioning support is to support Apple's versionned file scheme?
Kopia repo is a natural fit for the versionned file scheme as we have... versions. pull this out into its own
issue.

→ filed as [[163-kopia-snapshots-as-file-versions]] (2026-11-10).

- **G3, `.knownSparseRanges`:** adopt. Set it when the reported range is
  `[0, size)`. The header says it marks the whole file materialized and is
  ignored otherwise. The region is generous (prompts/018), so it often
  covers the whole file. It's a one-liner but has low value: there were no
  partial fetches live in 14 days. Verify with `statsview fetches` in the
  VM when adopted.
- **`dir-version` (145):** not a contract problem for plain directories.
  The header defines `contentVersion` as "Version data for the content of
  the file". It triggers a redownload, and directories are enumerated,
  never fetched. Stale dir size and mtime in `FP_snapshot` only affect what
  Finder shows, and `baseVersion` (which we ignore). Keep it info-only.
  **Exception:** a package is a directory that *is* fetched, so fpstate
  should treat a package's version mismatch as a real mismatch (and see New
  bugs (b)).

### New bugs

- **(b) A rebase that changes a package's tree keeps `pkg:<gen>` (I4).**
  - Another client modifies a package and commits. This session rebases,
    the tree changes, and `item.get` still reports `pkg:1`.
  - fileproviderd sees no content change and keeps the old bundle, and one
    `pkg:1` stands for two trees.
  - Also, every package faulted in from a snapshot starts at `pkg:0`.
  - Test: `TestPackageRebaseChangesVersionWhenTreeChanges`
    (`session/package_fidelity_test.go`). It is `t.Skip`ped, and it fails
    when the skip is removed.
  - Fix sketch: in the rebase path, bump the package root's `Generation`
    when its Base ObjectID changes, or when a descendant changes (the feed
    already maps descendants to the root via `packageRootOf`).
  - It belongs with E (rebase/feed) or a package issue.
- **Note (not filed):** `prefetch.growTo` stops at a short repository read
  but still records the full region. That happens only if a DirEntry's
  FileSize exceeds its object's length (repository corruption). A
  candidate for an error instead of silent zeros.
