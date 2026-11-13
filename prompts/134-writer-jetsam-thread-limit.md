---
id: 134
title: "KopiaWriter runs under launchd's jetsam thread limit of 32, untested past ~27 threads"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-13
tags: [writer, launchd, jetsam, concurrency]
related: [124, 128, 129]
---

## Problem

124 B4: `launchctl print` shows `jetsam thread limit = 32` for the writer.
One process now serves every r/w domain (and every domain once 129
lands). The VM benchmark reached 27 writer threads with 16 parallel
downloads in one domain and didn't crash. Several domains downloading
and committing at once could pass 32; what happens then (jetsam kill,
which fileproviderd would see as every session's process dying) is
untested.

## Task

1. Find out what the limit does when exceeded (kill vs. refuse).
2. Reproduce on the VM: parallel downloads in all four R124 subdomains
   plus commits, and count threads (`ps -M`).
3. If it's reachable: raise or lift it in the launch agent plist if
   launchd allows that for an agent, or cap concurrency in the writer
   (Go's thread use, the XPC queue's width).

## Acceptance

A VM run with all domains busy stays under the limit or survives it, with
the measured peak recorded here.

## Update 2026-11-13: exceeding the limit does nothing (macOS 27.2 guest)

1. Probe: a launch agent with the writer's properties (`ProcessType
   Interactive`, so jetsamproperties category `daemon`, `jetsam thread
   limit = 32` in `launchctl print`) locked one Go goroutine per OS thread,
   one every 0.3 s, to 66 threads. Not killed, no thread creation refused,
   nothing from launchd or the kernel in the unified log, no diagnostic
   report.
2. Real writer under load: `tools/vm/threads134.sh` (new) after
   `race124.sh setup`, unshaped. 8 x 32 MB files downloaded at once in each
   of the four R124 subdomains (32 parallel Download Nows, all served by
   the writer), with `race124 mutate -rounds 3 -gap 10s` committing in all
   four at the same time. Writer threads: 18 at rest, **peak 115** (22
   samples at 115). Same pid before and after, launchd `last exit code = 0`,
   no thread-limit event. `race124 analyze`: lost=0, never-committed=0
   (after the debounce). Each subdomain ~15 MB/s.
3. What did fire, both non-fatal ("Action taken: none"): a kernel CPU-wakeups
   report (245 wakes/s, limit 45000 per 300 s) and a spindump "disk writes"
   diag report (2 GB of file-backed writes in 24 h; the prefetch cache
   writes will cross that routinely). Diagnostic noise, not a kill.

So on macOS 27.2 the jetsam thread limit isn't enforced on a macOS launch
agent: the writer went 3.6x past it with no effect. Nothing to change in
the plist or the writer. Re-check if a future macOS starts enforcing it
(rerun `threads134.sh`; a kill would show as a new writer pid).

Closed 2026-11-13: no change needed.
