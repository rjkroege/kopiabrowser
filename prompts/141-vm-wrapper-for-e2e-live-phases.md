---
id: 141
title: "A vm- wrapper for e2e.sh's live phases (testsnap.sh accept, write-accept), so the merge gate can run them on the guest"
status: in-progress
priority: medium
type: tooling
created: 2026-11-08
updated: 2026-11-09
tags: [vm, testing, e2e, merge-gate]
related: [123, 139]
---

## Status (2026-11-09, branch 141-vm-e2e, e757e429)

Implemented and verified on the branch; **not merged**. Waiting on the user
to merge (then status: done).

- Decisions (with the user): `tools/e2e.sh` got a `--vm` mode (Go on the
  host, then `vm-test-swift ARGS=--fixture` and `vm-e2e`); its host Swift
  and live phases and the host fixture restore are gone. testsnap.sh lost
  fresh/refresh/accept/write-accept/debug-add (they quit the host app,
  pkill'd its Provider, ran --reset-domains and --add-test-domain on the
  host) and the dead folders/nfolders/state.
- **accept changed shape:** `.snapshots` is gone since 054, so folder
  counts mean nothing. accept now adds/edits/deletes files in the fixture
  source on disk, `kopia snapshot create`s it, `--poll-now`, and waits for
  all three in the mount (rebaseToLatest + touched-container signals).
  Deleting that manifest doesn't change the mount (rebase never goes
  backwards, 034): the check is the writer log's `[rebase] skip` naming the
  previous manifest, and the marker file still present.
