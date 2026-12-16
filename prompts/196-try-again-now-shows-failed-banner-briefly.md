---
id: 196
title: "After \"Try again now\", the app shows \"Failed. Re-trying every 30 minutes...\" for a moment before the commit completes"
status: open
priority: low
type: bug
created: 2026-12-16
updated: 2026-12-16
tags: [191, ui, upload-state]
related: [191]
---

# "Try again now" flashes the Failed banner

## What happens

Host, build 3810, `tools/t191.sh c` (2026-12-16):

| time | upload.state | app row |
|---|---|---|
| 10:46:19 | `stopped` | "Not uploading" + "Try again now" |
| 10:49:15 | `failing` (the old error, since 15:39:51) | "Failed. Re-trying every 30 minutes..." + "Stop trying for now?" |
| 10:49:17 | `ok` | no banner |

For about 2 s, the row says uploads are failing and offers to stop them.
The user has just clicked "Try again now", and the attempt is running.
If that attempt is slow, as it would be on a bad network, the wrong
banner stays up much longer: until the attempt finishes or goes `slow`
(2 min or more).

## Why

`opSnapshotCreate` (session/ops.go) calls `s.clearStop("manual commit …")`
before the attempt. `clearStop` (session/commitretry.go) clears `Stopped`
but keeps the failure record (`Attempts` > 0), then calls
`publishUploadState()`. With stopped cleared and the failure still
recorded, `uploadState()` answers `failing`, which is published. The
attempt's outcome (`commitSucceeded` / `commitFailed`) publishes again
when it ends.

The network-back path (`opNetState`, `clearStop("the network came
back")`) does the same. There the retry it starts is up to `settle`
(60 s) away, so `failing` for that minute is at least accurate.

## Fix options

1. **Hold the publish in the manual case.** `clearStop` takes a
   `publish bool`. `opSnapshotCreate` passes false and lets the
   attempt's outcome publish. Slow, if it happens, is published by the
   watch. Small, and the row stays "Not uploading" for the ~2 s, which
   reads fine.
2. **A "trying" state.** Publish `upload.state trying` when a manual
   attempt starts after a stop or a failure, and show "Uploading..." or
   no banner. More accurate, but it adds a fourth state for the app and
   the tests (`ExtensionTests`, `DomainModelTests`, `upload191-check.sh`).

Recommendation: 1.

## Test

Extend `TestStopEndsSlowAttemptAndHoldsEdits` (session/uploadwatch_test.go):
after "Try again now", the upload.state sequence is `ok` alone, not
`failing,ok`.
