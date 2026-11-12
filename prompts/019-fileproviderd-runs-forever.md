---
id: 019
title: "fileproviderd reconciliation on KopiaBrowser-verify isn't converging"
status: done
priority: medium
type: bug
created: 2026-08-05
updated: 2026-11-12
tags: [fileproviderd, reconciliation, investigation]
---

## Goal

Understand why an ungraceful Provider restart's resulting full-domain
reconciliation sometimes fails to converge in a bounded, predictable time —
the honest state of an incomplete model, not a fix.

## Context

An ungraceful Provider restart triggered a full-domain reconciliation on
`KopiaBrowser-verify` before 2026-08-05 00:43. [[025-graceful-restart-path]]
documents this failure mode and says it self-resolves — the one precedent
(2026-07-30/31) took ~11 hours and settled cleanly (entry count
monotonically decreased, then flat, CPU dropped to 0%). **This 2026-08-05
incident did not match that pattern**: entry count grew partway through
(1,790,335 → 1,797,510) instead of only decreasing, and `fileproviderd` CPU
oscillated continuously (~0–120%) for hours with no clear downward trend.
By 16:56 (16+ hours in) PID 34437 had been running continuously since
06:05:26 with no relaunches — not a restart-loop, genuinely slow progress
against something.

**What was ruled out:** not read-only mode; not repeated Provider
relaunches; not `fileproviderd` itself restarting; not a flood of fresh
errors (the ~402K `error:` lines in one dump were stale, months-old
per-item history); polling overhead was real (a single `fileproviderctl
dump` costs 3+ min / ~1.2 GB against this domain) but the growth was
observed independent of the polling cadence.

## Task

Four open questions, none fully resolved:

1. **What caused the original ungraceful kill before 00:43?** No traceable
   command in this session's history targeted `Provider.appex` directly
   around that time. Could be an unrelated system event, or unidentified.
2. **Why did the entry count grow instead of only shrinking?** Candidates,
   untested at the time: normal discovery of legitimately new/changed
   content; our extension failing/timing out on some enumeration calls
   (would show as `dir.enumerate`/`item.get` failures — later checked, see
   Notes); Spotlight indexing running concurrently and possibly interacting.
3. **Why does `fileproviderd` CPU oscillate for hours instead of trending
   down?** Genuinely bursty batch processing, contention with something
   else, or network-bound work against the remote (Storj) backend — not
   distinguished from each other.
4. **Does `xcodebuild test`/`make test-swift-app` implicitly relaunch a
   live production `Provider.appex`, outside the app's own graceful
   `disconnect`/`reconnect` path?** The 06:05:19 database-history entry
   lined up exactly with `make test-swift-app` executing. **Partial
   confirmation (2026-08-06):** a plain `xcodebuild build` (no test run)
   did cause `fileproviderd` to relaunch `Provider` on its own initiative,
   ~14s after `RegisterWithLaunchServices`, with no preceding
   `reloadExtension` log line. This one instance was graceful (`+ stream
   reset: no`, entry count unchanged) but is a single data point on an
   otherwise-idle domain — see [[009-verify-domain-broken-after-restart]]
   for a second, less clean data point on this same question.

Suggested diagnostic steps, cheapest first (1–2 done, see Notes):

3. Correlate `fileproviderd` CPU bursts against network activity (`nettop`
   filtered to `fileproviderd`, or Storj/HTTPS connection checks).
4. Reproduce the Xcode-relaunch hypothesis deliberately, off-incident: on a
   *healthy* domain, run `make test-swift`/`test-swift-app` and watch
   `fileproviderctl dump`'s `+ database history`/`+ stream reset` fields.

## Acceptance criteria

- Question 1 (original kill cause) identified, or documented as
  unrecoverable (no more evidence available).
- Question 2 resolved via the enumeration-error check (done, see Notes) —
  no further action needed unless it recurs.
