---
id: 175
title: "Speculative: replace fileproviderd with something fast (not FSKit)"
status: backlog
priority: low
type: research
created: 2026-11-12
updated: 2026-11-12
tags: [speculative, fileproviderd, performance, architecture]
related: [081, 128, 162]
---

## Goal

Very low priority, speculative. Explore serving KopiaBrowser domains through
something other than fileproviderd, because fileproviderd is the throughput
ceiling. FSKit is out: it is known not to be fast enough either.

## Context (2026-11-12)

- 128: Download Now of small files runs at ~2.5 fetches/s with fileproviderd's
  `fetchContentJobs 8/8` slots full. Our handler averages 234 ms with zero
  queue wait, so ~90% of per-file time is inside fileproviderd.
- 081: ~100k small files took ~4 h 15 min to clear the Spotlight queue, with
  fileproviderd at 100–180% CPU for much of it.
- Earlier storms (019, 025, 088): fileproviderd's reconciliation/stream-reset
  costs run from hours to a day on large domains.

## Task (when picked up)

- List candidate mechanisms (e.g. NFS/SMB loopback server, a userspace
  kernel-extension-free option, other) and rule each in or out on: speed,
  Finder integration lost (badges, Download Now, eviction, Put Back),
  Spotlight behavior, and how much of gokopiafp carries over.
- Do a throwaway prototype only if one candidate clearly beats the 128 numbers on paper.

## Acceptance criteria

A short written comparison with a go / no-go. No implementation here.
