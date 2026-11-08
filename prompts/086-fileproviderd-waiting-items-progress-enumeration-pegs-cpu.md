---
id: 086
title: "fileproviderd pegs a CPU re-enumerating its NSProgress waiting-items tree for domain \"a\" while the pending backlog sits static — not a KopiaBrowser code bug, but provoked by a long-static large waiting set"
status: done
priority: medium
type: bug
created: 2026-09-08
updated: 2026-11-08
tags: [fileproviderd, reconciliation, performance, cpu, nsprogress, wharf]
---

## Closed (2026-11-08)

Was `moot`; closed at the user's request, nothing left to do (see the moot resolution below).

## Goal

Live observation during the ongoing `prompts/080` reconciliation-backlog monitoring
run: `fileproviderd` itself (not `Provider.appex`) is pegged at 100%+ CPU for a
sustained period while `reconciliation_table`'s `is_pending` bucket counts sit
essentially flat. Root-caused via `sample` to a hot loop inside Apple's own
`FileProviderDaemon.framework`, triggered by domain "a" having a large,
long-static "waiting items" set. Filing for awareness/follow-up even though the
loop itself lives in Apple's code, since it may be provoked or preventable by
how KopiaBrowser manages its pending/reconciliation backlog.

## Context

**Discovered live**, 2026-09-08, while bucket `11` (`is_pending=11`, the
"waiting" pending set tracked since `prompts/080`) had been plateaued around
4,237 items for several hours (see the ongoing chart at
https://claude.ai/code/artifact/3c9553f1-adf0-481b-a077-b960def92a0c). User
reported: "fileprovider is still at 100% cpu but the values are now steady."

**Process check** (`ps aux`):
```
rjkroege    718 103.0  7.8 436400576 5229408 ?? R  Sat11AM 6021:39.44 /System/Library/PrivateFrameworks/FileProvider.framework/Support/fileproviderd
rjkroege  63974   0.3  0.7 440066048  456304 ?? Ss  3:01PM   2:00.23 .../Provider.appex/Contents/MacOS/Provider
```
`fileproviderd` (PID 718, the system daemon that hosts *all* FileProvider
extensions) — 103% CPU, ~100 hours of accumulated CPU time since it started
Saturday 11am. KopiaBrowser's own `Provider.appex` — 0.3% CPU, essentially
idle. So the hot loop is not in KopiaBrowser's extension code.

**Log check**: Spotlight indexing churn (`[spotlight] adding N and deleting N
items`, cf. `prompts/081`) was ruled out — only one such batch appeared in a
5-minute log window, not a tight loop.

**`sample 718 2` (2-second CPU sample, 1ms interval) shows the hot thread**:
```
1557 Thread_59106   DispatchQueue_752: org.liqui.kopiabrowser.provider/C{34}5: waiting-items-watching  (serial)
```
This single dispatch queue — explicitly named for KopiaBrowser's domain "a"
(`org.liqui.kopiabrowser.provider/C{34}5`) — consumed **100% of the 2-second
sample window** (1557/1557 samples), split roughly:
- ~980 samples in `AutoreleasePoolPage::releaseUntil` → `-[__NSArrayI_Transfer
  dealloc]` → releasing a large batch of `NSURL` objects (autorelease-pool
  drain of a big enumeration result)
- ~577 samples going deeper into `FileProviderDaemon` internals, bottoming out
  in `-[NSProgress ownedDictionaryKeyEnumerator]` → `-[NSDictionary allKeys]`
  → `-[__NSCFString hasSuffix:]` (filename-suffix matching against dictionary
  keys) — i.e., walking and filtering a dictionary of `NSProgress` **child**
  objects, one per tracked item.

**Interpretation**: `fileproviderd` maintains an `NSProgress` tree with one
child per item in the domain's waiting/pending set, so it can report live
sync-progress. Its "waiting-items-watching" callback for domain "a" is
re-enumerating and filtering that entire dictionary (`allKeys` +
per-key `hasSuffix:` check) every time it fires, then tearing down the
resulting large `NSURL` array. With bucket `11` sitting at ~4,237 items for
hours, this is O(n) work over a ~4,237-entry set, repeated continuously —
consistent with 100%+ sustained CPU on a single core while the underlying
`reconciliation_table` counts don't move (this enumeration path is separate
from the actual create/modify/resolve work that would change those counts).

## Task

- Confirm this is reproducible: next time bucket `11` (or any `is_pending`
  bucket) plateaus for an extended period (hours), re-run `sample <fileproviderd
  pid> 2 -file /tmp/sample.txt` and check whether the same
  `waiting-items-watching` thread for the affected domain again shows ~100%
  occupancy. If so, this is a recurring, not one-off, pattern tied to backlog
  size/duration rather than a specific trigger event.
