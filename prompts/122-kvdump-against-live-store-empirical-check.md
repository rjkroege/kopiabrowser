---
id: 122
title: "Check empirically what kvdump does against a live domain's store.bbolt, and make design.md and runbook.md say the same thing"
status: backlog
priority: low
type: research
created: 2026-11-03
updated: 2026-11-09
tags: [kvdump, bbolt, store, tooling, docs]
related: [080, 120, 124, 129, 130, 142]
---

## Restart notes (2026-11-09)

Start here. Branch `122-kvdump-live-store` (from main 7fd0330e). Nothing
done yet.

**What changed since this was filed (checked on the guest 2026-11-09):**
- The lock holder is no longer "the extension" in general. Since 124 a
  read-write domain's session runs in **KopiaWriter**: on the guest,
  `lsof` shows KopiaWriter (not the Provider) holding
  `domains/<id>/store/store.bbolt` (fd 7u) and
  `store/prefetch/prefetch.bbolt` (fd 8u). A read-only or pinned domain's
  session still runs in Provider.appex until 129. Test both holders.
- The path is `domains/<id>/store/store.bbolt`, not
  `domains/<id>/store.bbolt` as the Task below and runbook §4's example
  (~line 1067) say. Fix the runbook example while you're there. The
  directory also holds `delta/` and `prefetch/prefetch.bbolt`.
- Live tests belong on the guest (runbook §10), not on a host domain. The
  guest has **no Go** and never builds: build kvdump on the host (`cd
  gokopiafp && go build -o ../build/vm/kvdump ./cmd/kvdump`; both arm64)
  and copy it over (`rsync build/vm/kvdump goldenmac.local:Deploy/bin/`).
  Run it through `tools/vm/vm.sh run` (it does the iCloud check first), or
  `source tools/vm/lib.sh; icloud_guard; guest '…'` from bash (not zsh:
  `icloud_guard` uses `BASH_SOURCE`).
- 080 now depends on this (its W2: reading `store.bbolt` while live, for
  the four-state consistency tool). So beyond the docs fix, record which
  way of reading a live store is sound. 080 recommends a writer RPC; this
  issue only has to measure the copy option, not build the RPC.

**Read first:** `gokopiafp/cmd/kvdump/main.go` (open at ~line 34, 3 s
`Timeout`); `prompts/design.md` §5 "Lock discipline" (~line 516);
`prompts/runbook.md` §4 (~line 1061); `prompts/120-…md` ~line 649 (the
step to update); `tools/vm/lib.sh` (`guest`, `GUEST_STOP_WRITER`,
`GUEST_QUIT_APP`); 080's "Plan" W2.

**Steps on the guest:**
1. `make vm-health` healthy, KopiaTest mounted (`make vm-fixture` if
   not). Note the domain ID (`ls "$C/domains"`) and the lock holder (`lsof
   -p $(pgrep -x KopiaWriter) | grep bbolt`).
