---
id: 190
title: "The writer's staging sweep deletes a package download that is still running, and the download can't be cancelled: hours of wasted transfer into an unlinked file"
status: done
priority: high
type: bug
created: 2026-11-29
updated: 2026-12-10
tags: [writer, staging, package, materialize, fetchContents, cancel, 138, 139, 074]
related: [138, 139, 074, 156, 188]
---

## Restart notes (2026-11-29)

**State.** Nothing started, no branch. main is at 2be36366 (188 merged),
not pushed. The host runs Release 680d200d (build 3742). That build doesn't
have 188, so the Go log is off and the writer logs no events. On
2026-11-29 the host's writer was stopped with SIGTERM. It exited in under
1 s and launchd restarted it as PID 46522.

**Read first:** this whole file; 138 (staging dirs and the sweep); 139
(package materialize through the writer); 074 (packages are fetched
whole); 156 (sessions outlive their Provider).

**Decide before coding:** see "Proposed approach (2026-12-08)" at the
bottom, which turns option 3 into a plan. The user has to approve it
first.

## Seen (host, 2026-11-29)

fileproviderd was busy because of a `dust` run from an rc shell over all of
`~/Library/CloudStorage`. After `dust` ended, KopiaWriter (PID 29374) still
used 20–40 % CPU and downloaded up to about 38 MB/s.

- **The stacks** (`sample`) showed kopia `objectReader.Read`, AES-GCM
  decryption and `iocopy.Copy`: copying object contents out to a file.
- **The open file** (`lsof -a +L1 -p 29374`) was fd 25, NLINK 0: a
  deleted file, 56 308 973 568 bytes:
  `writer-outgoing/7895DA99-…/Data/BAC34BDC-….img`.
  `Data/<UUID>.img` is the layout of a UTM VM bundle, so this was a
  `package.materialize` of a `.utm`. `dust` had a `…2.utm` open on
  one of the mounts.
- **The deletion** is in the unified log, at 13:33:43:
  `KopiaWriter: staging sweep: removed writer-outgoing/7895DA99-…, 5041 s old`.
  5041 s before that is 12:09:42, the time a set of Providers started.
  So the download began around 12:09. The sweep removed it after 84
  minutes, and the writer kept downloading into the unlinked file for
  about 4½ more hours, until it was stopped at 18:05.
- **No Provider logged** a `fetchContents done` or `failed` line for it:
  the call never returned. The Providers restarted several times in
  that window (fileproviderd invalidates idle ones).

If it had finished, `writeForProvider`'s `moveItem` would have failed,
because the source path was gone. All of that transfer was wasted.

## Mechanism

1. **The sweep assumes an old entry is abandoned.**
   `WriterClient.sweepStaging` (`app/KopiaExtension/WriterClient.swift`)
   removes `writer-incoming` / `writer-outgoing` entries whose ctime is
   older than `stagingMaxAge` (10 min). The writer runs it at start and
   then every hour (`app/Writer/main.swift`, the `sweep` timer). The
   comment says an entry in use "lives for one call (seconds; a large
   upload's clone for as long as the writer takes to read it)".
   A `package.materialize` (or a `content.ensure` of a large file) of
   tens of GB over B2 takes much longer than 10 minutes.
2. **The download can't be cancelled.**
   - `Extension.fetchContents` → `DomainSession.materializePackage` /
     `ensureMaterialized` → `writeForProvider` calls `KopiaFFI.call`
     without a `requestID`, so Go's `request.cancel`
     (`session.go`, `m.requests`) can't reach it.
   - fetchContents also sets no `progress.cancellationHandler`.
   - When the Provider that asked dies, the writer's `Peers.remove`
     detaches its sessions, but in-flight calls keep running.
   So the work outlives any caller who could use it.
3. **Packages are fetched whole (074),** so a tool that only lists or
   stats inside a dataless package starts a full download of it. In
   this case that was a VM disk image.

## Fix options (to decide)

1. **The sweep skips entries in use.** The writer tracks the staging
   paths of calls in flight (it sees `destPath` in the request) and the
   sweep leaves those alone. Alternatively, the Provider tracks them,
   but the writer is the one running the sweep. Small change. It fixes
   the deletion, not the waste when nobody is waiting.
2. **Cancel with the caller.**
   - fetchContents passes a requestID and sets
     `progress.cancellationHandler` to send `request.cancel`.
   - The writer cancels a peer's in-flight requests when the peer goes
     (`Peers.remove`).
   - `package.materialize` and `content.ensure` must honour `ctx`
     between objects and chunks.
   This stops downloads nobody will receive.
