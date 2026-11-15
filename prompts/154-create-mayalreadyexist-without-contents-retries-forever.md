---
id: 154
title: "createItem with .mayAlreadyExist and no contents for a file opens \"\", answers op-failed and is retried forever"
status: done
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-15
tags: [fileprovider, createItem, mayAlreadyExist, error-mapping, 120]
---

## Goal

A reimport (`.mayAlreadyExist`) of a file with no contents must get a
header-conformant answer, never a retry-forever `.serverUnreachable`.

## Context

- Found by [[148-fp120-mutation-answers-create-modify-delete]] (120
  sub-prompt H). Reachable only on a reimport.
- `NSFileProviderReplicatedExtension.h`, `createItemBasedOnTemplate`, the
  `.mayAlreadyExist` paragraph. When there is no match and no contents, the
  header asks for a nil item.
- 148's decision proposal 2 (`.mayAlreadyExist` matching: same parent,
  name and type, then size and mtime against a clean record) is still
  waiting on the user. This bug is the narrow fix that doesn't depend on
  that decision.
- Code: `app/KopiaExtension/Extension.swift` `createItem`, the Go create
  path (`os.Open("")`).

- **User decision (2026-11-10, [[164-fp120-decisions-and-followup-fixes]] #6):** yes to .mayAlreadyExist matching, cheapest first: same parent, name and type; for a file, also size and mtime (to the second) against a clean record; a directory by name and type. No match and no contents: return a nil item. No content hashing.

## Task

1. Write a failing test: a file template with `.mayAlreadyExist` and a nil
   contents URL.
2. Answer per the header: a nil item with no error when there is no match.
   Don't open an empty path.

## Acceptance criteria

- The test fails before the fix and passes after (Swift, via
  `make vm-test-swift ARGS=--fixture`).

## Notes

- Design the full matching under 148's proposal 2 once the user decides.

## Findings

Group F of [[164-fp120-decisions-and-followup-fixes]] (decisions 6, 7, 8
with this bug; decision 5 is in [[143-touch-t-mtime-reverted-on-mount]]).
Branch `worktree-agent-a2cdc488706c6015b`, base main 47db0afc: 98589295
(tests first), ccd8014e (fix, design.md §5.2, runbook.md §2).

- **154: fixed.** `item.create` takes `mayAlreadyExist` (Swift:
  `options.contains(.mayAlreadyExist)`) and `size` (the template's
  `documentSize`). An unmatched reimport of a file without contents
  answers `{"item": null}`; Swift calls the completion with
  `(nil, [], false, nil)` (`DomainSession.createOrMatchItem`). Nothing is
  opened or stored. An unknown parent also answers no item there.
- **Decision 6: implemented** (`Session.reimportMatch`, ops.go), cheapest
  first: `ChildID(parent, name)`, then same type; a file also needs the
  same size (the content file's, or `size` when dataless) and mtime to the
  second against a **Clean** record (`!Record.Modified()`); a directory
  matches on name and type. A match answers that record (ID and version)
  and stores nothing (stats outcome `duplicate`). No match with contents
  is an ordinary create (a held name still answers `already-exists`).
  Interpretations, accepted by the coordinator pending merge review:
  Clean means §5.2 Clean, so a moved or chmod'd record doesn't match;
  symlinks and packages never match (a dataless package arrives typed
  `f`, so it gets a nil item); a record its parent's listing never
  registered isn't found (no repository ReadDir on this path).
- **Decision 7: no change needed, pinned.** A `.deletionConflicted`
  re-create already gets a fresh ID; now logged
  (`deletionConflicted=`, `templateID=`) and pinned by
  `testDeletionConflictedCreateGetsANewID`.
- **Decision 8: implemented.** `item.delete` takes `baseVersion` (Swift:
  `version.contentVersion`, except the Debug fault value `fault-stale`).
  `staleDeleteBase`: a plain file, clean (not dirty, has a Base), whose
  `itemFromRecord(rec).Version` isn't the deleted version → `refused` →
  `.deletionRejected` carrying the current item (existing
  `mapDeleteError`). Empty baseVersion, dirty files, directories and
  packages aren't checked.

Tests (red at 98589295, green at ccd8014e):
- Go `session/mutation_decisions_test.go`: before the fix, the reimport
  tests failed with `op-failed: creating item: opening content "": open :
  no such file or directory` (directory case: `already-exists`), and the
  stale delete with `op item.delete succeeded, want error refused`. All
  pass after. `make test`: every package green; the session package timed
  out at 10 m once while three other agents ran `go test ./...`, and
  passed alone (`ok ... session 384.624s`).
- Swift on the guest, `make vm-test-swift ARGS="--fixture ext"` at
  98589295: `Executed 204 tests, with 1 test skipped and 9 failures`, all
  in the new tests, e.g. `testReimportDatalessFileWithNoMatchAnswersNilItem154:
  XCTAssertNil failed: "Error Domain=NSFileProviderErrorDomain Code=-1004
  "op-failed: creating item: opening content "" ..."`,
  `testDeleteWithOutOfDateBaseVersionIsRejected: ("nil") is not equal to
  ("Optional(-1006)")`. At ccd8014e (`ARGS=--fixture`): ext 204, 1
  skipped, 0 failures; app 91, 0 failures.
- `make vm-e2e`: PASS (accept, write-accept).
- actionaudit over a guest window I made (mkdir, create, append, two
  `touch -t`, delete; one debounce upload a8ee2817): 0 unexplained, 0
  mismatch, 2 MISSING: `f143dir/new.txt` (descendant of a new directory,
  known) and `README.txt` (an mtime-only change, see 143: `SnapshotDiff`
  compares ObjectIDs only, and the snapshot does carry the new date).
- Not checked live: an actual reimport (needs fileproviderd to lose its
  state, e.g. a stream reset). The guest window had only
  `mayAlreadyExist=false` creates.

### New bugs

- None found. (actionaudit can't see metadata-only changes, noted in 143;
  group B saw the same for rebases.)

## Update 2026-11-12

- After these Findings, 24322756 (2026-11-11) changed `reimportMatch`'s mtime test (ops.go) to "less than 1 s apart" instead of "same truncated second", after a flaky guest test; the 164 final gate passed with it. In host Release c28b6ef0 (dd4e66ec).
- Live check left (user): only a real reimport (after a stream reset or a domain re-add over existing state) tests this. Check the log for a `createItem start ... mayAlreadyExist=true` line (logged at .info) with no endless retry, then mark it done.

## Live check 2026-11-15 (guest): done, with one fix

The user chose to trigger a reimport on the guest instead of waiting for one on the host. Branch `fix-154`:

- **8c87f979: making it visible and triggering it.**
  - item.create's answer carries `reimport` (`matched` / `none` / `created`), because a Release build discards Go's log. Go test `TestReimportAnswerSaysHowItWasHandled`: it failed first and passes now.
  - Swift logs `.mayAlreadyExist` creates (start and done) at `.error`, so a natural reimport on the host is kept in the persisted log.
  - Debug-only app flag `--reimport-domain <id|name>`, which calls `reimportItems(below: .rootContainer)` (runbook §2, 2026-11-15).
- **First guest reimport (8c87f979) found a bug.** `link-to-readme` (a symlink) was answered `already-exists` on every retry (0, 5, 11, 18 s, …), because symlinks never matched. That is the retry-forever shape this issue forbids.
- **cd0257ad: the fix.** A symlink now matches a Clean record with the same target. This is the analogue of decision 6 for symlinks, which the decision didn't cover. Tests: Go `TestReimportMatchesCleanSymlinkByTarget`, which failed first with the same already-exists; Swift `testReimportMatchesTheExistingSymlink154`.
- **Guest reimports on cd0257ad.** Every root item matched (`reimport=matched`), including `link-to-readme` on the first try. A leftover dataless test file answered `reimport=none` (the nil-item path, seen live). Locally created or edited files that were not yet uploaded (`new154.txt`, `aud154.txt`, `empty.txt` after an append) collided with `already-exists` on fileproviderd's backoff, then matched once their debounce upload made them Clean (about 35–40 s). Nothing retried forever.
- **Gate on cd0257ad:**
  - `make test` PASS;
  - `vm-test-swift ARGS=--fixture`: ext 222 tests, 1 skipped, 0 failures; app 94, 0 failures;
  - `vm-ui-smoke` PASS; `vm-package-roundtrip` PASS; `vm-e2e` PASS (accept, write-accept); `vm-fixture` restored.
- **actionaudit** over the write+reimport window (guest 04:14:40–04:15:31 PST, upload `05a1474e`): 0 missing, 0 unexplained, 0 mismatch.
- Not seen yet: a natural reimport on the host. If one shows up, grep the persisted log for `mayAlreadyExist=true`.

