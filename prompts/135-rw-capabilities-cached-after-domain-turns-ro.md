---
id: 135
title: "When a r/w domain opens read-only, fileproviderd keeps the items' r/w capabilities and retries writes forever"
status: in-progress
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
tags: [read-only, capabilities, fileproviderd, writer]
related: [124, 121, 129]
---

## Restart notes (2026-11-07)

- Branch `135-rw-capabilities-after-ro`, from `main` at `29741090`.
- Phase 1 is done: both fixes are implemented, Go tests pass
  (`go test -race ./...`), the extension sources typecheck. Nothing is
  built, deployed or tested on the VM yet.
- Next: the VM plan under "Left to verify". Swift tests first.
- One user decision is open (below). The code takes the default.

## Problem

124 (VM, 2026-11-06), with the writer turned off
(`--writer-unregister --reload-domains`): the Provider opened the r/w
domain read-only and Go refused `createItem` (`read-only: domain is
read-only`), so nothing reached the repo. But `echo > file` in the shell
still succeeded locally. The file stays in the mount and fileproviderd
retries it, because it still has the items' old r/w capabilities cached,
and the error maps to `.noSuchItem`.

The same happens for any domain that turns r/o while mounted, not only
when the writer is off.

## Task

Either:
- make fileproviderd re-fetch capabilities when a session opens r/o for a
  domain configured r/w (signal the enumerators / working set so items
  are re-reported with r/o capabilities), or
- map the read-only refusal to an error fileproviderd treats as final, so
  it stops retrying and the user sees it.

Probably both. See 121 for the related contract issues. 129 may remove
the main way into this state (no silent r/o fallback), but a domain can
still be switched to r/o by the user.

## Acceptance

VM: turn the writer off on a mounted r/w domain; a shell write fails (or
the item shows an error) instead of sitting locally with endless retries.

## Analysis (2026-11-07)

From the macOS 27.2 SDK headers, not memory:

- `NSFileProviderReplicatedExtension.h`, `modifyItem` errors:
  `.noSuchItem` means the item is gone, and "the system will attempt to
  delete the item on disk. If the item on disk actually has changes …, it
  will be re-created by a call to createItemBasedOnTemplate." `createItem`
  with `.noSuchItem` means the parent is missing, and "the system will
  attempt to re-create the parent directory." So `.noSuchItem` for a r/o
  refusal sends fileproviderd round and round. That is the endless retry
  in 124. (Same finding as 121 item 9.)
- `createItem` / `modifyItem`: `.cannotSynchronize` (also
  `.notAuthenticated`, `.excludedFromSync`) means "the modification cannot
  be applied because of the current state of the system / domain. … the
  system will present an appropriate error message and back off until the
  next time it is signalled", by `signalErrorResolved:`.
  `NSFileProviderError.h` adds: the system won't retry "until … the item
  is modified on disk", or an OS or extension update.
- `.excludedFromSync` is wrong here: the system downloads the item and then
  calls `deleteItem` on it.
- `deleteItem`: "the user does not have permissions to delete the item …
  fail the call with `.deletionRejected` … the system [will] re-create the
  deleted item on disk based on the latest metadata."
- Capabilities: "Modifications are gated by the corresponding capabilities
  of the item on a UI level, but direct file system changes (e.g. from
  Terminal) can still result in changes that must be handled." So the
  headers don't promise that r/o capabilities make a shell write fail. They
  do stop Finder. Both fixes are needed.
- `reimportItems(below:)` is not a way to refresh capabilities: it is for
  lost item identities, and on the root it rebuilds fileproviderd's store
  and may stop the extension. `.syncAnchorExpired` on the working set drops
  all cached data. Too heavy, so the re-report goes through the working-set
  change feed, which fileproviderd already reads for upload-state updates.

## Change (2026-11-07)

