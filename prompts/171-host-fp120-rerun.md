---
id: 171
title: "Rerun fp120 on the host against the fixed build"
status: backlog
priority: medium
type: test
created: 2026-11-12
updated: 2026-11-12
tags: [fp120, host, verify, 164]
related: [120, 151, 164]
---

## Goal

One fp120 run on the host with the current Release, to confirm the guest
result (0 MISMATCH) holds on the real machine.

## Context

The only host run was 164's Z run on `debugexercise` (2026-11-10), before
the 164 fixes; it found the MISMATCHes fixed since (158, 159, decision 22).
Every later fp120 run was on the guest. Host Release c28b6ef0 (deployed
2026-11-11) has all fixes.

## Task

1. With the user's go-ahead, run `tools/fp120-scenario.sh` in a r/w host
   domain (as Z did: a scratch folder under `debugexercise`), then fpaudit.
2. Record agree / known-limit / MISMATCH and pending counts here; file any
   MISMATCH.
3. Note the scenario folder and snapshots it leaves, for cleanup (see 174).
