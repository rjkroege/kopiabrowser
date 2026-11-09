---
id: 141
title: "A vm- wrapper for e2e.sh's live phases (testsnap.sh accept, write-accept), so the merge gate can run them on the guest"
status: backlog
priority: medium
type: tooling
created: 2026-11-08
updated: 2026-11-08
tags: [vm, testing, e2e, merge-gate]
related: [123, 139]
---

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