1. **Error mapping** (`Extension.mapError`, `mapDeleteError`). A `read-only`
   refusal is:
   - `createItem` / `modifyItem`: `.cannotSynchronize`, with the message
     "This KopiaBrowser mount is read-only. …". The local change stays,
     the item shows an error, and fileproviderd stops retrying.
   - `deleteItem`: `.deletionRejected`, built with
     `fileProviderErrorForRejectedDeletion(of:)` from the stored item when
     it can be read. The item comes back on disk.
2. **Capability re-report** (Go `session/capsresync.go`). The store records
   the mode its items were last reported in (meta `capsMode`, `ro`/`rw`;
   missing counts as `rw`; a fresh hydrate records the open's mode).
   `repo.open` returns `capsResync: true` when the session's mode differs.
   The Provider then signals the working set (`Extension.noteModeChanged`).
   `workingset.changes` re-reports every registered item,
   1000 per call (`Store.ItemIDsAfter`), with `more: true` until done; Swift
   passes it as `moreComing`. Then the new mode is recorded. The cursor is
   persisted, so a Provider recycle resumes the walk. A walk cut short by
   another mode change starts over. Package descendants are skipped, as
   elsewhere in the feed.
3. **Back to r/w**: on a `capsResync` r/w open the Provider also calls
   `signalErrorResolved(.cannotSynchronize)`. Writes refused while r/o
   are retried and upload. (Items refused for `backing-gone`, also
   `.cannotSynchronize`, get one more try each; harmless.)
4. Tests: Go `store/itemids_test.go`, `session/capsresync_test.go` (mode
   change both ways, paging, interrupted walk, pre-135 store). Swift
   `ExtensionErrorMappingTests` (r/o → `.cannotSynchronize`,
   `.deletionRejected`) and `DomainSessionTests.testCapsResyncAfterModeChange`.
5. Docs: design.md P7 "Read-only mode" and "Mode changes"; runbook §0.1.

Costs:
- One re-report of every registered item per mode change. Fine for the
  fixture; for a big subdomain it is many `item.get`-sized records in
  1000-item batches.
- A r/o subdomain whose store predates 135 re-reports once on its next
  open (missing meta counts as `rw`). Go can't tell a configured r/o
  subdomain from a forced one.

## User decision (open)

A write that still reaches the Provider on a r/o mount (if capabilities
don't stop shell writes, or in the moment before the re-report lands):
- **(a) keep it, with an error (implemented)**: the file stays in the
  mount with a sync error; it uploads when the writer is back.
- **(b) undo it**: answer `modifyItem` with the stored item (fileproviderd
  puts back the old name/content and drops the edit), and `createItem`
  with a deletion. Nothing local survives.
(a) never loses what the user typed. (b) keeps the mount exactly equal to
the repository.

## Left to verify (VM)

Plan, in order (see 124 "Writer off" for the earlier run):
1. `make vm-test-swift` (`ARGS=--fixture` if fixture-count tests fail).
2. `make vm-deploy`; on the guest `pkill -TERM -x KopiaWriter` (130);
   `make vm-fixture`.
3. Baseline: r/w KopiaTest mounted via the writer. Write a file, see it
   commit.
4. Writer off: guest quits the app, then
   `open -n ~/Deploy/KopiaBrowser.app --args --writer-unregister --reload-domains`.
   Expect `session opened … in-process (read-only)`, then
   `capabilities changed … now read-only`, then `workingSet.changes` with
   every item.
5. `fileproviderctl dump` (or `ls -lO`) on a known item: capabilities r/o.
6. Shell: `echo x > ~/Library/CloudStorage/KopiaBrowser-KopiaTest/t135`,
   append to `README.txt`, `rm` a file, `mv` a file. Record each result.
7. Watch `/usr/bin/log` (subsystem `org.liqui.kopiabrowser`) for 5 minutes:
   at most one `createItem failed … read-only` per item, no repeats.
8. Writer back: launch the app plainly (`WriterAgent.ensureRegistered`
   reloads the r/w domains). Expect `capabilities changed … now
   read-write`, and any file kept in step 6 to upload (snapshot list).
