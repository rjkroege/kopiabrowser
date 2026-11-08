---
id: 135
title: "When a r/w domain opens read-only, fileproviderd keeps the items' r/w capabilities and retries writes forever"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-08
tags: [read-only, capabilities, fileproviderd, writer]
related: [124, 121, 129]
---

## Restart notes (2026-11-07)

- Branch `135-rw-capabilities-after-ro`, from `main` at `29741090`.
  Merged to main 2026-11-08.
- Done: implemented (`5688b217`), Swift tests and the VM acceptance pass.
  Results under "VM results".
- The user decision below is made: (a).
- Review fixes (2026-11-08): see "Review fixes". Reviewed and accepted
  by the user; folded into `135-rw-capabilities-after-ro` and merged to
  main.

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
   1000 per call (`Store.ItemIDsAfter`; since the review fixes, the
   observer's `suggestedBatchSize`), with `more: true` until done; Swift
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
  fixture; for a big subdomain it is many `item.get`-sized records, one
  `suggestedBatchSize` batch per feed call.
- One extra re-report per configured-r/o subdomain, once, when the 135
  build is first deployed: only for a domain that already exists, with
  its state dir. Its store has no `capsMode` meta, which reads as `rw`,
  so its first r/o open re-reports every item and records `ro`. It
  doesn't happen again on an app or Provider restart, and never for a
  domain added later: a fresh domain records its mode on hydrate. With no
  domains mounted at deploy time it never happens. (Go can't tell a
  configured r/o subdomain from a forced one, so it can't skip this.)

## User decision (decided)

A write that still reaches the Provider on a r/o mount (if capabilities
don't stop shell writes, or in the moment before the re-report lands):
- **(a) keep it, with an error**: the file stays in the mount with a sync
  error; it uploads when the writer is back.
- (b) undo it: answer `modifyItem` with the stored item (fileproviderd
  puts back the old name/content and drops the edit), and `createItem`
  with a deletion. Nothing local survives.
(a) never loses what the user typed. (b) keeps the mount exactly equal to
the repository.

**Decided by the user (2026-11-08): (a), keep the write with an error.**
That is what the code does.

## Review fixes (2026-11-08)

Review finding: a session's mode is decided once, at open. Before this
fix, `connectWriterIfNeeded` sent one hello with a 10 s timeout. No answer
(the writer merely slow to start, e.g. launchd launching it) opened a r/w
domain in-process r/o, and it stayed r/o for the whole session: no retry
ran while an in-process session was open. Each flip also cost a full
capability re-report, twice for the round trip. (A writer crash doesn't
cause this: `writerLost` drops the session, the transport stays, launchd
relaunches the writer.) The user's decisions: retry, then reopen; and
size the re-report batch by `suggestedBatchSize`.

1. **Retry before the fallback** (`WriterRetryPolicy`, WriterClient.swift).
   A session open for a domain configured r/w (not pinned) tries the
   writer for a 30 s window before opening r/o:
   - each try is one hello with a 10 s timeout (the 124 value);
   - a hello that times out has already waited, so the next follows at
     once; one that fails at once (the Mach service isn't registered, or
     launchd refused it) is followed by a pause of 2 s, doubling;
   - so: three 10 s hellos for a writer that never answers, or tries at
     0, 2, 6 and 14 s for one that isn't registered. About 30 s either
     way.
   Why 30 s: it covers a cold launchd start of a Go-runtime agent several
   times over (in the VM runs below, launchd's `KopiaWriter started` to
   the Provider's `writer: connected` takes 10–20 ms), and it matches the existing 30 s throttle, so a
   Provider that gave up doesn't try again on every request. Longer would
   hold the first request of a writer-off mount longer: that request
   waits for the whole window (only when the writer is really off, the
   user's choice). Configured-r/o and pinned domains keep the one 10 s
   hello: they are r/o either way.
   The mode, and so `capsMode` and any re-report, is only decided after
   the window: nothing is recorded as `ro` while the writer may still
   answer.
2. **Reopen through the writer when it answers** (Extension.swift).
   - Each `DomainSession` keeps the transport it was opened with
     (`DomainSession.transport`, `KopiaFFI.call(…, via:)`). Before, every
     call read the process-global `KopiaFFI.transport`, which is why
     `inProcessSessions` had to block any switch. Now a session never
     splits across processes, and the transport can change while
     in-process sessions are open.
   - While a *forced* r/o session is open (configured r/w, opened
     in-process r/o: `DomainSession.isForcedReadOnly`), a process-wide
     30 s timer sends one hello per tick. When any attempt succeeds
     (that timer, or a session open), `install` makes the writer the
     transport and, asynchronously, every Extension in the process runs
     `reopenThroughWriter`: under its `sessionLock` it closes its forced
     in-process session (so its store is closed before the writer opens
     it) and signals the working set. fileproviderd asks again; the
     session opens r/w via the writer, returns `capsResync`, and
     `noteModeChanged` re-reports r/w and calls
     `signalErrorResolved(.cannotSynchronize)`, so writes refused while
     r/o upload.
   - **Configured-r/o and pinned domains don't move.** They are r/o
     either way, so a switch would only cost a close and reopen. They
     keep their in-process session until it closes; their next session
     opens through the writer (124 B4: r/o domains go through the writer
     whenever it is up). Because each session keeps its own transport,
     mixed routing in one process is safe. They never re-report: their
     mode doesn't change.
   - `writerLost` now drops only sessions opened through the writer.
   - A call already in flight on the forced session when it closes fails
     once (unknown handle); fileproviderd retries it. Not observed;
     inferred from the code.
3. **Re-report batch size.** `workingset.changes` takes `batchSize`: the
   working-set change observer's `suggestedBatchSize`, resolved like
   `DirectoryEnumerator.resolvedSize` (absent or 0 → 2000, capped at
   19 999). Go bounds the re-report batch by it (`capsResyncNext`);
   `capsResyncBatch` (1000) is only the fallback for no or 0 batch size.
   The headers say the system enforces at most 100× the suggested size.
4. **App hook** `--writer-register`: registers the writer without
   reloading domains, then signals each r/w domain's working set
   (`WriterAgent.wakeReadWriteDomains`). A plain app launch still
   registers and reloads the r/w domains. Why the signal: found in the
   VM run (below). fileproviderd invalidates an idle Provider about 5 s
   after its last request, and the process exits soon after. That closes
   the forced session and takes the background retry with it. Then
   nothing calls the Provider until the user does something that needs
   it, and refused writes stay backed off until a signal. The signal
   starts the Provider; its session open finds the writer. The 30 s
   timer only matters while the Provider is kept busy.

   **Accepted (the user, 2026-11-08):** turning the writer back on in
   System Settings sends no signal, so a mount forced r/o stays r/o
   until something next calls its Provider; that open goes r/w.
5. Tests: Go `TestCapsResyncBatchSizeArg` (paging by `batchSize`, the
   fallback without it or with 0). Swift `WriterRetryPolicyTests` (fake
   clock: timeouts, fast failures, slow writer answering on try 2,
   clamping, `.single`), `DomainSessionTests.testSessionKeepsItsTransportAfterTransportChanges`,
   `testIsForcedReadOnly`, `testOpenedSessionInTestsIsNotForced`.

### Review fixes: VM results (2026-11-08, guest)

- **Go** (host): `go test ./session/... ./store/...` pass, including
  `TestCapsResyncBatchSizeArg`.
- **Swift** (`make vm-test-swift ARGS=--fixture`, build `cb4051c2`): ext
  170 (1 skipped), app 91, 0 failures. No decrypt-blob failures this time.
- Deployed `ca6a3b5b` for (i), then `2bc8744a` (the `--writer-register`
  signal) for (ii); `make vm-fixture` after the first deploy.
- `suggestedBatchSize` on this guest's working-set observer is **200**
  (`workingSet.changes: … batch 200`).
- **(i) slow writer at session open.** Domains reloaded, no Provider
  running, writer `SIGSTOP`ped. `echo > t1-slow.txt` at 04:22:49; writer
  `SIGCONT` 15 s later:
  - `createItem start name=t1-slow.txt` 04:22:50
  - `writer: not available (timeout)` 04:23:00
  - `writer: connected …` / `KopiaWriter answered on attempt 2` 04:23:04
  - `session opened, handle 2 via KopiaWriter`; `createItem done …
    elapsed_ms=14839`. No r/o fallback, no `capabilities changed`.
  - Committed (snapshot 04:23:10, files 64 → 65).
- **(ii) writer off past the window, then back without a reload.**
  `--writer-unregister --reload-domains` (04:30:01), then
  `echo > t3-ro.txt` and `echo >> README.txt`:
  - `KopiaWriter not available after 4 attempt(s)` (the fast-failure
    tries at 0, 2, 6, 14 s; the window had started at the working-set
    request `writerLost` signalled, so `createItem` waited 11.5 s), then
    `session opened, handle 1 via in-process (read-only); retrying the
    writer every 30 s`, `capabilities changed … now read-only`,
    `workingSet.changes: +10`.
  - `createItem failed … t3-ro.txt … read-only`, `modifyItem failed …
    README.txt … read-only`. Both shell writes succeeded locally (see
    below); `uchg` on README.txt afterwards.
  - Provider invalidated at 04:30:42 and exited (no Provider process at
    04:31:17).
  - `--writer-register` (04:31:17): `writer: notRegistered → enabled`,
    `writer: signalling the working set of KopiaTest`; the Provider
    started, `writer: connected`, `session opened … via KopiaWriter`,
    `capabilities changed … now read-write; re-reporting items`,
    `workingSet.changes: +10`, then `createItem done … t3-ro.txt` and
    `modifyItem done … README.txt` (04:31:17.52). Snapshot 04:31:22 has
    t3-ro.txt (17 B) and README.txt (72 B). A new write after
    (`after-t3-ro.txt`) committed at 04:32:31. `uchg` gone.
  - Before the signal existed (build `ca6a3b5b`, 04:25:40): register
    without reload, then 78 s of nothing. No Provider ran, nothing moved.
    That is how the idle-exit finding was made.
- **(ii) with the Provider kept busy** (a reader `cat`ting fixture files
  every 2 s), the timer path: `t4-ro.txt` and an append refused r/o
  (04:37:02); the signal at 04:37:15 was answered by the cached r/o
  session; the 30 s tick at 04:37:41: `KopiaWriter answered: moving 1
  read-only in-process session(s) to it`, `KopiaWriter is back: closed
  the read-only session …; reopening through the writer`, `session
  opened … via KopiaWriter`, `capabilities changed … now read-write`,
  `createItem done … t4-ro.txt`, `modifyItem done … README.txt`. Snapshot
  04:38:29 has both, plus `after-t4-ro.txt`.
- **New cost, seen in (ii):** during the retry window nothing is
  re-reported, so the items keep their r/w capabilities that much longer
  (up to ~30 s instead of ~0). A shell append to `README.txt` in that time
  succeeded locally. As decided in (a), it was refused with an error and
  uploaded once the writer was back.
- Not exercised live: two domains in one Provider process (the guest has
  one domain); a call in flight on a forced session while it is closed.
- Guest left with the writer registered and running, KopiaTest mounted
  r/w, `make vm-health` healthy afterwards.

## VM plan

In order (see 124 "Writer off" for the earlier run):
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

## VM results (2026-11-07, guest, build `5688b217cf2c`)

- **Swift tests:** ext 161 (1 skipped), app 91, 0 failures, including the
  new `testCapsResyncAfterModeChange` and the read-only mapping tests.
  - The first two runs failed 44 ext tests with `decrypt blob … cipher:
    message authentication failed`. Cause: the tests' scratch container
    (`$TMPDIR/kopiabrowser-test-container/kopia/cache`) kept the previous
    fixture repo's cached `kopia.repository`. `--fixture` makes a new repo
    but doesn't clear that cache. Deleting it fixed the run. Not 135; worth
    a fix in `tools/vm/test-swift.sh --fixture`.
- **Deploy:** `make vm-deploy`, then `pkill -TERM -x KopiaWriter`. The
  writer used afterwards logged `KopiaWriter started pid 37737 rev
  5688b217cf2c` at 04:51:17 (after the rsync).
- **Baseline r/w:** `echo > base135.txt` committed through the writer
  (snapshot 04:51:59).
- **Writer off** (`--writer-unregister --reload-domains`, 04:52:28):
  - `session opened, handle 1 via in-process (read-only)`, then
    `capabilities changed … now read-only`, then `workingSet.changes: +9`
    (every registered item).
  - Every re-reported item got the `uchg` flag on disk (`ls -lO`).
  - Shell, in the mount root:
    - `echo more >> README.txt`: `Operation not permitted`.
    - `rm empty.txt`: `Operation not permitted`.
    - `mv base135.txt …`: `Operation not permitted`.
    - `echo x > docs/t135-sub`: `Operation not permitted`.
    - `echo x > t135` and `mkdir d135`: succeed locally. The mount root
      itself carries no `uchg`, so new top-level entries can still be made.
  - Those two reached the Provider once each (04:53:13,
    `createItem failed … read-only`). `fileproviderctl dump`:
    `create-item: 🛑 … next:'never' count:1 error:'NSError: FP -2005 "This
    KopiaBrowser mount is read-only. …"' domain:cannotSynchronize`.
  - 5 min 39 s later: still `count:1`, `next:'never'`, no more
    `createItem` calls, `stream reset: no`. **Acceptance met.**
- **Writer back** (plain app launch, 04:59): `writer: notRegistered →
  enabled`; the app's reload reconnected the domain. The next read
  started the writer (`pid 38044 rev 5688b217cf2c`):
  - `session opened … via KopiaWriter`, `capabilities changed … now
    read-write`, `workingSet.changes: +12`.
  - `t135` and `d135` were retried at once (`createItem done`, 05:02:39)
    and committed (snapshot 05:02:44, files 65 → 66, dirs 12 → 13).
  - `uchg` gone from `README.txt` and `docs`.
- Not tested: `deleteItem` → `.deletionRejected`. On this mount no delete
  reaches the Provider (the system refuses it first). Only the unit test
  covers it.
- Side note: after the reload, the app logs `reloadExtension: disconnecting`
  but nothing on success; fileproviderd's `is being re-connected` line is
  the confirmation. The Provider only starts on the next request, so an
  `ls` alone may not show a new session.