3. **Both.** Option 1 protects a slow call that still has a caller;
   option 2 ends one that doesn't.
4. *(Separate, maybe not wanted:)* a size cap or a confirmation before
   materializing a huge package. 074 chose "whole package"; this was
   triggered by a disk walk, not a user opening the VM.

Recommendation: 3.

yes.

## Verify

- **Swift test:** `sweepStaging` leaves an in-use entry alone, whatever
  its age.
- **Go test:** `package.materialize` with a cancelled ctx stops, and
  leaves nothing at `destPath` (or the caller removes it).
- **Guest:** mount a source holding a large package. Start a fetch of it
  (`cat` a file inside it), then `pkill -KILL -x Provider`. The writer
  should stop downloading within seconds: CPU near 0, `nettop` bytes_in
  flat. A fetch that runs past one sweep with its caller still alive
  should finish and move into place. To test that, set the sweep's age
  or interval short.
- Full runbook §10 list before merging.

## Workaround until fixed

If KopiaWriter is busy with no Provider activity, look for an unlinked
file in staging:

```sh
lsof -a -n +L1 -p $(pgrep -x KopiaWriter) | grep writer-
```

If there is one, stop the writer with `kill -TERM <pid>`. It closes its
sessions, flushing pending edits, and launchd starts it again on the next
connection.

## Proposed approach (2026-12-08)

This is option 3: A protects a slow call whose caller is still there,
B ends a call whose caller has gone. Both go on one branch, as separate
commits. Option 4 (a size cap) is not proposed. Each part below names
the code it changes. Nothing has been written yet.

### A. The sweep skips staging entries in use (writer only)

- **Track what's in use.** `serveCall` (`app/Writer/main.swift`) already
  parses each request. Before calling Go, it records the staging entry
  named in the args in a new locked `InFlight` set: `destPath` for
  `package.materialize` and `content.ensure`, and the `writer-incoming`
  clone path for uploads. It removes the entry when the call returns.
  The entry is the first path component under `writer-incoming` or
  `writer-outgoing`.
- **Leave it alone in the sweep.** `WriterClient.sweepStaging` gets a
  `skip: Set<String>` parameter. The writer's hourly timer passes
  `InFlight`. An entry in the set is left alone at any age, and the
  sweep logs it once per pass ("staging sweep: kept … in use, N s old").
- **Keep the age rule** for everything else. It still removes what a
  crashed writer or Provider left behind. While an entry is in use, only
  the call's own `writeForProvider` (on success or failure) or B's
  cleanup removes it.
- **Only the writer sweeps.** `grep` finds no other caller of
  `sweepStaging` outside the tests, so the writer's set covers every
  sweep.

### B. Cancel with the caller

1. **The writer cancels when a peer goes.** This is the case seen on
   2026-11-29, and the writer can handle it without help from the
   Provider.
   - For `package.materialize` and `content.ensure`, `serveCall` adds a
     `requestId` when the request has none (the same JSON rewrite as
     `injectConnection`).
   - `Peers` records each peer's requestIds while its calls are running.
   - `Peers.remove`, which runs on `XPC_ERROR_CONNECTION_INVALID`,
     returns them as well as the handles it detaches. The writer then
     calls `request.cancel` for each one through `KopiaFFI.callInProcess`.
   - Go already keys `ctx` by requestId (`Manager.Call`, `m.requests`),
     so the call's context is cancelled.
2. **The Provider cancels when fileproviderd does.**
   - `Extension.fetchContents` makes a requestId and passes it through
     `materializePackage` / `ensureMaterialized` to `KopiaFFI.call`.
   - It sets `progress.cancellationHandler` to send `request.cancel`
     with that id. Send it on another queue: the calling thread is
     blocked on the call.
   - This covers a Finder cancel, and fileproviderd giving up while the
     Provider is still alive.
3. **Go stops and cleans up.**
   - `Repo.Materialize` passes `ctx` to `restore.Entry`, and kopia's
     blob reads use it, so a cancel should fail the next blob fetch.
     *Check this in the Go test rather than assume it.* If `iocopy.Copy`
     inside one large file doesn't stop, wrap the destination writer so
     each `Write` checks `ctx.Err()`.
   - On any failure, `opPackageMaterialize` and `opContentEnsure` remove
     what they wrote at `destPath`. In case 1 no Provider is left to do
     it in `writeForProvider`'s catch.
   - A cancel also releases `muPackage.RLock`. Today an hours-long
     materialize holds that lock for its whole run, which blocks anything
     waiting for the write lock on that package's generation.