- Question 3 distinguished (bursty-batch vs. contention vs. network-bound)
  via a `nettop` correlation the next time a storm happens.
- Question 4 either downgraded to "confirmed safe" (multiple clean
  reproductions on a healthy domain) or upgraded to a documented risk in
  `runbook.md` if a bad reproduction is found.

## Notes

**Diagnostic steps 1–2 done (2026-08-05):** zero enumeration error/fail/retry
lines in the 08:00–09:00 growth window — the extension was actively
processing 2,505 store drain batches / 19,457 batched writes that hour, not
stuck or erroring. This weakens the "our extension is failing" hypothesis
and supports "genuine slow progress on a very large, network-bound domain."
`fileproviderctl evaluate` turned out to be the wrong tool (per-item, not a
domain-wide summary) — `fileproviderctl dump -l/--limit-dump-size` is the
untried lighter-weight option if this recurs.

Mitigations considered at the time: keep waiting (zero risk, unknown ETA,
but no longer a confident "just wait" given the ~17x-larger, non-monotonic
profile vs. the documented precedent); graceful reload mid-storm (untested
territory — the mechanism was only ever verified against a domain *not*
already mid-reconciliation); remove/re-add the domain (last resort — never
touches the repository, but discards anything not yet snapshotted, and
there was a real unsnapshotted user edit in play at the time).

Cross-references: [[005-dir-enumerate-cache]] and
[[006-item-get-dominates-storm-call-volume]] are the concrete fixes/findings
that came out of storms in this same family.
[[009-verify-domain-broken-after-restart]] is a later, related incident on
the same domain.

**Live data point, 2026-08-25** (on `org.liqui.kopiabrowser.provider`, not
`KopiaBrowser-verify` — the production domain, not the throwaway one): this
domain's `fileproviderd` instance has been running continuously since
2026-08-18 11:07 (the app-group `domains/` dir for this domain also dates to
2026-08-18 11:12, so this is the same reconciliation episode, not a fresh
one) — **7 days**, not the ~11-hour documented-precedent duration, still not
settled: `reconciliation (N entries)` climbed 74,993 → 79,910 over a
~6-minute observation window today, `stream reset: no` throughout. This
answers Q3 partially in the "genuinely slow progress against something"
direction, not network-bound: the `…: database` dispatch-queue thread's CPU
is spent in real local SQLite b-tree traversal/pread against
`fileproviderd`'s own tracking DB, and the matching `extension-stderr.log`
window shows sustained ~25 `item.get`/sec into our extension the whole time
(see [[006-item-get-dominates-storm-call-volume]]'s same-day update) — i.e.
this is the item.get-dominated storm shape from 006, just running far longer
than any previously-documented instance, on a domain roughly an order of
magnitude larger (~75-80k items) than the ~100k-item precedent runbook.md §0
cites an ~11-hour settle time for. Not yet distinguished whether "far
larger domain + same per-item cost" alone explains a 7-day (vs 11-hour) tail,
or whether something is actively preventing convergence the way it did in
the 2026-08-05 incident above. `nettop` correlation (Q3's suggested next
step) still not done.

## Update 2026-11-12

- Q3 answered by 006's close-out (2026-09-14): `stats lock` p50 0µs vs `stats dispatch` `item.get` gaps up to ~17 min — the slow tail is fileproviderd's own pacing, not our store or the network.
- Q4 confirmed as a real risk: a plain `make app` while Provider ran caused `stream reset: yes` (~380K entries) on 2026-08-15 (045 Notes); guarded by the kopiabrowser-deployment skill since.
- 080 (done) found a ~2.86M-item `FPSpotlightIndexer` queue on production; that Spotlight lead lives in 081 (backlog). Q1 still unknown.
- Resolution (2026-11-12, user): done. Q1 closed as unrecoverable (August logs and the verify domain are gone; likeliest cause is Q4's rebuild-while-running); Q2–Q4 answered above. No more work; a future non-converging storm gets a new issue.
