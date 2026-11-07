---
id: 130
title: "tools/vm/deploy.sh can leave the guest KopiaWriter running the previous build"
status: in-progress
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
tags: [vm, tooling, writer, deploy]
related: [123, 124, 050]
---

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

Branch `130-vm-deploy-writer-relaunch-race`. Not yet run on the VM.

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

### Still to verify (VM)

Acceptance as above: two deploys of different builds while a guest
Provider stays connected; each time the writer starts after the rsync,
maps the deployed inodes and logs the build's Go revision.
