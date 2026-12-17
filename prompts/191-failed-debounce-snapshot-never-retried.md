---
id: 191
title: "A debounce snapshot that fails is never retried: the edit stays only on this Mac until some other edit, Snapshot Now or a writer restart"
status: done
priority: high
type: bug
created: 2026-12-02
updated: 2026-12-16
tags: [writer, debounce, snapshot, commit, retry, observability, network, 047, 075, 088, 156, 188]
related: [047, 075, 088, 126, 142, 156, 181, 183, 188]
---

## Restart notes (2026-12-16)

**State.** main 186452ab has the first version of 191: 1/2/5-minute retries,
then giving up; network following; and the stall watch that parses
kopia's retry log text. Host build 3799 runs it. Host check B still hangs
on it (see History). Branch `fix-191-progress` implements the **current
plan** below. Its progress is in "## Progress" at the end of this file.

**Read first:** "Current plan" (it is the whole design), then the
Progress section.

## The bug (2026-12-02, host)

On 2026-12-02 at 07:07 a debounce commit of a 39 B edit failed while no
Provider was attached. Nothing retried it, so the edit stayed only on
this Mac for 50 min, until another edit in the same slice was committed
at 07:56. The user saw only Finder's normal "not uploaded" state.

- **Why nothing retried.** `doSnapshot` recorded the failure and
  returned. Nothing re-armed the debounce timer, and `reapIdle` never
  closes a session that has uncommitted edits.
- **Why the commit failed** was never found. That release build kept no
  error text. The same repro on the guest with a Provider detached
  succeeded 3 times out of 3 (2026-12-08).

## Current plan (user decisions 2026-12-16)

Terms: *local* is this Mac (the client). *Repo* is the infrastructure
that holds the repository.

### Situations