- write-accept asserts the diff lines exactly plus the JSON summary's
  added/removed = 1/1. Not `modified`: kopia reports 2 for one changed file
  (also for mkrepo's snapshot 2 -> 3). actionaudit not wired in.
- Negative check: one build with the `--poll-now` loop emptied and a 1 h
  debounce, guest only. accept FAILed (nothing in the mount in 90 s),
  write-accept FAILed (no snapshot in 180 s). Main's code redeployed after.
- Full gate on e757e429 deployed: `tools/e2e.sh --vm` (Go, Swift 172+91,
  ACCEPT + WRITE-ACCEPT PASS), vm-ui-smoke PASS, vm-package-roundtrip PASS,
  vm-fixture, vm-health healthy.

## Restart notes (2026-11-09)

Start here.

**State:** not started. It is the last hole in the merge gate (runbook
§10): every merge since 139 says "e2e live phases not run". 137 (merged
dbb59055) removed the gate's other manual step, the stale test kopia
cache, so `make vm-fixture` / `vm-test-swift ARGS=--fixture` now need no
cleanup and can be called freely from the new script.

**Read first:** `tools/vm/package-roundtrip.sh` (the model: `icloud_guard`,
`guest`, perl `alarm` wrapper `$T`, `fail()`, one `PASS`/`FAIL` line);
`tools/vm/lib.sh` (`guest`, `icloud_guard` ~line 110, `GUEST_QUIT_APP`
~line 83); `tools/vm/vkopia.sh` (kopia CLI on the guest against the
fixture); `tools/vm/attach.sh` (`--reset`); `tools/testsnap.sh`
(`accept`, `write-accept` ~line 150, `count`, `nfolders`, `delete-newest`:
what to port); `tools/e2e.sh` (phases 0–5); the `--poll-now` hook in
`app/KopiaBrowser/KopiaBrowserApp.swift` (~line 133: calls
`DomainModel.refresh` for every `DomainConfig`); runbook §10;
`tools/vm/README.md`.

**What's known (checked 2026-11-09):**
- Mount on the guest: `~/Library/CloudStorage/KopiaBrowser-KopiaTest`
  (`make vm-attach` waits for it). The guest app is
  `~/Deploy/KopiaBrowser.app`.
- `--poll-now` only acts in a fresh app process: `open` reuses a running
  instance and the scripting hooks run once, in `init()` (deployment
  skill rule 7). So `guest "$GUEST_QUIT_APP"`, then
  `open -n ~/Deploy/KopiaBrowser.app --args --poll-now`. Never osascript
  over ssh (Automation consent dialog) and never `pkill` the Provider.
- Every mount access needs the `$T` alarm wrapper: a dead domain hangs
  `ls`. Don't `find` the mount (forces full enumeration).
- testsnap.sh's `write-accept` changes are: append to `README.txt`, create
  `newfile.txt`, delete `empty.txt`. Port those, but assert on
  `vkopia.sh diff`, don't print it.
- KopiaTest on the guest is read-write (vm-package-roundtrip writes
  through it and gets a snapshot), so write-accept should work as is;
  the debounce delay decides the timeout (look it up in
  `gokopiafp/session`, don't guess).

**Decide with the user before coding:** the two questions under "Decide
while doing it" below. Recommendation: `tools/e2e.sh` stays host-only for
its Go phase and gets a pointer to `make vm-e2e`; delete testsnap.sh's
`fresh` (stale `rm -rf $CONTAINER/kopia`/`credentials`, `pkill`) since
runbook §9 already says live tests run in the VM.

**First steps:**
1. Branch `141-vm-e2e` from main.
2. `tools/vm/e2e.sh` from a copy of `package-roundtrip.sh`'s skeleton;
   `trap` that runs `tools/vm/vm.sh fixture` on exit, pass or fail.
3. accept: count `.snapshots` folders, `vkopia.sh snapshot create` on the
   fixture source, `--poll-now`, poll the count (+1, timeout), delete the
   newest manifest, `--poll-now`, poll back to baseline.
4. write-accept: record the newest manifest, make the three changes,
   poll `vkopia.sh snapshot list` for a new manifest, assert the diff.
5. `make vm-e2e` target + `.PHONY` + the Makefile header comment list;
   README row; runbook §10 list, dropping the "run them by hand" note.
6. Negative checks (Done when): a build with the `--poll-now` branch
   emptied must FAIL accept; one that never commits must FAIL
   write-accept. Deploy those to the guest only (`make vm-deploy`), then
   redeploy main's build.

**Acceptance:** "Done when" below, plus the full merge gate on the
branch's build.

## Problem

runbook §10 "Before merging any branch to main" (added with 139) says every
integration test passes on the branch's own build, deployed to the guest.
`tools/e2e.sh`'s live phases are on that list but can't run there:

- **`tools/e2e.sh`** is written for the host it runs on:
  - phase 0 and phase 5 run `tools/mkrepo.sh` / `rmrepo.sh` against the
    local `/tmp/kopiabrowser-testrepo`. On the guest that's
    `make vm-make-repo` / `vm-fixture`.
  - phase 2 runs `make test-swift-cover` on the host, which runs `quit-app`
    and registers `app/build/Debug` above the live Release (runbook §10,
    the reason `vm-test-swift` exists).
  - phases 3 and 4 call `tools/testsnap.sh` locally, i.e. against the
    host's mount.
- **`tools/testsnap.sh`** assumes the host build and the host's privileges:
  - `APP=…/app/build/Debug/KopiaBrowser.app`. The guest's app is
    `~/Deploy/KopiaBrowser.app`.
  - `refresh` and `fresh` quit the app with `osascript … to quit`. Over
    ssh that needs the Automation grant and otherwise blocks on a consent
    dialog (tools/vm/README "Gotchas"). The VM scripts use
    `GUEST_QUIT_APP` (SIGTERM).
  - `fresh` `pkill`s the Provider, which the VM tooling never does, and
    `rm -rf`s `$CONTAINER/kopia` and `$CONTAINER/credentials`, which have
    been stale since 095 (repository record in the Keychain only).
    `tools/vm/attach.sh --reset` does the same job the supported way.
  - `write-accept` only prints the `kopia diff` and asks the reader to
    check it ("verify the diff above"). It passes whenever any new snapshot
    appears, so it can't serve as a gate.
  - fixed `sleep`s (30 s, 45 s) instead of polling for the condition.

Until this is done the runbook tells whoever merges to run the two phases on
the guest by hand or to say in the merge that they weren't run.

## Wanted

`make vm-e2e` (`tools/vm/e2e.sh`), on the host, against the deployed guest
build. Same shape as `tools/vm/package-roundtrip.sh` (139): `icloud_guard`,
`guest`, `tools/vm/vkopia.sh`, `attach.sh --reset`, perl `alarm` around
anything that touches the mount, and one `PASS`/`FAIL` line at the end that
sets the exit status.

1. **accept** (history propagation): baseline `.snapshots` folder count in
   the mount; `vkopia.sh snapshot create` on the fixture source; trigger a
   poll (`open -n ~/Deploy/KopiaBrowser.app --args --poll-now` after
   `GUEST_QUIT_APP`); poll until the folder count is +1 (timeout); delete
   the newest manifest; poll until it is back to the baseline.
2. **write-accept** (write path): edit `README.txt`, create a file, delete
   `empty.txt` in the mount; poll until a new manifest appears; **assert**
   on `vkopia.sh diff <before> <after>`: exactly those three changes,
   ignoring "modification times differ". Optionally run `cmd/actionaudit`
   on the guest's log and store as well.
3. `make vm-fixture` at the end, pass or fail (trap).

Decide while doing it:

- whether `tools/e2e.sh` gets a `--vm` mode that calls these, or stays the
  host-only script and the runbook points at `vm-e2e`. Its Go phase
  (`make test`) runs on the host either way; its Swift phase becomes
  `make vm-test-swift ARGS=--fixture`.
- whether `testsnap.sh`'s host-only paths (`fresh`'s `pkill`/`rm -rf`,
  osascript quit) should be deleted now that live tests run in the VM
  (runbook §9: "run them in the VM … not on the host").

## Done when

- `make vm-e2e` passes on main's build, deployed to the guest, and fails
  when it should: e.g. a build with `--poll-now` made a no-op fails
  accept, and a write that never lands fails write-accept. Check that at
  least once with a deliberately broken build.
- runbook §10's merge list names `make vm-e2e` and drops the "run them by
  hand" note; `tools/vm/README.md` gets a row for it.
