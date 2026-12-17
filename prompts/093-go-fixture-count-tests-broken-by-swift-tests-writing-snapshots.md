---
id: 093
title: "Go tests that assume exactly 3 fixture manifests fail after Swift extension tests commit snapshots into the shared /tmp test repo"
status: done
priority: medium
type: bug
created: 2026-09-19
updated: 2026-11-03
tags: [tests, fixture, go, swift, test-isolation]
---

## Goal

`go test ./...` passes on a machine that has also run the Swift extension
tests, without anyone having to remember to rebuild the shared fixture repo
first. The two suites must stop interfering through `/tmp/kopiabrowser-testrepo`.

## Context

Found 2026-09-18 while measuring coverage (see [[092-improve-subpath-mounting-ui]]
session). Three Go tests fail on this machine, all with the same symptom —
they expect the fixture source to have exactly the 3 documented manifests
and see 5:

- `gokopiafp` `TestListSnapshotManifests` — `kopiafp_test.go:111: manifest count = 5, want 3`
- `gokopiafp` `TestSnapshotHistoryReflectsEdits` — `kopiafp_test.go:191: ListSnapshotManifests: <nil> (n=5)`
- `gokopiafp/session` `TestPollDetectsManifestChanges` — `snapshots_test.go:108: first poll count = 5, want 3`

Verified cause, not a guess: `kopia snapshot list` against the fixture repo
(`KOPIA_PASSWORD=test-password kopia snapshot list --config-file
/tmp/kopiabrowser-testrepo/config test@kopiabrowser:/tmp/kopiabrowser-testrepo/source`)
shows the 3 original manifests from 2026-09-14 19:05 plus **two more, dated
2026-09-15 15:25** — the time of an earlier Swift test run. The fixture's
source tree also gained `swifttest-ext-snapshot-<UUID>.txt` and
`swifttest-writepath-<UUID>.txt` at its root. Those names come from
`app/KopiaExtensionTests/ExtensionTests.swift:561` and
`DomainSessionTests.swift:297-306`, which create real items through a live
session and call `snapshotNow()`, committing a real snapshot into the same
source (`testSource`) the Go tests read.

`tools/mkrepo.sh` is idempotent — with `.complete` present it exits 0
without touching the repo — so simply re-running it does not repair this;
`tools/rmrepo.sh` first is required (both scripts are documented in the
mkrepo.sh header; **read a script's usage before running it bare**, per the
project's own history).

The failures were present before, and are unrelated to, the 091/092 subpath
work: the new subpath tests seed their own unique sources and never write to
`testSource`.

## Task

1. Pick an isolation strategy (a decision, not implemented here):
   - **(a)** Swift tests that snapshot should point at a throwaway source
     (unique `user@host:/path` per test) instead of `testSource`, or
   - **(b)** Go tests should assert relative to the seeded manifests
     (e.g. filter manifests by the `snapshots.json` IDs) instead of an
     absolute count of 3, or
   - **(c)** both — (a) fixes the pollution, (b) makes the Go side robust
     to any leftover state.
2. Implement it; add a short note to `tools/README.md` explaining that the
   fixture repo is shared between the Go and Swift suites and what each may
   write.
3. Regenerate the current polluted fixture once (`rmrepo.sh` then
   `mkrepo.sh`) after reading their usage.

## Acceptance criteria

- On a clean checkout: `make test` (Go) passes, then the Swift extension
  tests run, then `make test` passes again — with no fixture rebuild in
  between.
- The three tests above pass in that sequence.

## Notes

- `make test-cover` depends on `tools/mkrepo.sh` and so masks this on the
  first run after a fresh fixture, which is why it can go unnoticed.
- Related: `TestDomainHarness.swift:105` already comments on the
  snapshotNow tests creating new items in the shared repo.
- **Appears complete, 2026-11-03**: fixed by 037c9ed9 ("fix(114): Swift
  tests commit to private sources; fix the batch-size test"), done under
  [[114-working-set-batch-size-test-fails]]. It took strategy **(a)** only.
  Evidence (read from code and the fixture repo; no tests or builds run):
  - Mechanism: new `TestDomainHarness.makePrivateSourceDomain()` snapshots a
    one-file temp tree into the fixture repo as a fresh
    `test@kopiabrowser:/swifttest/<uuid>` source and mounts that.
    `teardown(_:)` runs `kopia snapshot delete --all-snapshots-for-source
    --delete` on any `/swifttest/` source (and fails the test if that fails).
  - The two tests named above as polluters, plus the 114 test, now use it:
    `DomainSessionTests.testWritePathFullRoundTripCreatesRealSnapshot`,
    `ExtensionTests.testSnapshotNowFullRoundTripViaPerformAction`, and
    `EnumeratorTests.testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`.
    They are the only `snapshotNow()`/SnapshotNow-action callers in
    `app/KopiaExtensionTests`; every other test still uses `makeDomain()` on
    the fixture source but does not commit.
  - Fixture state 2026-11-03 (read-only `kopia snapshot list` with the
    fixture's own binary/config): `test@kopiabrowser:/tmp/kopiabrowser-testrepo/source`
    has exactly 3 manifests (all 2026-11-02 00:22 EST, i.e. the fixture was
    regenerated then, before 037c9ed9 at 03:03 EST), `source/` has no
    `swifttest-*` files, and no `/swifttest/` sources are left over. So the
    previously polluted fixture was cleaned (task step 3), and the Swift runs
    used to verify 114 left no trace there.
  - Go side unchanged (strategy (b) not done): `TestListSnapshotManifests`,
    `TestSnapshotHistoryReflectsEdits` and `TestPollDetectsManifestChanges`
    still assert an absolute count of 3. 037c9ed9 also names
    `TestSnapshotsChangesCarriesTouchedContainersEndToEnd` as a victim once
    retention dropped the originals.

  Not verified / left over:
  - The acceptance sequence (Go `make test`, then Swift tests, then Go again
    with no rebuild) was not run as one recorded sequence; the "no trace"
    above is consistent with it but doesn't prove a Swift run happened after
    the 00:22 rebuild.
  - Task step 2's `tools/README.md` note was not added; 037c9ed9 put the
    equivalent note in `runbook.md` (testsnap.sh section) instead.
  - Remaining fixture writers: `tools/testsnap.sh` accept/write-accept still
    commit to the fixture source (documented). The Swift Put Back tests on
    `makeDomain()` graft unchanged files and were not checked for a commit
    on session close.
  - Stale comment: `TestDomainHarness.swift` ~line 148
    (`makePinnedDomainAtNewestManifest`) still says the snapshotNow tests
    create new manifests in the fixture source.
  - Separate (not this issue): Go tests leave a new `/p2/`, `/p3/`, `/p7/`,
    `/subpath/` source per test per run in the fixture repo (about 3 runs'
    worth there now). Harmless to the count tests, but it grows until
    `rmrepo.sh`.

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