- Investigate whether this loop is re-triggered by something KopiaBrowser
  controls (e.g., repeated `NSFileProviderManager` progress/state
  notifications, or repeated registration/re-registration of the waiting-item
  set) versus being purely internal `fileproviderd` polling behavior we can't
  influence. Check `Extension.swift` and `gokopiafp/session` for any code path
  that re-signals progress or re-enumerates the working set on a timer.
- If it is influenceable: consider whether shrinking the waiting-item count
  reported to the system (e.g., batching/paginating progress reporting, or not
  holding thousands of items simultaneously "waiting") would reduce the
  `NSProgress` tree size and thus the per-callback enumeration cost.
- If it is *not* influenceable (purely an Apple-side inefficiency triggered by
  any provider with a large static waiting set): this may be worth an Apple
  Feedback report, alongside — or folded into — the strategic discussion in
  `prompts/084-consider-abandoning-fileprovider.md`, since it's another
  instance of framework-level fragility/inefficiency surfacing under load
  rather than a defect in KopiaBrowser's own code.
- Cross-reference with `prompts/080`'s ongoing backlog-size tracking: does CPU
  pegging correlate with bucket `11`'s absolute size, or specifically with how
  *long* it's been static (i.e., a live progress tree that never gets torn
  down and rebuilt fresh)? A domain restart (toggle off/on) would reset
  `fileproviderd`'s in-memory watcher state — worth testing whether that
  clears the CPU pegging without changing `is_pending` counts, which would
  confirm the watcher-state-staleness theory over a size-alone theory.

## Acceptance criteria

- Either a confirmed, actionable code change (in KopiaBrowser) that reduces or
  eliminates the `waiting-items-watching` CPU cost, with `sample` showing the
  thread no longer dominating `fileproviderd`'s CPU time under an equivalent
  backlog; or a documented conclusion that this is purely Apple-framework
  behavior outside KopiaBrowser's control, with an Apple Feedback report filed
  and a note added to `prompts/084`.

## Notes

- This was found as a side effect of the ongoing `prompts/080` reconciliation
  monitoring session, prompted directly by a live user report of sustained
  100% CPU alongside a steady/plateaued chart — not sought out via code
  review.
- `fileproviderd`'s PID (718) had ~100 hours of accumulated CPU time at
  observation time, spanning back to a Saturday 11am start — well before this
  specific plateau began, so the *cumulative* CPU number reflects normal
  multi-domain daemon activity over days, not solely this incident. The
  *live* 103% CPU reading and the `sample` call-stack evidence are what
  isolate this specific waiting-items-enumeration cost.
- The hot dispatch queue name embeds the domain identifier
  (`org.liqui.kopiabrowser.provider/C{34}5`), confirming this is scoped to
  KopiaBrowser's domain "a" specifically, not a cross-domain daemon issue at
  the time of sampling — worth checking whether "Pictures" (the other live
  domain per `project_live_domain_topology.md`) shows the same pattern under
  its own backlog conditions.

## Resolution, 2026-09-14: deprioritized (moot) as external/Apple-side

This issue's Task list still has one genuinely unresolved item —
"investigate whether this loop is re-triggered by something KopiaBrowser
controls" was never directly confirmed or ruled out via a code trace of
`Extension.swift`/`gokopiafp/session` for a timer-driven re-signal. **No
Apple Feedback report has been filed** either, so this issue's own
Acceptance criteria (either a landed fix, or a documented external-cause
conclusion *with* a filed Feedback report) is not technically met — noted
here so this isn't mistaken for a fully-closed investigation.

Closed as a priority call rather than that full bar: this issue's own
title already concluded "not a KopiaBrowser code bug," and today's broader
finding — `fileproviderd`'s own bookkeeping/pacing dominates observed
system load by orders of magnitude over anything in KopiaBrowser's request
path (see [[006-item-get-dominates-storm-call-volume]],
[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]],
[[079-survey-bulk-materialization-performance-levers]]) — is consistent
with and reinforces that read: an `NSProgress`-tree enumeration cost
scoped entirely inside `FileProviderDaemon.framework`'s own code is exactly
the kind of Apple-side inefficiency this session's data says isn't worth
chasing from our side right now. If the CPU pegging becomes disruptive
again (not just observed, but actually blocking something), reopen and
either finish the "is it influenceable" trace or file the Apple Feedback
report at that point.
