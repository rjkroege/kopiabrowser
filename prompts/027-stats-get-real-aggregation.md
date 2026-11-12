---
id: 027
title: "stats.get real aggregation (Go-side test introspection)"
status: done
priority: low
type: feature
created: 2026-07-30
updated: 2026-11-12
tags: [stats, testing, go]
---

## Goal

Implement real aggregation behind the `stats.get` FFI op so Swift-side
tests (or any caller) can assert actual fetch counts/bytes in-process,
rather than only via `tools/statsview.sh` log-scraping.

## Context

Split out of [[026-swift-test-coverage-70-percent]]'s §6, deliberately
deferred as its own step rather than bundled into the Swift coverage work,
per the user's request. `runbook.md` §5 documents `stats.get` as a
**placeholder that returns no aggregates today**. None of the P1–P4 Swift
tests in [[026-swift-test-coverage-70-percent]] require this —
`fetchPartialContents`'s own return values (clamped `NSRange`, byte
content) are directly assertable without stats — but a stronger in-process
assertion of *actual* fetch counts/bytes (e.g. the F4 fetchPartialContents
acceptance criterion, "partial fetch only reads aligned ranges, never the
whole file") needs `stats.get` implemented for real first.

## Task

Implement real aggregation in `gokopiafp/stats` behind the existing
`stats.get` op, surfaced through the FFI to Swift. Scope: whatever
aggregate shape lets a test assert call counts/bytes for a given op/source
combination (mirrors the `stats.OpEvent`/`stats.PrefetchEvent` fields
already logged).

## Acceptance criteria

- `stats.get` returns real aggregated counters, not a placeholder.
- At least one Swift-side test uses it to assert an actual fetch
  count/byte total, strengthening a test that today only checks return
  values.

## Notes

No other Go addition was identified as necessary by the
[[026-swift-test-coverage-70-percent]] survey — every other Swift-side test
in that proposal is either pure Swift logic or drives existing,
already-implemented `kfp_call` ops against the existing P0 fixture. This is
its own commit, not gating anything in that issue.

## Update 2026-11-12

- Resolution (user): closed, not needed. Go tests already assert fetch counts/bytes in-process via `stats/statstest` (createsnapshot, session dispatch/putback/reparent tests). Nothing calls `stats.get` (placeholder at `session/session.go:693`); a Swift path would cover only Provider-side r/o sessions now that r/w runs in KopiaWriter (and 129 may remove Go from the appex). An in-app stats view, if ever wanted, is a new feature issue.
