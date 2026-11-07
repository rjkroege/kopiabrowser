---
id: 134
title: "KopiaWriter runs under launchd's jetsam thread limit of 32, untested past ~27 threads"
status: backlog
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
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