4. **Log it.** `wlog.info("cancelled N calls of gone peer pid P")`, and
   Go logs `package.materialize cancelled: id=…` (logged when Go logging
   is on).

### Tests

- **Swift:** `sweepStaging(skip:)` leaves an old entry in the set alone
  and removes one that isn't in it.
- **Swift (writer):** `Peers.remove` returns the requestIds of that
  peer only.
- **Go:** `package.materialize` and `content.ensure` with a ctx cancelled
  in the middle (a fake repo whose reads block) return within 1 s and
  leave nothing at `destPath`.
- **Guest:** the "Verify" steps above. A fetch of a large package plus
  `pkill -KILL -x Provider` should stop the writer's CPU and `nettop`
  bytes in within seconds. A fetch that outlasts a shortened sweep should
  still complete. A short build-time setting (`KB_SWEEP_SECONDS`)
  shortens the sweep for the test.
- Full runbook §10 list.

### Open questions for the user

- Should A also cover the app's own temporary files (`repo.validate`
  etc.)? I think not: they don't use the staging folders.
- Option 4 (size cap or confirmation) stays out unless you want it.

## Resumption (2026-12-08): 190 and 191 run as parallel agents

The plan is in the memory note `project_190_191_parallel_run.md`. In
short:

- One agent per issue, each in its own git worktree. The branches are
  `fix-190` and `fix-191`.
- The orchestrating session (not the agents) controls the VM: one branch
  at a time, through `build/vm.lock` in the main checkout.
- The orchestrator merges into main.
- Each agent records its progress in a "## Progress" section at the end
  of this file, on its branch, so a restarted session can pick up from
  there.

## Progress

- 2026-12-08, agent on branch `fix-190` (worktree
  `.claude/worktrees/agent-a141712b89651b9ce`), branched from main
  4ca76f74. Open questions: no answer in the file beyond "yes", so the
  defaults hold (A does not cover the app's temp files; no option 4).
- **A done** (commit "190 A: …"): `WriterClient.stagingEntry(of:)` +
  `sweepStaging(skip:)` (WriterClient.swift); writer `InFlight` set fed
  from `destPath`/`contentPath` in `serveCall`, passed to the sweep
  (main.swift). `KB_SWEEP_SECONDS=N make vm-build` (tools/vm/build.sh →
  build setting → Writer Info.plist `KopiaSweepSeconds`) sets both the
  sweep interval and the age to N s; empty in every other build. Swift
  tests in SharedConstantsTests (`testEntriesInUseAreKeptAtAnyAge`,
  `testStagingEntryOfPaths`); not compiled yet (VM).
- **B done** (commit "190 B: …"):
  - Go: `Repo.Materialize` wraps restore's output (`cancellableOutput`,
    materialize.go) so each content read checks ctx. **Checked, not
    assumed:** without it a cancel did NOT stop inside a file (a mutation
    run of `TestPackageMaterializeCancelledMidway` took 10.9 s after the
    cancel, 521 reads); kopia only checks ctx between entries, and
    local/cached reads ignore it. prefetch `grow`/`growTo` take the call's
    ctx (was `context.Background()`) and check it per 4 MiB chunk.
    `package.materialize` / `content.ensure` remove destPath on any
    failure and answer the new code `canceled` when ctx ended; Go logs
    `package.materialize cancelled: id=…` / `content.ensure cancelled`.
    Test hooks: `gokopiafp.SetMaterializeReadHookForTest`,
    `prefetch.SetGrowChunkHookForTest`.
  - Go tests: session/cancel_test.go (both ops through Manager.Call +
    request.cancel: return < 1 s, nothing at destPath, the next call
    works), prefetch/cancel_test.go (reader blocking on ctx; slow reader
    ignoring ctx).
  - Writer: `withRequestID` adds a requestId to package.materialize /
    content.ensure when missing; `Peers.beginCall/endCall` record it in
    `PeerRequests` (framework, WriterClient.swift, so tests reach it);
    `Peers.remove` returns `(handles, requests)`; the INVALID handler
    calls `cancelCalls` (logs "cancelled N calls of gone peer pid P",
    retries request.cancel up to 2 s while the call still runs, for the
    gap before Go registers the id). A call arriving after its peer is
    gone is refused with `canceled`.
  - Provider: fetchContents makes a requestId, passes it to
    `materializePackage` / `ensureMaterialized`, sets
    `progress.cancellationHandler` → `DomainSession.cancelRequest` on a
    global queue; mapError maps `canceled` → `CocoaError(.userCancelled)`.
    fetchPartialContents is left as is (bounded ranges; the writer side
    still cancels them when a Provider dies).
  - Swift test: `PeerRequestsTests` (SharedConstantsTests.swift).
