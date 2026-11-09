---
id: 137
title: "test-swift.sh --fixture rebuilds the test repo but keeps the guest's old test kopia cache: decrypt-blob failures"
status: done
priority: low
type: bug
created: 2026-11-08
updated: 2026-11-09
tags: [vm, tooling, tests, cache]
related: [123, 135]
---

## Implemented (2026-11-09): option 2, per-repository cache folders

Branch `137-per-repo-kopia-cache`, merged to main. The user chose the
sturdier fix. **Closed 2026-11-09**: acceptance passed (`make vm-fixture`
twice, then `make vm-test-swift ARGS=--fixture`: ext 172 tests / app 91
tests, 0 failures, no decrypt errors, no manual cleanup), plus the full gate
(`make test`, `vm-ui-smoke`, `vm-package-roundtrip`, `vm-fixture`; e2e live
phases not run, no guest wrapper yet, prompts/141). The workaround below is
obsolete: the gate has no manual step any more.

- `gokopiafp/repocache.go`, called from `OpenRepositoryFromConfig` (every
  in-memory open: app, Provider, KopiaWriter, xctest): reads the format
  blob `kopia.repository` fresh from storage (the unique ID is stored in
  the clear, no password needed), and opens kopia on
  `<cacheDirectory>/<hex uniqueID>`. Sibling folders shaped like another
  repository's ID (64 hex chars) are removed; nothing else in the base is
  touched by Go. Missing format blob → `repo.ErrRepositoryNotInitialized`
  (same `repo-not-found` code as before).
- Cost: one extra small GET of `kopia.repository` per open.
- `RepositoryStore.openSpec` removes everything in
  `Shared.kopiaCacheDirectory` that isn't a per-repository folder: the
  flat layout earlier builds wrote (a one-time migration; the directory
  is ours alone).
- Root cause, confirmed by test: kopia trusts a cached `kopia.repository`
  for 15 minutes (`FormatBlobCacheDuration`), so a recreated repo at the
  same path was opened with the old repo's keys.
  `TestOpenRepositoryFromConfigUsesPerRepositoryCache` plants a bogus
  cached format blob in the flat layout; without the fix the open fails.
- The app-side question (connect to a recreated/different repository
  without `--reset-repository`) is covered by the same change: the new
  repository gets its own folder.
- Config-file opens (`OpenRepository`, CLI tools, legacy `repo.Connect`)
  are unchanged: kopia's own Connect already picks a per-config cache.

## Restart notes (2026-11-09, before implementation; historical)

**State:** not started. It is now the one manual step in the merge gate
(runbook §10): every `make vm-test-swift` after a fixture rebuild needs the
workaround below, or about 47 ext tests fail with `cipher: message
authentication failed` / `decrypt blob`. Seen again 2026-11-08 on 139's
gate.

**Workaround (until fixed):**

```sh
make vm-fixture
tools/vm/vm.sh run 'rm -rf "$(getconf DARWIN_USER_TEMP_DIR)kopiabrowser-test-container/kopia/cache"'
make vm-test-swift ARGS=--no-build   # not --fixture: that rebuilds the repo again
```

(Not `make vm-run CMD=…`: make expands `$(getconf …)` itself, to nothing,
and the `rm` gets a relative path. Checked 2026-11-09.)

**Read first:** `app/Shared/SharedConstants.swift` (`isRunningTests`,
`testContainerRoot`, `containerRoot`, `kopiaCacheDirectory`);
`app/KopiaExtension/RepositoryStore.swift` (`openSpec`, `wipeAll`);
`app/KopiaExtensionTests/TestDomainHarness.swift` (`makeDomain`);
`tools/vm/test-swift.sh` (the `--fixture` block, ~line 97) and
`tools/vm/vm.sh` (`fixture()`); runbook §10.

