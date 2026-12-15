---
id: 191
title: "A debounce snapshot that fails is never retried: the edit stays only on this Mac until some other edit, Snapshot Now or a writer restart"
status: open
priority: high
type: bug
created: 2026-12-02
updated: 2026-12-08
tags: [writer, debounce, snapshot, commit, retry, observability, 047, 075, 088, 156, 188]
related: [047, 075, 088, 156, 183, 188]
---

## Restart notes (2026-12-02)

**State.** Nothing started, no branch. main is past 5a2b8722 (190 filed),
not pushed. The host runs Release 7c5abc77 (build 3742), which predates
188: the writer drops session events while no Provider is attached, and
the Go log is off. So the failure below left no error text anywhere.

**Read first:** this whole file; `gokopiafp/session/debounce.go` (run
loop, `startFire`, `doSnapshot`); `session/backing.go`
(`createSnapshotChecked`); `session/lifecycle.go` (detach, `reapIdle`);
088 (stuck records and chains of identical snapshots); 075 E2 (commits
blocked); 188 (writer events while detached).

**Decide before coding:** see "Proposed approach (2026-12-08)" at the
bottom (retry policy and how the app shows the failure). The user has to
approve it first.

**Second question, still open:** *why* the 07:07 commit failed. See
"Cause of the failure: not found" below. Reproduce it on a build with
188 (main) so the error is logged.

## Seen (host, debugexercise slice of `rjkroege@adaskin:/a`, 2026-12-02)

| time (EST) | what |
|---|---|
| 07:06:32 | `createItem xattr-probe-20261202.txt` (39 B, xattr `liqui-binbuild#S`), item `i13398`; writer `repo.open → handle 13` |
| 07:06:38 | Provider `repo.detach handle 13`; "session stays open" |
| 07:06:54 | the Provider process exits (writer: `Connection invalid`) |
| 07:07:03 | debounce fires: `store.bbolt` and `staging/` touched (07:07:03/04); the writer makes 4 TLS connections to the repository host in 0.32 s, then nothing |
| 07:07–07:56 | no `/a` snapshot (latest stays 06:43:34, a `bins` commit); `i13398` stays `dirty`, the only dirty record; `evictUbiquitousItem` refuses it (-2008, `isUploaded=false`) |
| 07:56:15 | the user makes a folder in the mount; a new Provider adopts handle 13 |
| 07:56:54 | debounce fires, `snapshot.completed` k4c0320d…, files +1 dirs +1: the folder *and* the probe file |

Ruled out for 07:07: commits blocked (no `commitsBlocked` meta), subpath
missing, the hold (181: 39 B < 200 MiB), `FirstCommitSkipAt` (zero), a
sibling slice's newer commit (183: commits anyway). The other rw `/a`
slices (bins, making, software, vmimages) had no dirty records.

## Mechanism: no retry

- `debouncer.startFire` clears `firstDirty` and runs `doSnapshot`. When
  `createSnapshotChecked` fails, `doSnapshot` records a stats event and
  emits `snapshot.failed`, and returns. Nothing re-arms the timer.
- The next attempt comes only from: a new mutation (`schedule`), a manual
  Snapshot Now, the shutdown flush (`flushAndClose`), or a session reopen
  that finds dirty records (`session.go` ~1123, after a writer restart).
- While detached, `reapIdle` never closes a session with uncommitted
  edits, so the shutdown flush doesn't come either. The edit waits for
  the next edit in that slice, however long that is.
- `createSnapshotChecked`'s comment says "Any other failure ... is
  returned as is, so the next commit tries again": true only if there is
  a next commit.

Meanwhile the user sees nothing wrong: the file shows the "not uploaded"
state, which is also what a normal edit shows for its first 30 s.

## Cause of the failure: not found

The release build recorded nothing: `stats.Recorder` only writes to the
Go logger (`io.Discard`), and the 7c5abc77 writer drops
`snapshot.failed` with no Provider attached (188).

What the logs do show: the failed run and the successful 07:56 run both
start with the same 4 requests to the same host within ~0.3 s; the
successful run continues with ~8 more (one to a second host) and
commits, the failed run stops after the 4th. So it failed after the
initial repository reads (the conflict check and latest-manifest read)
and before any upload. Two candidates:

1. A transient repository/network error on the 4th request.
2. Something tied to a session with no Provider attached. Nothing obvious
   in code: `repo.detach` only records `detachedAt`, and `snapCtx` is
   session-scoped. No host log shows a detached commit succeeding in this
   window (the 06:35–06:43 `bins` commits had their Provider attached).

To settle it: on the guest with a build from main (188 logs `event
snapshot.failed` in the writer category), make an edit and let
fileproviderd invalidate the Provider before the 30 s debounce fires.
Repeat a few times; also with a Provider attached as the control.

## Fix options (to decide)

1. **Retry with backoff in the debouncer.** On a failed fire with dirty
   records left, re-arm with a growing delay (e.g. 1, 2, 5, 15, 30 min,
   then every 30 min). A new mutation resets to the normal 30 s quiet.
   Don't retry `ErrCommitsBlocked` or `ErrSubpathGone` (075 E2, 142:
   they have their own recovery), and keep stuck records out of the
   count (088, `DirtyCountExcludingStuck`) so a permanently failing
   record can't produce a retry loop.
2. **Say so.** A failed debounce commit is logged by the writer
   whatever the attach state (188 already does the logging on main) and
   sets a Shared flag the app can show, like commits-blocked.
3. **Both.** Recommendation: 3.

can the Swift code have access to NWPathMonitor? if so, can we gate retries
and activity on the kind of network? i.e. if on cellular, increase times between debounces,
etc. 

## Verify

- **Go test:** a debounce fire whose `CreateSnapshot` fails once
  (injected error) commits on its own at the first backoff, with no new
  mutation. `ErrCommitsBlocked` is not retried. A record stuck past
  `StuckRecordThreshold` doesn't keep re-arming.
- **Go test:** a new mutation during backoff resets to the 30 s quiet.
- **Guest:** inject a failure (e.g. block the repository host for one
  fire) with no Provider attached; after the block is lifted the edit
  commits without further edits (`kopia snapshot list`).
- Full runbook §10 list before merging.

## Workaround until fixed

If a file in a mount stays "not uploaded" for more than a few minutes,
use Snapshot Now on its domain, or make any edit in the same slice. Check
with `/usr/local/bin/kopia snapshot list 'rjkroege@adaskin:/a'`.

## Proposed approach (2026-12-08)

This is option 3. Step 0 runs first because the cause is still unknown.
Nothing has been written yet.

### 0. Reproduce on current main first

- 126 now rebases onto the latest snapshot before each commit, which
  changes the first repository reads of a commit, the part where the
  07:07 run stopped. So reproduce on a guest build from main, not 7c5abc77.
- 188's writer logs `event snapshot.failed` whatever the attach state,
  so the error text will be in the writer's log.
- Run the repro from "Cause of the failure" a few times: an edit, then
  the Provider invalidated before the 30 s debounce fires. Run it as a
  control with a Provider attached too.
- If it fails only when detached, that's a separate bug and gets its
  own fix on this branch. The retry below is needed either way: a
  transient network error has the same effect.

### 1. Retry with backoff (Go, `session/debounce.go`)

- **The fire reports whether to retry.** `fire` becomes
  `func(string) (retry bool)`. `doSnapshot` returns true only when all
  of these hold:
  - `createSnapshotChecked` failed;
  - the error is not `ErrCommitsBlocked` or `ErrSubpathGone` (they have
    their own recovery, 075 E2 and 142);
  - the error is not the session's context being cancelled (closing);
  - `DirtyCountExcludingStuck(StuckRecordThreshold, now) > 0`, so a
    record that fails every time (088) can't keep the loop going.
- **The debouncer schedules the retry.** On `fireDone` with retry
  wanted, `run()` sets the existing single timer to
  `retryDelays[min(step, len-1)]` and increments `step`.
  - `retryDelays = [1m, 2m, 5m, 15m, 30m]`, then every 30 min with no
    end, as long as the conditions above hold.
  - The timer fires `startFire("retry")`.
  - It reuses `d.timer`/`d.timerC`, so a new mutation's `arm()` replaces
    it with the normal 30 s quiet. `step` is reset to 0 on a mutation
    and on any successful fire.
  - `firstDirty` stays zero during backoff, so the 30 s / max-latency
    rules apply only to new edits.