- Host Go tests on B: `make test` all ok; `go test -race ./...` all ok
  except session, which hit the default 10 min timeout (running
  TestOpSnapshotListAndLatest, not a hang); `go test -race -timeout 40m
  ./session/` ok in 1242 s. Next: VM, when the orchestrator grants it.
- 2026-12-08 VM run (ed44934e, rebase onto main 4ca76f74 was a no-op).
  vm-health before: unhealthy only because the guest's /tmp test repo was
  gone (post-reboot); vm-fixture fixed it, then healthy on ed44934e.
  No Swift compile errors (no new warnings in changed code).
  §10: vm-test-swift --fixture PASS (ext 230 tests, 1 skipped, 0 failures;
  app 104, 0 failures; the 3 new tests passed), vm-ui-smoke PASS,
  vm-package-roundtrip PASS, vm-e2e PASS, vm-merge126 PASS. actionaudit
  (merge126 rerun with build/vm/actionaudit built): clean, 0/0/0/0, in
  both audited phases.
- Guest check 2 (3 GiB `BigPkg.rtfd/Data/disk.img` snapshotted into the
  fixture source, fresh mount, `cat` inside it): kill Provider + reader →
  writer CPU ~35 % → 0.8 % within 1 s, writer-outgoing emptied, no
  unlinked files; logs "cancelled 1 calls of gone peer pid …" and Go
  "package.materialize cancelled". Killing only the Provider (reader still
  waiting): the call was cancelled, fileproviderd relaunched the Provider
  and the new fetch completed (cat exit 0) — expected.
- Guest check 3 (kill only the reader, Provider alive): "fetchContents
  cancelled … request=…", Go cancelled within 50 ms, fetchContents failed
  with `canceled`, CPU → 0, staging empty.
- Guest check 4 used `KB_SWEEP_SECONDS=5`, not 60: a 3 GiB package
  fetch takes ~15 s here and the guest has ~11 GiB free, so nothing could
  outlast a 60 s sweep. Result: "staging sweep: kept
  writer-outgoing/5555998B-… in use, 9 s old" and "…14 s old", then
  "fetchContents done", `shasum` of the 3 GiB file OK (same hash as the
  earlier fetch). Gotcha found: `make vm-deploy` rebuilds, which dropped
  the setting on the first try; it must be passed to vm-deploy too
  (comment added in tools/vm/build.sh).

## Update 2026-12-10: verified on the host (Release build 3789, main 672b0cfe) — done

Watched the writer and extension logs plus KopiaWriter's CPU, network,
`writer-outgoing` and `lsof +L1` every few seconds, on the
`KopiaBrowser-vmimages` mount.

| Test | Result |
|---|---|
| 1. `cat storp-nas.tgz` (78.8 GB) + Ctrl-C | PASS, but not the 190 path: `cat` is served by bounded `fetchPartialContents` calls, which simply stop being asked for. |
| 2. `ls` inside `macOS 2.utm` (whole-package fetch) + Ctrl-C after 30 s | PASS: `fetchContents cancelled`, Go stopped 121 ms later (`canceled: materializing package: context canceled`), writer CPU 0, network stopped, `writer-outgoing` emptied, no unlinked files. A second run at 04:38 (cancelled after 1.4 s) also clean. |
| 3. Finder Download Now of `storp-vms.tgz` (8.4 GB) + × | PASS: Go stopped 469 ms later (`canceled: content.ensure "i4"`), ~994 MB in; item back to dataless; staging empty. |
| 4. Package download outliving the hourly sweep | PASS: `staging sweep: kept writer-outgoing/05283D04-… in use, 1823 s old` at 06:01:17; the download continued. Stopped from Finder at 06:10 after 2384 s and 21.7 GB: Go stopped 1.7 s later (removing the partial package), staging emptied, no unlinked files. Completion was not waited for (download too slow); the guest already verified a fetch completes past a sweep. |
| 5. Regressions | none seen: no stray `canceled` errors. |

Notes:
- The writer's sweep timer (`DispatchSource`, `.now()` + 3600 s) counts
  only time awake: the Mac slept ~20 min between 05:09 and 05:30, which
  moved the 05:41:55 sweep to 06:01:17. Harmless, but sweeps run less
  often than hourly on a Mac that sleeps.
- Package downloads ran at only ~10–15 MB/s (one sequential reader per
  file in kopia's restore); filed as prompts/193 with the user's
  direction to adapt fetch parallelism to the repository.
