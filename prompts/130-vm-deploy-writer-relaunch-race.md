---
id: 130
title: "tools/vm/deploy.sh can leave the guest KopiaWriter running the previous build"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-08
tags: [vm, tooling, writer, deploy]
related: [123, 124, 050]
---

## Status (2026-11-08): done (reviewed and accepted by the user)

Merged to main. The three choices in "Work so far" stand as written.

## What happened

050's VM control run (2026-11-07) deployed the pre-fix build, but the
writer kept running the fixed one: the record it wrote had
`contentVersion`, a field only the fix knows. `strings` on the deployed
framework showed the old code, because it reads the file on disk, not
what the process mapped.

## Cause

`deploy.sh` stops KopiaWriter (`pkill -TERM`, wait) *before* the rsync.
A guest Provider was still connected, so launchd relaunched the writer
right away (00:56:21), loading the framework that was still in place.
rsync then renamed the new file over it.

## Fix

Stop the writer *after* the rsync (and after the lsregister step), or
both before and after. Then print the running writer's start time and
check it is later than the deploy. Also consider checking the Go archive
revision in `writer-stderr.log` (`go archive revision …`) on the next
connection, which `health-check.sh` could report.

`tools/quit-app.sh` on the host has the same order, but `make app` /
`make release` refuse to run while a Provider is alive, so nothing can
relaunch the writer there. Check that's still true.

## Acceptance

Deploy twice with different builds while a guest Provider stays
connected; the writer's start time is after each rsync, and its Go
revision matches the build.

## Work so far (2026-11-07)

Branch `130-vm-deploy-writer-relaunch-race`. VM results below.

### What changed

- `tools/vm/deploy.sh` stops KopiaWriter twice: before the rsync (flushes
  pending edits while the old build is in place) and again after the
  rsync and lsregister. It records the guest's clock right after the
  rsync. At the end it runs the new writer check with that time and the
  build's revision, and fails the deploy if the check fails.
- `tools/vm/guest-writer-check.sh` (new, runs on the guest like
  `guest-icloud-check.sh`). If no writer runs, it passes: the next one
  launchd starts loads the deployed files. Otherwise it checks:
  - start time (now minus `ps -o etime`) is not before `--since`;
  - the inodes `lsof` shows for the writer's executable and for
    `KopiaExtension.framework/Versions/A/KopiaExtension` equal the
    deployed files' inodes. rsync renames a new file over the old one, so
    a writer started earlier still maps the old inode. This is the direct
    test; `strings` on the file can't show it;
  - the last `go archive revision` line in `writer-stderr.log` is from
    this writer's start and equals `--go-rev`.
- `tools/vm/lib.sh`: `GUEST_STOP_WRITER` (the stop-and-wait snippet, now
  shared) and `writer_check`.
- `tools/vm/health-check.sh` runs the writer check (inodes and Go
  revision against the deployed revision). A stale writer makes it
  unhealthy.
- `tools/vm/build.sh` stamps the Go archive with the revision
  (`-ldflags '-X main.revision=$REV'`, as `make release` does). Before,
  a Debug build logged `go archive revision dev`, so the log couldn't
  name the build. make's mtime rule can't see a flag change, so
  `build/libkopiafp.rev` records the revision and the archive's mtime,
  and the archive is rebuilt when either differs. That means one Go
  relink per new revision.
- README (`tools/vm/README.md`) and runbook §0.1 note the order.

Checked: `bash -n` on every changed script (no shellcheck installed).
The check script's parsing (etime, `lsof -F`, log line) was tried
read-only on the host's writer through a scratch copy pointed at
`dist/export`: pass case exit 0, a later `--since` and a wrong `--go-rev`
both fail with exit 1.

### `tools/quit-app.sh` on the host

Still true: `quit-app` is a prerequisite of `app`, `release`,
`test-swift`, `test-swift-cover` and `test-swift-app`, and it exits 1
while any `Provider.appex` runs (unless `FORCE=1`). Only Providers
connect to the writer (`WriterClient`); the UI app only registers it with
SMAppService. So with no Provider nothing can relaunch the writer at that
moment. Left unchanged. Two gaps remain, both outside the normal path:

- `FORCE=1` with a Provider alive has the same race as the VM had.
- A Provider can start during the build (minutes long), e.g. if
  fileproviderd relaunches an idle Provider of a mounted domain. Building
  with a domain mounted is already against the deployment rules.

Also, `make app` builds `app/build/Debug`, while the host's writer runs
from whichever app registered the launch agent (today `dist/export`).
The race only matters when the build replaces that app.

## VM results (2026-11-07, guest goldenmac, macOS 27.2)

Acceptance met. Times are guest time (PST).

- **Before:** `make vm-health` on the guest as found. Writer pid 30626
  (started 03:53:28) mapped other inodes than the deployed executable
  and framework, and logged Go revision `d04949508687`. The deployed
  Info.plist said `103ec63f9de6-dirty`. So the guest was already running
  a stale writer, and the new check caught it. `d04949508687` is the
  host's release revision. Most likely that earlier VM build linked a
  release-stamped `build/libkopiafp.a` (one archive, shared). build.sh's
  stamp file now forces a rebuild in that case.
- **Setup:** `make vm-fixture` (fresh r/w KopiaTest). A guest loop wrote
  `probe130-{0..4}.txt` into the mount once a second, so the Provider
  kept calling the writer through both deploys.
- **Deploy A** (`make vm-deploy`, 946c13355f9e). rsync done 04:31:57.
  Writer 32703 started 04:32:00, mapped the deployed inodes, Go revision
  `946c13355f9e (matches)`. Exit 0.
- **Found during A:** the stop's wait loop waited until no KopiaWriter
  ran, so a relaunched one kept it going for the full 120 s. Fixed in
  36aef417: wait for the signalled pids only. After that each stop took
  a second or two.
- **Deploy B** (`make vm-deploy`, 36aef4174cf9). The race happened and
  was handled. The first stop ended 32703. launchd relaunched 33400 at
  04:34:39, before the rsync, and it logged the old Go revision
  `946c13355f9e`. The second stop ended 33400. The deploy's check found
  no writer yet (passes). `make vm-health` right after: writer 33509,
  started 04:34:50 (after the 04:34:43 registration), deployed inodes,
  Go revision `36aef4174cf9 (matches)`. The unified log's
  `KopiaWriter started pid … rev …` lines agree for all four writers.
- **Negative control:** on the guest, `cp -p` the deployed framework
  binary and `mv` it back (same bytes, new inode 4584489). `make
  vm-health`: `FAIL: maps inode 4583999 … not the deployed 4584489`,
  VERDICT unhealthy. `NOBUILD=1 make vm-deploy` stopped writers 33509
  and 33907 and cleared it.
- **Host:** build.sh's before/after showed the same live Provider (pid
  87610, `dist/export`) and registration in both deploys, no warnings.
- **Left:** loop stopped and removed, `make vm-fixture`, `make vm-health`
  healthy (writer 34290, deployed inodes, Go revision `36aef4174cf9`).
