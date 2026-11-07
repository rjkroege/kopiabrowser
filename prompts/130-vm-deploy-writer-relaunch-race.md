---
id: 130
title: "tools/vm/deploy.sh can leave the guest KopiaWriter running the previous build"
status: open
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
