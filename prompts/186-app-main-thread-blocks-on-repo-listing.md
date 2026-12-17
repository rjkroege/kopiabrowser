---
id: 186
title: "The app's UI blocks on the main thread while it fetches a list from the repository; do the fetch off the main thread"
status: closed
priority: medium
type: bug
created: 2026-11-23
updated: 2026-11-24
tags: [app, ui, concurrency, main-thread, picker, 075, 091]
related: [075, 091, 054]
---

## Reported (host, Release 2db2b9f9 / build 3692, 2026-11-23)

The user: "kopiabrowser ui should not block the ui main on fetching a list
of domains. needs to do that on a separate block". The user then
confirmed that the hang was in the subpath picker, i.e.
`listSubpathChildren`, the call the code shows blocking the main actor
(below).

## What the code does now

Calls into the Go FFI (`KopiaFFI.call`) are synchronous and block until the
repository answers. Over B2 that can take seconds, or much longer when the
network is down (see the 2026-09-02 DNS outage). If one runs on the main
actor, the whole app hangs (beachball).

- **Already off the main thread** (075): `DomainModel.listSources()` and
  `listSnapshots(source:)` are `nonisolated async`. The target builds in
  Swift 5 mode (`SWIFT_VERSION = 5.0`), so they run on the global executor
  (SE-0338). `validateAndAddDomain` uses `Task.detached`.
- **On the main actor, blocking:** `DomainModel.listSubpathChildren(source:path:)`
  (`app/KopiaBrowser/DomainModel.swift:712`) isn't `nonisolated`, so the
  `source.listDir` FFI call runs on the main thread. It's called from
  `SubpathPickerView.swift:201` for every directory level the subpath picker
  opens. This is the one the code confirms.
- **To check:**
  - `FileRootedPutBack.run` (`FileRootedPutBack.swift:36`, `repo.open` +
    `history.putback.resolve`), called from `SnapshotPickerView.swift:646`:
    which executor it runs on depends on the isolation of its caller's Task.
  - `PutBackXPC.resolve` (`PutBackView.swift:180`), a synchronous XPC call
    made inside an `async` loop in the view.
  - `NSFileProviderManager.getDomainsWithCompletionHandler` is asynchronous
    already, so the FileProvider domain list itself isn't the problem
    unless a caller waits for it.

## Step 1: confirm the stack

The user identified the subpath picker. To be sure nothing else on that
path blocks, capture the main thread while it hangs:
`sample KopiaBrowser 5` (or `spindump KopiaBrowser`) while it beachballs,
then look for `KopiaFFI.call` / `kopiafp_call` / an XPC send on thread 1.
Record the action and the stack here.

## Fix

Rule: no repository FFI call or synchronous XPC call on the main actor.
- Make `listSubpathChildren` `nonisolated async`, like `listSources` (it
  reads only `RepositoryStore.openSpec()` and calls the FFI).
- Make sure `FileRootedPutBack.run` and the `PutBackXPC.resolve` loop run
  off the main actor (`nonisolated`, or `Task.detached`), hopping back
  with `MainActor.run` only to update view state.
- Fix whatever Step 1 finds, if it's somewhere else.
- The UI shows a spinner while a fetch is running and stays responsive. A
  fetch the user leaves behind (closing the sheet) mustn't write into a
  view that's gone.

## Verify

- Guest: make the repository unreachable (as in 075's check: repo
  unreadable), open the subpath picker and step into a directory. The app
  stays responsive (the window moves, Cancel works) and shows the error
  when the call fails.
- The same check for the action Step 1 found.
- `make vm-test-swift ARGS=app`, then the full runbook §10 list.

## Restart notes (2026-11-24)

Nothing started yet: no `fix-186` branch, Step 1 not done, no code
changed. main is at 98558dc7 (not pushed). The host runs Release 2db2b9f9
(build 3692). 183 passed its live check on the host this morning, so
nothing else is waiting on the host.

Locations checked against main today:
- `DomainModel.listSubpathChildren` is still at `DomainModel.swift:712`,
  with no `nonisolated`. Its only caller is `SubpathPickerView.swift:201`.
- `listSources` (`DomainModel.swift:758`) is the `nonisolated async`
  pattern to copy.

To resume:
1. `git switch -c fix-186 main`.
2. Step 1 on the host: open the subpath picker, step into a directory of
   a large source (e.g. /a), and run `sample KopiaBrowser 5` while it
   hangs. Record the main-thread stack above. Taking a sample only
   reads the process, which is safe while the Provider runs.
3. Make the fix, then the guest checks under Verify. Don't `make app` /
   `make release` on the host while KopiaBrowser runs (see the
   kopiabrowser-deployment skill).
4. Run the full runbook §10 gate on the branch's own build before merging.

## Progress (2026-11-24, branch fix-186)

- Fix: `DomainModel.listSubpathChildren` is now `nonisolated async`. Its
  caller (`SubpathPickerView.loadChildren`, a `Task { @MainActor }`) awaits
  it, so `source.listDir` runs on the global executor. The view's
  `loadingPaths` spinner and `loadErrorByPath` already existed. A sheet
  closed mid-fetch only writes dropped `@State`, which is harmless.
- Audit of every `KopiaFFI.call` / `PutBackXPC` site in the app: nothing
  else runs on the main actor. `FileRootedPutBack.run` (static on a
  non-actor enum, called from `Task.detached`) and the `PutBackXPC.resolve`
  loop (`Task.detached` in `PutBackView.runPutBack`) are already off it.
  `repo.validate` is in `Task.detached`. `cancelConnect`'s
  `request.cancel` stays on main because it's local and returns at once.
- `make vm-test-swift ARGS=app`: 104 tests, 0 failures.
- Still to do: Step 1 sample on the host (optional now), the guest live
  check under Verify, and the §10 gate.

## Closed (2026-11-24)

- Step 1 (host stack sample) skipped. The code shows the block directly, and
  the guest check below shows it live.
- Live check: `make vm-ui-picker-check` (new). It stalls the test repo by
  making `repo/.shards` a FIFO. `chmod 000` can't be used because kopia
  fails at once with "permission denied", which hides the block. With the
  stall, the check expands a directory in the picker. On 7fafdffa (before
  the fix) the app showed Accessibility no window while listDir was pending.
  On the fix it answered in 1 s, showed "Loading…", and Cancel closed the
  sheet. The app was still running after the late fetch finished.
- Gate on 6f44ace0 (deployed to the guest, healthy): make test, vm-test-swift
  --fixture (ext 224 / app 104, 0 failures), vm-ui-smoke,
  vm-ui-picker-check, vm-package-roundtrip, vm-e2e (accept, write-accept),
  vm-fixture: all PASS.
- Host not redeployed yet: it still runs 2db2b9f9 (build 3692).