- **Close and Snapshot Now.** `flushAndClose` stops the retry timer and
  makes its usual last attempt. A manual Snapshot Now that succeeds
  resets `step`, through the same success path.
- **Hold wake (181).** No change. `armHoldWake` already re-arms on its
  own, and a fire that's only holding returns retry=false.

### 2. Say so

- **Go keeps the state.** In store meta, `commitFailure` =
  `{since, lastAt, attempts, error}`. It is set or updated on each
  retryable failure and cleared on success. Because it's in the store,
  it survives a writer restart, and `repo.open` can report it.
- **Events.** `snapshot.failed` gains `attempts` and `nextRetryIn`. The
  writer logs it at `.error` (188's `logEvent`), so it's kept past the
  ~hour-long info purge, and logs the next retry time.
- **Shared flag.** This is the commits-blocked pattern:
  - `Shared.commitFailingDomainIDs` in the App Group defaults.
  - `repo.open`'s result gains `commitFailing`, which
    `DomainSession.applyBackingState` copies into the flag.
  - The Provider sets the flag on `snapshot.failed` and clears it on
    `snapshot.completed`.
  - The case in this issue had no Provider, so the **writer** sets the
    flag too. It has the App Group, but it needs handle → domain ID. It
    records that at `repo.open`; check whether the open args already
    carry the domain ID, and add it if not.
- **App.** `BackingCheck` gains a `.commitFailing(since:, error:)`
  problem, shown on the domain's row: "Changes not saved to the
  repository since HH:MM: <error>", next to the existing Snapshot Now.
  - It shows only after **3 consecutive failures** (about 8 minutes into
    backoff), so a single network blip doesn't flash a warning.

### Tests

- **Go:** the three "Verify" tests above, plus:
  - The backoff sequence uses an injected clock or a short
    `retryDelays`. A failure that succeeds on the 2nd retry commits with
    no new mutation.
  - `ErrCommitsBlocked`, `ErrSubpathGone`, a cancelled ctx, and
    only-stuck records don't re-arm.
  - A mutation during backoff fires after 30 s, and the step goes back
    to 0.
  - `commitFailure` meta is set after a failure, cleared on success, and
    returned by `repo.open`.
- **Swift:** `BackingCheck` maps `commitFailing` to the new problem only
  for rw domains.
- **Guest:**
  - Block the repository host with `pf` for one fire, with no Provider
    attached.
  - Check that the writer log shows `snapshot.failed attempts=1
    nextRetryIn=1m0s` and that the flag is set.
  - Unblock. The edit should commit without any new edit
    (`kopia snapshot list`), and the flag should clear.
- Full runbook §10 list.

### Decisions for the user

1. The backoff schedule `1, 2, 5, 15, 30 min`, then every 30 min with
   no end. Alternatively, stop after N tries and rely on the warning.

check network state. if not available (i.e. no network), don't try to request.
research if there is a way to communicate to fileproviderd that file is temporarily unavailable because
of network? does fileproviderd support network availability?

summary: retry 1, 2, 5 minutes after network (NWPathMonitor) supposedly available.

2. When the app shows the warning: after 3 failures (proposed), on the
   first, or only after a set time (e.g. 15 min).

show a warning in the app if the network is not available. add messaging to indicate that
the KopiaBrowser will resume when the network is available.


3. Whether a failing commit should also show on the files, with
   Finder's "not uploaded" state plus an error, or only in the app.
   Proposed: app only. Finder's error badges have been unreliable
   (183).

## Update 2026-12-08: revised after the user's comments

The comments above (under "Fix options" and under decisions 1 and 2) ask
for retries and other activity to follow the network state. The plan
below replaces step 1 of the proposed approach and adds to step 2. Step
0, the Go state, the events and the tests otherwise stand.

### Can the code see the network state?

Yes. `NWPathMonitor` is in the Network framework. It needs no
entitlement and works in a sandboxed process, so the writer, the
Provider and the app can each run one. A path gives:

- `status`: `.satisfied`, `.unsatisfied` or `.requiresConnection`.
- `isExpensive`: cellular, or a Personal Hotspot.
- `isConstrained`: Low Data Mode.
- `usesInterfaceType(.cellular)`.

`.satisfied` means a route exists, not that the repository host can be
reached: a captive portal or DNS outage still looks satisfied (see the
2026-09-02 B2 DNS outage). So retries are still needed when the path
says the network is up.

### Where it lives

- The **writer** runs the monitor. It runs every commit, and it outlives
  the Providers.
- On each change it calls a new op, `net.state {available, expensive,
  constrained}`, through `KopiaFFI.callInProcess`. Go keeps it on the
  `Manager` and passes it to each session's debouncer.
- It logs the change: `wlog.info("network: available=… expensive=…")`.
- Without a writer (in-process Provider, the tests), Go assumes the
  network is available and not expensive. That's today's behaviour.

### Commits (debouncer)

- **No network:** a debounce fire doesn't try. It keeps the records
  dirty, emits `snapshot.waiting {reason: "offline"}` once, and arms no
  timer. A new edit also just waits.
- **Network back:** the debouncer fires after 1 minute if anything is
  dirty, so the route can settle.
- **Failure with the network up:** retry 1, 2 and 5 minutes after the
  failure. After the third failure, keep retrying every 5 minutes and
  show the warning (step 2). A new edit restarts the sequence at the
  normal 30 s quiet. A change to "network back" restarts it at 1 minute.
- **Not retried** (unchanged): `ErrCommitsBlocked`, `ErrSubpathGone`, a
  closing session, only-stuck records.
- **Expensive or constrained network** (cellular, hotspot, Low Data
  Mode):
  - The quiet period goes from 30 s to 5 min and the max latency is
    doubled, so a stream of edits makes fewer, larger commits.
  - The 128 read-ahead (prefetch) is off.
  - Reads a user asks for (fetchContents) are unchanged: someone is
    waiting for them.
  - The numbers are knobs in one place, to tune later.

### Reads while offline (fileproviderd)

- With no network, `fetchContents` and `enumerateItems` for content not
  in the local caches fail at once with `NSFileProviderError.serverUnreachable`.
  Today they wait for kopia's network timeout.
- Content already on disk, the block cache and the store's listings are
  still served, so a folder that's been listed still opens offline.
- **What fileproviderd does with `serverUnreachable` is not documented.**
  Apple's reference defines it only as "the extension can't reach the
  server". The only retry wording Apple gives is for
  `providerDomainTemporarilyUnavailable` ("try again later"), and
  nothing says fileproviderd retries when the network comes back.
- So the guest test checks it: take the network away, open a dataless
  file (expect an error at once, not a hang), restore the network, open
  it again. Also check whether fileproviderd retries on its own and
  whether Finder shows anything.
- If a stale "unreachable" result sticks, as an Apple forum thread
  reports for errors on iCloud files, call `signalEnumerator(for:
  .workingSet)` when the network comes back.
- Not proposed: `NSFileProviderManager.disconnect(reason:)`, which makes
  Finder show a message. While disconnected the system stops calling
  the extension at all, so even content it could serve from its own
  caches would fail. Not checked live. Per-item errors are less
  disruptive.

### Messages in the app

- **Offline:** while the writer reports no network, the app shows on
  every rw domain with unsaved changes: "No network. Changes are saved
  on this Mac and KopiaBrowser will upload them when the network is
  back." On every domain it shows: "Files not yet downloaded can't be
  opened until the network is back."
  - Shared flag `Shared.networkUnavailable` (one for all domains), set
    by the writer.
  - The app could run its own `NWPathMonitor`. The flag keeps the app's
    message in step with what the writer actually does.
- **Failing with the network up:** unchanged from step 2: after 3
  failures, "Changes not saved to the repository since HH:MM: <error>".

### Tests added to the list above

- **Go:**
  - With `net.state` unavailable, a fire makes no commit and arms no
    timer.
  - After `available`, it commits after 1 minute (short delays in the
    test).
  - With `expensive`, the quiet period is the longer one.
- **Guest** (the network can be taken away by turning off the guest's
  adapter, or with `pf`):
  - Edit while offline: the writer logs `snapshot.waiting offline` and
    the app shows the message.
  - Network back: the edit commits within about 1 minute with no new
    edit.
  - A dataless file opened offline fails at once, not after a timeout.
  - The fileproviderd behaviour above, recorded in this file.

### Decisions still open

1. After the 1, 2 and 5 minute retries with the network up: keep trying
   every 5 minutes (as written above), or stop and rely on the warning?
2. Is the cellular/expensive behaviour above (5 min quiet, no
   read-ahead) what you meant, or should commits wait for a
   non-expensive network altogether?
3. (Unchanged) whether a failing commit shows on the files in Finder or
   only in the app. Proposed: app only.

## Decisions 2026-12-08 (user)

1. **Retries:** after the 3rd failed try with the network up (1, 2 and
   5 minutes after the first failure), stop retrying. The app shows a
   non-blocking warning on the domain's row with a button, "Network
   should be fixed, please try again". The button makes one more
   attempt (the same path as Snapshot Now) and starts the 1/2/5
   sequence again. A new edit, or the network coming back, also starts
   it again. So the "every 5 minutes after that" in the revised plan is
   dropped.
2. **Cellular, hotspot, Low Data Mode:** commit less often (5 min quiet,
   doubled max latency) and no read-ahead, as in the revised plan.
   Commits do not wait for a non-expensive network.
3. **App only:** failures show in the app, not on the files in Finder.
   This is noted in README.md, "Upload problems show in the app, not in
   Finder". That section describes 191's behaviour, so 191 must make it
   true or change it.

The plan is approved with these changes. For how the work is run, see
"Resumption" below.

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

### 2026-12-08: code written on fix-191 (agent, worktree)

Branch `fix-191` from main f378300f. No VM run yet; Swift is not built
(host rule: no xcodebuild), only type-checked with `swiftc -typecheck`
against a scratch-emitted KopiaExtension module (no errors in the changed
files).

**Interpretation of "3 failures".** The first failed attempt (an edit's
debounce, the network coming back, or Snapshot Now) starts a sequence;
retries follow 1, 2 and 5 minutes after each failure (about 8 minutes in
all); when the third retry fails (attempts=4) Go gives up and the app
shows the warning. README's "Upload problems" section was reworded to
say exactly that.

**Go (gokopiafp):**
- `session/debounce.go`: the fire returns a `fireOutcome`
  {ran, failed, retryIn, offline}; `run()` re-arms the one timer with
  trigger `retry` (backoff), `network` (settle 1 min after the network
  comes back, only if the last attempt failed or waited), or `debounce`
  (an edit, which wins over a pending retry). `releaseWith(outcome)` lets
  Snapshot Now start the backoff. Expensive/constrained network: quiet
  5 min, max latency x2 (`debounceConfig`). Offline: `doSnapshot` doesn't
  try, emits `snapshot.waiting {reason: offline}` once per offline period.
- `session/commitretry.go` (new): retry policy (`defaultRetryDelays`
  1/2/5 min), store meta `commitFailure` {since, lastAt, attempts, error,
  gaveUp}, `snapshot.failed` gains attempts/gaveUp/since/nextRetryIn;
  not retried: ErrCommitsBlocked, ErrSubpathGone, cancelled ctx, only-stuck
  records. `net.state` op (Manager-wide `netState`), `offlineReader`.
- Offline reads: `content.ensure` cache misses and `dir.enumerate` of a
  never-listed directory fail at once with `repo-unreachable`
  (→ `.serverUnreachable`); cached content and listings still served.
- `prefetch.Cache.SetReadAhead(false)` on an expensive network.
- `hold.go`: the `retry`/`network` triggers hold large items like `debounce`.
- `repo.open` answers `commitFailing` (the commitFailure once gave up, else
  null), adopt and fresh. Manual `snapshot.completed` now carries the
  session's handle (s.emit) so the writer can clear the flag.
- Tests: `session/commitretry_test.go`, `prefetch/readahead_test.go`.

**Swift:**
- `Shared/SharedConstants.swift` (appended `extension Shared`, plus one
  line in `removeStateDir`): `commitFailingDomains`,
  `waitingOfflineDomainIDs`, `networkUnavailable`, `applyUploadEvent`.
- `Writer/main.swift`: `NWPathMonitor` → `net.state` + `Shared.networkUnavailable`
  (cleared at SIGTERM); `SessionDomains` (handle → domain ID from
  repo.open's stateDir) so events of detached sessions set the flags;
  `snapshot.failed` now logged at .error, `snapshot.waiting` at .info.
- `KopiaExtension`: `RepoOpenResult.commitFailing`,
  `DomainSession.applyCommitFailing`, `Extension.handleGoEvent` applies the
  upload events too.
- App: `UploadProblem` + `BackingCheck.uploadProblems` (BackingCheck.swift);
  SnapshotPickerView shows an offline banner, a per-row note for r/w
  domains with edits waiting, and the failing warning with the button
  "Network should be fixed, please try again" (PutBackXPC.snapshotNow).
  Flags re-read every 5 s.
- Swift tests: `ExtensionTests.testUploadEventsSetAppFlags191`,
  `testOpenClearsStaleCommitFailing191`;
  `BackingCheckTests.testUploadProblemsCommitFailingOnlyForReadWrite191`.

**Not done / for the VM:** step 0's repro (why the 07:07 commit failed)
and the fileproviderd behaviour of `.serverUnreachable` offline are guest
checks.

### 2026-12-08: host Go tests pass; READY FOR VM

- `go test ./...` (all 17 packages) pass; `go test -race ./session`
  passes (1113 s; give it `-timeout 40m` when another agent's tests
  share the CPU, the default 10 min timed out once). The other packages
  passed under `-race` earlier the same day.
- Fixed after the first race run: a manual Snapshot Now refused for
  ErrCommitsBlocked / ErrSubpathGone emits no `snapshot.failed`
  (TestCollectedSourceBlocksCommits), and the retry tests wait for the
  failure meta to clear.
- Next: the orchestrator's VM grant; then rebase onto main, the §10 gate,
  and the guest checks listed in the READY FOR VM report.

### 2026-12-08: VM run 1 (rebased onto main 23bbcf3f, build ba359bb4)

- Rebase: conflicts in `prefetch/cache.go` (growStep gained ctx in 190;
  kept with the read-ahead switch), `session/ops.go` (contentEnsureError:
  190's cancel path first, then errOffline → repo-unreachable),
  `Writer/main.swift` (190's InFlight next to SessionDomains). Host
  `go test ./...` ok, `go test -race ./session` ok (1200 s).
- §10 on ba359bb4: vm-test-swift --fixture ok (ext 232, app 105; the
  three 191 and three 190 tests pass), vm-package-roundtrip PASS,
  vm-e2e PASS, vm-merge126 PASS with actionaudit clean (2 runs).
  vm-ui-smoke first stopped on a locked guest screen; PASS once unlocked.
- How the guest was taken offline: `networksetup
  -setnetworkserviceenabled Ethernet off` works over ssh without sudo
  (admin user); a background `sleep N; ... on` is armed first.
- How commits were made to fail: `chmod -R a-w
  /tmp/kopiabrowser-testrepo/repo` (the fixture repo is local, so the
  network doesn't matter): "mkdir .../repo/q/aa9: permission denied".
- Check 2 (offline during a debounce): snapshot.waiting at the 30 s fire,
  no attempt; net back → trigger=network commit 60 s later. PASS.
- Check 3 (3 retries fail): attempts at +0, +1, +3, +8 min, 4th
  gaveUp=1; commitFailing set in the App Group; the app shows "Changes
  not saved to the repository since 3:38 AM: …" and the button. PASS.
- Check 4 (button, repo still read-only): manual commit fails, backoff
  restarts (attempt 1, retry in 1m), warning cleared, note "Still
  failing: …". Permissions restored: the 1-min retry committed
  ("snapshot succeeded after 1 failed attempts"). Bug: the "Still
  failing" note stayed. Fixed in 49a002d0 (Shared.lastSaved).
- Check 5 (offline reads): dataless `cat` fails in 0.24 s and a
  never-listed `ls` in 0.05 s, both "Operation timed out" (how
  fileproviderd shows .serverUnreachable); offline edits still read.
  Network back: the same reads succeed at once (no stale error, no
  signalEnumerator needed). networkUnavailable/waitingOffline flags set
  and cleared as designed (waitingOffline clears when the network
  returns, before the settle commit).
- Check 6 (step 0, detached Provider): edit, Provider killed 3 s later,
  3 runs: all three debounce commits succeeded from the writer. The
  07:07 failure does not reproduce on the guest.
- Next: rebuild 49a002d0, redeploy, rerun §10 and the button check.

### 2026-12-08: VM run 2 (build a476dfb3, with the note fix); VM RELEASED

- Checks 3+4 redone: retries at +0/+1/+3/+8 min, gave up; the app showed
  the warning; the button with the repo still read-only gave "Still
  failing: …" and restarted the retries; permissions restored, the 1-min
  retry committed and the note went away (Shared.lastSaved set).
- §10 on a476dfb3: vm-test-swift --fixture ok (ext 232 / 1 skipped,
  app 105; 191's three and 190's three pass), vm-ui-smoke PASS,
  vm-package-roundtrip PASS, vm-e2e PASS, vm-merge126 PASS, actionaudit
  clean (both merge126 runs). Final vm-fixture done; guest healthy on
  a476dfb3, network enabled, repo writable.
- Ready to merge once the orchestrator agrees. Not reproduced: the
  07:07 failure itself (step 0); the retry covers it either way.

## Update 2026-12-15: host checks (build 3789, tools/t191.sh)

| Check | Result |
|---|---|
| A offline during an edit | PASS (twice, 05:47 and 15:34). Offline 15:34:55, `snapshot.waiting reason=offline` 15:35:20, online 15:36:54, commit `trigger=network` 15:37:54, completed 15:37:55. The app showed the no-network banner, then cleared it. |
| B upload host blocked (`/etc/hosts` → 0.0.0.0), network up | FAIL: the commit **hangs, it never fails**. 05:57:35 → completed 2 s after the unblock at 06:07:08; again 15:39:45 → 15:54:21. No `snapshot.failed`, so no retries, no give-up, no warning. |
| C the button | Not reachable (needs B's give-up). |
| D offline read of a dataless file | PASS: `fetchPartialContents failed … repo-unreachable … no network` in 9–12 ms; the read worked again online. |

Open: a commit to an unreachable upload host never returns an error, so
191's retry/warning path never runs for this (likely the most common)
kind of outage. kopia's own blob retries are bounded (10 attempts, ≤ 32 s
sleeps), so the hang is elsewhere: needs a goroutine dump of the writer
during a blocked commit. Proposed fix: a deadline on each commit attempt
(e.g. 5 min) that turns a hang into a failed attempt.
Note: the app's `networkUnavailable` key was never seen in the plist
file by the 5 s sampler although the banner showed; the file lags
cfprefsd, so the sampler is not evidence either way.

## Update 2026-12-15 (later): why B hung, and the fix (branch fix-191-stall)

**Cause: not a hang but a very slow failure.** Reproduced with a real kopia
repository on a local S3 server (`rclone serve s3`), opened while the
server was up and then stopped, as the writer's repository is when the
host is blocked:

- One storage call to an unreachable endpoint takes ~51 s to fail: kopia's
  `retrying` wrapper makes 10 attempts, and minio retries each of those up
  to 10 times.
- kopia does not stop at those failures. Each new content first tries to
  write the session marker blob (`writeSessionMarkerLocked`), fails after
  ~51 s, and the upload carries on with the content held in memory; only
  the final flush fails the commit. With 2 small files that took 2.5 min.
  A real tree has many more content writes, hence 10-15 min, and when the
  block was lifted the final flush went through and the commit completed.

**Fix (session/commitwatch.go).** Each commit attempt watches kopia's
`retry` logger through its context (each failed attempt logs "got error
... before retrying"). Once storage has failed without a break of 90 s for
3 min, the attempt is cancelled and fails with `repository storage
failing: failed without a break for 3m0s; last error: ...`, which 191's
retry sequence handles like any other failure. A slow upload whose
storage works logs no retries and is never cut. In the probe, the 20
retries of a blocked commit were never more than 11 s apart.

Expected on the host (tools/t191.sh b): failures at about +4, +8, +12 and
+20 min after the edit, the last giving up; then the warning and the
button.