2. Task 2–3 below against the live r/w KopiaTest store: `time kvdump
   -store …/store/store.bbolt -meta`. Expect exit 1 after ~3 s with
   bbolt's `timeout`. While it waits, read a file in the mount (`perl -e
   'alarm 60; exec @ARGV' cat …/README.txt`) and check writer-stderr.log
   for anything lock-related.
3. Same against a read-only domain, whose store the Provider holds: mount
   a pinned snapshot of KopiaTest's source, or attach a r/o domain if
   easier, and repeat. (One source can't carry two domains today, 142
   item 3, so this may mean replacing the r/w domain; `make vm-fixture`
   restores it.)
4. Control: a store nobody holds. Stopping the writer doesn't free it for
   long (a connected Provider makes launchd restart KopiaWriter at once,
   prompts/130), so use a copy: `cp store.bbolt /tmp/s.bbolt` and read
   that. Also test the copy's soundness while writes are in flight: run a
   loop of writes in the mount (as `tools/vm/e2e.sh` write-accept does),
   copy repeatedly, and open each copy with kvdump. Record whether any copy
   fails bbolt's checks or reads garbage. bbolt's meta pages are
   double-buffered with checksums, so a torn copy should fall back to the
   older meta, but measure it.
5. Docs (Task 5): one statement in design.md §5 and runbook §4, naming
   the right holder (KopiaWriter for r/w, Provider for r/o), the right
   path, and whether "copy it, then kvdump the copy" is sound.
6. Task 6 (120's pointer), then record results in Notes with date and OS
   (guest macOS 27.2, 26B123 on 2026-11-09), and a line in 080's W2.

**Rules:** never `find` the mount; every mount access under the perl
`alarm`; never `kill` the Provider; nothing on the host's domains.
Restore with `make vm-fixture` when done.

**Acceptance:** "Acceptance criteria" below, plus the copy-soundness
result recorded for 080.

## Goal

Settle, by running it, what `gokopiafp/cmd/kvdump` does when pointed at the
`store.bbolt` of a domain whose extension is running. Then make `design.md`
and `runbook.md` describe that one behaviour in matching words.

## Context

- `design.md` §5 "Lock discipline (store vs. kopia)" (around line 437): the
  extension holds bbolt's OS file lock for the domain's lifetime, "which is
  why external inspection (`kvdump`) can't open a live domain's store".
- `runbook.md` §4 (around line 925): "Inspector: `gokopiafp/cmd/kvdump`
  (read-only; safe against a live domain)."
- Issue 120 (sub-prompt Z, step 2) read these as contradicting each other.
  The user's recollection (2026-11-03) is that they don't: kvdump **blocks**
  trying to take the lock, so it is both "safe" (it can't disturb the live
  store) and "impossible" (it can't read it either).
- Code: `gokopiafp/cmd/kvdump/main.go:34` opens with
  `bolt.Options{ReadOnly: true, Timeout: 3 * time.Second}`. So the expected
  behaviour is that it waits 3 s for the shared lock, then exits with
  `timeout`. It should not hang and should not read anything.
- Background: bolt's read-only open takes a shared `flock`, which the
  extension's exclusive lock blocks. Without `Timeout` it waits forever. A
  memory note from an earlier session records exactly that hang being
  reproduced, and that every new tool opening `store.bbolt` must set a
  timeout.
- Issue 044's history also records "kvdump can't read a live-mounted
  store.bbolt".

## Task

1. Pick a domain that is mounted and running (prefer a `KopiaTest` domain,
   `runbook.md` §3; `debugexercise` only with the user's okay). Confirm the
   Provider is running (`ps aux | grep kopiabrowser`).
2. Run `go run ./cmd/kvdump -store "$CONTAINER/domains/<id>/store.bbolt" -meta`
   under `time`. Record the exit status, the error text and the elapsed time.
   Expect about 3 s and a timeout error.
3. While it waits, check that the live domain is unaffected: Finder browsing
   and reads keep working, and nothing in the extension log reports lock
   contention.
4. Control: run the same command against the store of a domain that is
   disconnected (or a copy of a store file), and confirm it reads normally.
5. Update both docs to one statement, e.g. "kvdump is read-only and cannot
   read a live domain's store: it waits 3 s for bbolt's file lock and exits
   with a timeout. To inspect a live store, disconnect the domain first, or
   copy `store.bbolt` and point kvdump at the copy." Check that copying the
   file of a live store gives a usable (if possibly slightly stale) snapshot
   before recommending it.
6. Update issue 120's sub-prompt Z step 2 with the result.

## Acceptance criteria

- The observed behaviour (exit status, error, elapsed time, effect on the
  live domain) is recorded in Notes with the date and the OS version.
- `design.md` §5 and `runbook.md` §4 say the same thing, and match what was
  observed.
- 120 sub-prompt Z points at the result.

## Notes

- Filed 2026-11-03 from the review of 120. The docs probably agree in
  substance ("safe" = can't hurt it, "can't open" = can't read it); this
  issue confirms that by running it and fixes the wording so the next
  reader doesn't see a contradiction.
- Never `find` under `~/Library/CloudStorage`. Never `kill` the Provider.
