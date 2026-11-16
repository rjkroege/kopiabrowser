---
id: 171
title: "Rerun fp120 on the host against the fixed build"
status: backlog
priority: medium
type: test
created: 2026-11-12
updated: 2026-11-16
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

## Update 2026-11-16: deferred until the next host redeploy

User decision: run this after the making import drains and the host is redeployed with current main (the host still runs Release 887b5a25, without 154/167/168/170). Then remount a scratch r/w domain (e.g. debugexercise) and run Task 1 there. Not now: making had about 135k items queued, and every mounted domain is a slice of the shared `/a` source, so the scenario's snapshots would land in that lineage.