1. **Normal.** Commits complete.
2. **Hard error.** A commit attempt returned an error.
   - `ErrCommitsBlocked` (075 E2: the source's contents were collected)
     and `ErrSubpathGone` (142: the slice's folder was deleted) are not
     retried. They keep their existing messages, with no retry banner.
   - Every other hard error is retried as described under "Retries".
3. **Slow or failing, can't tell which.** An attempt is running, but no
   storage call has completed for a while. A stuck DNS lookup is an
   example (host check B).

### Banners in the app

| state | banner | button |
|---|---|---|
| no network (the writer's `NWPathMonitor`) | "No network connection available. Not uploading changes to the cloud." | none |
| hard error, or a timeout failure | "Failed. Re-trying every 30 minutes..." | "Stop trying for now?" |
| an attempt with no progress | "In-progress upload now very slow..." | "Stop trying for now?" |
| stopped by the user | "Not uploading" | "Try again now" |

- The no-network banner is shown once for the whole app. The other
  banners belong to one read-write domain and show on its row.
- Precedence on a row: stopped, then slow, then failed.

### Measuring progress

- The writer counts **completed storage calls** during each commit
  attempt.
  - A wrapper storage type is registered with kopia's blob registry
    (`gokopiafp/observed.go`). It wraps the repository's real storage in
    both handles.
  - It reports a `PutBlob` that returned, and a read that got an answer
    (including "not found").
  - It reports to the observer found in the call's context, so only the
    attempt's own calls count.
  - The plan first named kopia's `OnUpload`. That is not used: kopia calls
    it *before* each blob write and before each attempt at the session
    marker, so it keeps firing while every write fails.
- **Average.** The writer keeps a running (exponentially weighted)
  average of the time between successive completed blob writes. It is
  kept on the Manager, because all sessions share the network.
- **Stall threshold.** `max(minStall, stallFactor × average)`. Knobs:
  - `stallFactor` = 20.
  - `minStall` = 2 min.
  - With no average yet, the default gap is 10 s.
  - The average resets when `net.state` changes.
- **Slow.** No completed storage call for the stall threshold. The
  domain shows the slow banner. Any completed call clears it.
- **Stalled gaps are not averaged.** A gap longer than the threshold
  (including the one that ends a stall) is left out of the average.
- **Timeout failure.** No progress for 3 × the threshold cancels the
  attempt with `errUploadStalled`. That counts as a hard error.

### Retries

- After a hard error, the first retry comes **4 minutes** later. Further
  retries come **every 30 minutes**, with no end, until a commit succeeds
  or the user stops it.
- A new edit uses the normal debounce: 30 s quiet, or 5 min on an
  expensive or constrained network.
- **Offline**, no attempt is made (`snapshot.waiting`). When the network
  comes back, the domain commits after 1 minute if anything is waiting.
- Not retried:
  - only stuck records (088);
  - a closing session;
  - the two errors in situation 2 that have their own recovery.
- **"Stop trying for now?"**
  - It cancels a running attempt and disarms the retry timer.
  - It records `stopped` in the store's `commitFailure` meta, so the
    stop survives a writer restart.
  - While stopped, nothing commits on its own, including debounces of new
    edits and the shutdown flush. **New edits stay local.**
  - The stop is cleared in two ways:
    1. "Try again now" (or Snapshot Now). This makes one attempt at once.
       If it fails, the 4/30-minute retries start.
    2. **macOS reporting that the network came back** (offline →
       online). The domain then commits a minute later.

### Plumbing

- **Go → app.**
  - Go emits `upload.state {state: ok|failing|slow|stopped, since,
    error}` whenever a domain's state changes.
  - The writer, and the Provider when one is attached, store it in the
    App Group (`Shared.uploadStates`).
  - `repo.open` answers `commitFailing` (failing or stopped), so the
    state is right after a restart.
- **App → Go.**
  - "Stop trying for now?" goes over XPC to the domain's Provider
    (`stopUploads`), then to Go's `snapshot.stop` in the writer.
    `snapshot.stop` doesn't wait for the commit slot.
  - "Try again now" is the existing Snapshot Now path.

### Tests

- **Go:**
  - The storage wrapper reports to the right context only.
  - Steady writes never flag slow; no progress flags slow, and progress
    clears it.
  - The timeout cancels with `errUploadStalled`.
  - Stalled gaps aren't averaged.
  - Retries come at 4 and then 30 min (short timings in the tests).
  - Stop cancels a slow attempt, disarms the retries, skips debounces of
    new edits and persists across a reopen. Snapshot Now clears it, and
    so does the network coming back.
  - The blocked and subpath-gone errors aren't retried, and no
    `upload.state` failing is emitted for them.
- **Swift:**
  - `Shared.applyUploadEvent` maps `upload.state`.
  - `BackingCheck.uploadProblems` maps the states, for rw domains only.
- **Guest:**
  - A hard error (repository made read-only): the failed banner, the
    retry at 4 min, Stop → "Not uploading", then "Try again now"
    commits.
  - Offline: the banner; the network coming back clears a stop.
  - Full runbook §10 list.
- **Host** (`tools/t191.sh`): block the upload host (IPv4 and IPv6,
  without restarting mDNSResponder). Expect slow, then the timeout
  failure, the 4-minute retry, and the stop and try-again buttons.

### What stays from the first version (main d070795d / 186452ab)

- Network following:
  - The writer's `NWPathMonitor` sends `net.state`.
  - Offline, commits wait, and reads the caches can't answer fail at
    once with `.serverUnreachable`. Guest-verified that fileproviderd
    reads again with no stale error once the network is back.
  - On an expensive or constrained network, commits wait 5 min and the
    read-ahead is off.
- Failures are shown in the app only, not in Finder (README "Upload
  problems show in the app, not in Finder").
- Guest test methods:
  - Take the guest offline with `networksetup
    -setnetworkserviceenabled Ethernet off`, with a background re-enable
    armed first.
  - Make commits fail with `chmod -R a-w /tmp/kopiabrowser-testrepo/repo`.

## History (superseded)

- 2026-12-02 options: retry with backoff, plus showing the failure. The
  user chose both and asked for retries to follow `NWPathMonitor`.
- 2026-12-08 plan and decisions: retry 1, 2 and 5 min after a failure,
  then give up with a "Network should be fixed, please try again"
  button. This was implemented on main, and host checks A (offline) and
  D (offline reads) passed.
- 2026-12-15 host check B: with the upload host blocked, a commit took
  10–15 min to fail. Each storage call took ~51 s of kopia and minio
  retries, and kopia carried on past them. The fix, `commitwatch.go`,
  cancelled after 3 min of kopia "before retrying" log lines (merged as
  186452ab).
- 2026-12-16 host check B on build 3799 still hung. The writer was stuck
  in `getaddrinfo` → mDNSResponder, so kopia logged retries minutes
  apart and the log watch never fired. That led to the current plan,
  which removes the log parsing.

## Progress

### 2026-12-16: current plan implemented on fix-191-progress; VM gate run

Branch `fix-191-progress` from main 186452ab; tip 09f5917b (plus this
note). Not merged, host not redeployed.

**Code.**
- `gokopiafp/observed.go`: the storage wrapper. Registered as blob type
  `kopiabrowser-observed`; only `OpenRepositoryFromConfig` wraps (the
  path production and the guest use). Tools that open a config file are
  unwrapped.
- `session/uploadwatch.go`: the progress watch, the pace and the stop
  plumbing. Replaces `commitwatch.go`.
- `session/commitretry.go`: retries at 4 then 30 min; `commitFailure`
  gains `stopped` and drops `gaveUp`; `upload.state`; `snapshot.stop`.
  `net.state` offline → online clears a stop and resets the pace.
- The `upload.state` baseline is `repo.open`'s answer, so a session that
  is fine emits nothing.
- Swift:
  - `Shared.uploadStates` (key `uploadState`). The writer removes the old
    keys at start.
  - `CommitFailureOut.stopped`.
  - `DomainSession.stopUploads`.
  - XPC `stopUploads`.
  - App: `UploadProblem` failing/slow/stopped with the four texts, and
    the buttons.
  - Hook `--stop-uploads <path>`.
- README "Upload problems" rewritten. `tools/t191.sh` b/c rewritten:
  IPv6 blocked too, no mDNSResponder HUP.

**Gate on 09f5917b.**
- `make test`: ok. `go test -race ./session`: ok (764 s).
- `vm-test-swift --fixture`: ext 232 (1 skipped), app 105, 0 failures.
- `vm-ui-smoke`: PASS.
- `vm-upload191` (new, `tools/vm/upload191-check.sh`): PASS. Covered:
  - a hard error with the repo read-only;
  - "Failed. Re-trying every 30 minutes..." in the window;
  - the retry at +4 min, then `nextRetryIn=30m0s`;
  - the stop hook → `upload.state stopped` and "Not uploading";
  - no attempt in 75 s after an edit while stopped;
  - "Try again now" → committed, `ok`, banner gone;
  - network off/on while stopped → stop cleared and committed with
    `trigger=network`.
- `vm-e2e`: PASS. `vm-package-roundtrip`: PASS (on rerun, see below).
- `vm-merge126`: FAIL only on the known 194 actionaudit miscount (rebase
  logged 3, diff 2), the same as main.
- Gate harness gotcha (not this branch):
  - Running `vm-test-swift` while the deployed KopiaWriter is running
    breaks the writer for the next tests. The app tests start
    `~/Deploy/tests/KopiaBrowser.app`, BTM re-associates the writer
    agent with it, and from then on Providers get "Peer Forbidden" from
    the running writer. The Provider then mounts read-only and fails
    with "opening bbolt: timeout".
  - Fix: `make vm-deploy` (stops the writer), then let a Provider start
    the new one before package-roundtrip. Its pre-check fails with "isn't
    running" until then.
- Not covered on the guest: the **slow** state. A filesystem repo can't
  be made to stall. Go tests cover it (`TestStalledAttemptFailsAndRetries`,
  `TestStopEndsSlowAttemptAndHoldsEdits`, `TestProgressingAttemptNotCut`).
  The host check `tools/t191.sh b` / `c` covers it after deploy.

### 2026-12-16: host build 3805 (56365b10), t191 a and b

**A: PASS** (second run).
- Edit at 08:43:29, offline 08:43:33. At 08:43:59: `snapshot.waiting
  reason=offline`. The app showed the no-network banner.
- Online at 08:45:57. At 08:47:02: `snapshot.started trigger=network`.
  At 08:47:03: committed.
- The first run's early exit was the script: its countdown's `(( left
  -= 5 ))` returns 1 at 0, and under `err_return` the stage ended (fixed
  in b60c73b1).
- The recorder's `networkUnavailable` column stayed unset while
  offline. It reads the plist file, which cfprefsd hadn't flushed. The
  banner is the check.

**B, first run.**
- The block (`0.0.0.0` / `::`) made connections fail at once, so kopia
  gave up in about 52 s. That's a hard error: failing, a retry at +4 min,
  then 30 min. It never got slow.
- `block` now points the host at a root listener on loopback:443 that
  accepts and never answers (861ce4fb, 7f40e8f3).

**B, second run.** Slow and cut work; the retry came late.
- Edit at 09:04:20. Attempt at 09:04:50. Slow at 09:06:50 (2 min).
- Cut at 09:10:50: "no repository storage call completed for 6m0s …
  upload made no progress". Then failing, retry in 4 min.
- The retry started only at 09:18:37, after the script had given up and
  removed the block. The commit's `snapshot.started` had set off a
  working-set enumeration whose `rebaseToLatest` was waiting for the
  slot. It got the slot at 09:10:50 and sat in `repo.Refresh` against the
  blocked host until the block came off.
- Fix (ce0e9b75): `watchRead` cuts a rebase's or poll's storage calls
  after the stall threshold with no completed call. A retry is at most
  about 2 min late now. Moving those reads out of the slot is filed as
  195. t191 b waits 8 min for the retry.
- Tests: `TestStalledRebaseAndPollAreCut`, `TestReadWatchKeepsCallersCancel`,
  and `TestRetryNotHeldByStalledRebase`. The last hangs without the fix.

C not run yet.

### 2026-12-16: host build 3810 (6298fb7a), t191 b and c PASS

- **B, first run.** The app was right: slow at 10:20:01, 200 s into
  the attempt. That is the fresh writer's default threshold,
  20 × 10 s; you said "limits are fine". The script missed the event:
  it matched only the Provider's `"state":"slow"`, and with the Provider
  idle only the writer's `state=slow` line existed. Fixed in 5fee4358.
- **B PASS.**
  - Edit at 10:31:51. The commit started at 10:33:51 rather than at
    10:32:21, because a rebase holding the slot was cut at its 2-min
    threshold (ce0e9b75 working).
  - Slow at 10:35:51 (+2 min). Cut at 10:39:51 ("upload made no
    progress", +6 min). Failing.
  - A rebase took the slot after the failure and was cut at 10:41:51.
    The retry started on time at 10:43:51.
  - The retry failed fast ("connection refused") because the tarpit
    had died with EMFILE. Fixed in the script. Next retry in 30 min.
- **C PASS.**
  - Stop at 10:46:19 gave `state=stopped`, and nothing was tried for
    60 s.
  - After the unblock, "Try again now" at 10:49:15 briefly published
    `failing`, then committed at 10:49:17 with `ok`.
  - The brief `failing`: `clearStop` publishes the remaining failure
    before the manual attempt runs. It is cosmetic, about 2 s of
    "Failed. Re-trying..." between "Not uploading" and the commit.
- D not run.
- **D PASS** (same build). On `juggler.pdf`, which had never been
  downloaded: offline, the read failed in 0.60 s; back online, it read
  in 0.70 s.

All four host stages pass on build 3810. Merged to main; follow-ups are
195 (rebase/poll reads outside the commit slot) and the cosmetic
`failing` blip after "Try again now".