**What's known (checked in the code 2026-11-09):**
- There are two containers. The app, Provider and KopiaWriter use the
  App Group. The xctest process (`Shared.isRunningTests`) uses
  `$TMPDIR/kopiabrowser-test-container` instead, with kopia's cache at
  `…/kopia/cache` (`Shared.kopiaCacheDirectory`, one per container, shared
  by every domain).
- `make vm-fixture` = `make-repo.sh --fresh` (new repo, new keys, same
  path) + `attach.sh --reset`. The reset runs `--reset-repository` →
  `RepositoryStore.wipeAll`, which deletes the App Group's kopia cache. So
  the app side starts clean; nothing touches the test container.
- 132's `--reset-domains` cleanup deletes `domains/<id>/` (our
  `store.bbolt` and prefetch cache), not kopia's cache. Not involved.
- The test harness never goes through connect or reset: each test puts the
  connection in an in-memory Keychain stand-in and `openSpec` hands kopia
  the fixed test cache path. kopia isn't told the repo was recreated, reads
  the old repo's cached index blobs, and can't decrypt them.
- The app has the same shape: `DomainModel.attachRepository` (every
  connect/import) saves the new record but does **not** clear
  `kopia/cache`; only `--reset-repository` does. Not checked: whether
  connecting the app to a recreated (or different) repository without a
  reset fails the same way. If it does, that's a user-facing bug, not just
  tooling.
- Not checked: which container the app-hosted KopiaBrowserTests use (the
  app's own `$TMPDIR` may be its sandbox container); they didn't fail on
  2026-11-08, but they may not open the repo.

**Decide with the user before coding:**
1. Narrow fix (this issue's "Fix"): `test-swift.sh --fixture` and
   `vm.sh fixture` delete the guest's test cache. Tooling only.
2. Sturdier fix: name the cache folder after the repository's unique ID
   (kopia's repo `uniqueID` from the format blob), e.g.
   `kopia/cache/<uniqueID>`, so kopia can never read another repo's
   cache, in tests or in the app. Needs the ID before open (a cheap read of
   the format blob, or cache per storage config hash and verify), plus
   cleanup of stale per-repo folders.
   Recommendation: (1) now, so the gate has no manual step; check the
   app-side question above; do (2) only if the app reproduces it.

**First steps (option 1):**
1. Branch `137-fixture-clears-test-cache` from main.
2. In `tools/vm/vm.sh fixture()` (which `test-swift.sh --fixture` also
   calls), after `attach.sh --reset`: remove
   `$(getconf DARWIN_USER_TEMP_DIR)kopiabrowser-test-container/kopia/cache`
   on the guest via `guest`, and echo the path removed.
3. Same for the host's `tools/mkrepo.sh`/`rmrepo.sh` path if host-side
   `make test-swift` is still used (runbook says tests run on the guest).
4. App-side check: on the guest, `make vm-make-repo --fresh` then
   `make vm-attach` **without** `--reset` (so the app's cache survives),
   then read a file in KopiaTest. Record whether it fails with decrypt
   errors.

**Acceptance:** as below, plus the full merge gate (runbook §10) on the
branch's build. Remove the workaround line from the gate notes when done.

## Problem

`tools/vm/test-swift.sh --fixture` (`make vm-test-swift ARGS=--fixture`)
rebuilds the guest's throwaway repository (`/tmp/kopiabrowser-testrepo`,
new keys) but leaves the Swift tests' kopia cache at
`$TMPDIR/kopiabrowser-test-container/kopia/cache` (guest
`getconf DARWIN_USER_TEMP_DIR`). Tests then read blobs cached from the
old repository and fail with "decrypt blob" errors. 135's first VM run
(2026-11-07) had 44 such failures, all gone after deleting the cache by
hand.

## Fix

In `test-swift.sh`, when `--fixture` is given, delete that cache dir on
the guest before running the tests (and say so in the output). Consider
doing the same in `make vm-fixture`, since any rebuilt repo invalidates
it.

## Acceptance

`make vm-fixture` twice, then `make vm-test-swift ARGS=--fixture`: 0
decrypt failures without manual cleanup.
