# `fileproviderd` reconciliation on `KopiaBrowser-verify` isn't converging

Status: **unresolved, actively running, ~16+ hours in as of 2026-08-05 ~17:00**.
Written because we've been watching this settle "soon" for hours without it
actually happening, which means our model of what's going on is incomplete —
this doc is the honest state of that model plus what to check next, not a
fix.

## Summary

An ungraceful Provider restart triggered a full-domain reconciliation on
`KopiaBrowser-verify` sometime before 2026-08-05 00:43. `graceful-restart-path.md`
documents this exact failure mode and says it self-resolves — the one
precedent we have (2026-07-30/31) took ~11 hours and settled cleanly: entry
count monotonically decreased, then went flat, and CPU dropped to genuinely
0%. **This incident does not match that pattern.** The entry count grew
partway through instead of only decreasing, and CPU has never sustained a
true idle reading — it oscillates continuously (roughly 0–120% on
`fileproviderd`) for hours with no clear downward trend. Either this is the
same phenomenon at a larger scale and just needs more time, or something
about this incident is genuinely different and we don't yet know what.

**A user edit made during this window has not reached the extension** (no
`item.modify` activity in the Go-side stats log since the storm began) and
is presumably still sitting wherever the user made it, not yet delivered to
FileProvider at all. This constrains what recovery options are safe — see
Mitigations.

## Timeline

| Time (2026-08-05 unless noted) | Event |
|---|---|
| before 00:43 | Something kills the then-running `Provider.appex` process ungracefully (cause unknown — see Open question 1) |
| 00:43:03–01:05:58 | `fileproviderd` schedules and runs a `stream-reset` for `KopiaBrowser-verify` (`com.apple.fileproviderd.stream-reset`, registration count:342) |
| 06:05:19–06:05:26 | A *new* `Provider.appex` process starts (PID 34437, from `make test-swift-app`'s `xcodebuild test` rebuilding the project) — coincides with a fresh entry in the domain's `+ database history` |
| 06:23 | First full `fileproviderctl dump`: reconciliation = **1,790,468 entries** |
| 07:21 | 1,790,335 (essentially flat) |
| 07:48 | 1,790,335 (flat) |
| 08:10 | 1,790,335 (flat — 3rd reading) |
| 08:31 | **1,794,218** (+3,883 — reversed direction) |
| 08:53 | **1,797,510** (+3,292 more) — stopped full dumps here (see below) |
| 08:53–09:46 | Discovered a single `fileproviderctl dump` takes **3+ minutes** and produces **~1.2 GB** against this domain; switched to cheap `ps`-based CPU polling instead of repeating that |
| 09:46–16:56 | `fileproviderd` CPU oscillates continuously: samples ranging ~0%–120%, no sustained idle. One brief dip to 8.5% (11:56) and one to 17.8%/30.0% (11:46, 16:21) — never held for the 3 consecutive checks our monitor required |
| 16:56 | Confirmed PID 34437 has been running **continuously since 06:05:26** (10h51m elapsed at check time), no further relaunches; `fileproviderd` (PID 29562) also never restarted throughout |
| ongoing | User reports an edit made during this window never got snapshotted — Go-side stats log shows zero `item.modify`/`item.create` activity since ~06:11:35 |

## What we've confirmed (not the cause)

- **Not read-only mode.** `DomainConfig.readOnly = false` for this domain.
- **Not repeated Provider relaunches.** The current process (PID 34437) has
  run continuously since 06:05:26 with no restarts; the growth observed at
  08:31–08:53 happened *within* that single process's lifetime, not across a
  relaunch boundary.
- **Not `fileproviderd` itself restarting.** Same PID (29562) throughout.
- **Not a flood of fresh errors.** The ~402K `error:` lines glimpsed in one
  dump were almost entirely stale, months-old per-item error history
  (timestamps like `-980h40min`), not new failures from this incident.
- **Our monitoring was adding real load** (confirmed: a single dump takes
  3+ min / ~1.2 GB) but the entry-count *growth* was already observed
  (08:31, 08:53) using the same dump mechanism the original incident's
  writeup used successfully without apparent issue — so our polling cadence
  probably wasn't the primary cause of non-convergence, though it wasn't
  free either. Switched to CPU-only polling once this was noticed.

## Open questions (the actual gap in understanding)

1. **What caused the original ungraceful kill before 00:43?** Nothing in
   this session's traceable command history targeted `Provider.appex`
   directly around that time (the surrounding activity was `pkill -f
   "xcodebuild test"` / `pkill -f "Agents/xctest"` from diagnosing the
   `CredentialStoreTests` hang, hours earlier and hours later respectively —
   see `open-work.md` issue 5). Could be: an unrelated system event (sleep/
   wake, the console sign-in itself terminating processes tied to the prior
   session), or something not yet identified. **Not resolved.**

2. **Why did the entry count grow (1,790,335 → 1,797,510) instead of only
   shrinking?** `graceful-restart-path.md`'s own incident write-up already
   cautions the count is "steady-state domain size... not a
   remaining-work counter" — but that incident's count only ever *decreased*
   before flattening. Growth mid-storm is new behavior we don't have a
   documented explanation for. Candidates, untested:
   - Normal discovery: the walk finds legitimately new/changed content as it
     proceeds (real user activity, or Spotlight/other indexing racing it)
     and the "entries" figure just reflects a bigger accurate picture, not
     regression.
   - Our extension is failing or timing out on some subset of enumeration
     calls, causing `fileproviderd` to requeue them — would show up as
     `dir.enumerate`/`item.get` failures in the Go-side stats/error log
     during the 08:xx window, **which we have not checked**. (We checked
     `snapshot`/`conflict`/`reconcile`/`store` events, not enumeration
     errors specifically.)
   - Interaction with the Spotlight indexer running concurrently on the same
     domain (`pending-indexable-count` was independently climbing too —
     52,801 at 06:23 → 397,435 by 08:53). Unclear if these two subsystems'
     work queues feed each other or are just correlated by both reflecting
     "how much of the domain has been touched so far."

3. **Why does `fileproviderd` CPU oscillate for hours instead of trending
   down?** Could be genuinely bursty progress (batch processing with idle
   gaps between batches — consistent with what we observed), or contention
   with something else on the same core budget, or network-bound work
   against the Storj backend (this domain's repo is remote, not local
   filesystem — per-item network round trips at ~1.79M items would produce
   exactly this kind of slow, bursty-looking progress even with zero bugs
   anywhere). **Not distinguished from each other yet.**

4. **Undocumented risk candidate: does `xcodebuild test`/`make
   test-swift-app` implicitly relaunch a live production `Provider.appex`
   via Xcode installing a fresh build to DerivedData — outside the app's own
   graceful `disconnect`/`reconnect` path?** The 06:05:19 database-history
   entry lines up exactly with when `make test-swift-app` actually executed.
   `graceful-restart-path.md` only analyzed two restart mechanisms: manual
   `kill <pid>` (bad) and the app's explicit `reloadExtension` call (good).
   It never considered a third path — Xcode swapping the installed bundle
   out from under a live `fileproviderd`-managed process as a side effect of
   running *any* test target, whether or not that test target itself
   touches the real domain. If `fileproviderd` notices the bundle change and
   relaunches Provider on its own initiative, that relaunch's gracefulness
   has never been characterized. **This is the single most actionable new
   hypothesis from this incident** — worth its own investigation
   independent of whether it explains the current storm, since it would mean
   *any* `make test-swift`/`test-swift-app` run on a machine with a live
   production domain carries the same risk as a manual `kill`, silently.

   **Partial confirmation (2026-08-06), incidental to unrelated work
   (`kopia-repo-backed-index.md`'s live verification):** a plain
   `xcodebuild -scheme KopiaBrowser build` targeting the same DerivedData
   path `KopiaBrowser-verify`'s registered `Provider.appex` runs from **did**
   cause `fileproviderd` to relaunch `Provider` on its own initiative
   (`extension init for domain BEF7A451-...` appeared ~14s after the build's
   `RegisterWithLaunchServices` step, with no preceding `reloadExtension`
   log line — i.e., not our own disconnect/reconnect call). This confirms
   the hypothesis's first half: yes, an ordinary rebuild alone (not even a
   test run) can trigger this, silently, with no explicit restart action
   taken. The second half — *characterizing gracefulness* — got a
   reassuring but single data point: `fileproviderctl dump` showed
   `+ stream reset: no` and the reconciliation count unchanged (1067 entries
   before and after) across that relaunch, i.e. this one instance behaved
   gracefully, not like the `kill`-triggered incidents. **Not enough to
   downgrade this from "risk candidate" to "confirmed safe"** — one clean
   instance on an already-idle domain doesn't rule out worse behavior under
   different timing or load; the diagnostic step below (deliberately
   reproducing this on an otherwise-healthy domain, multiple times, watching
   for the same clean pattern) is still the right way to actually close this
   out.

## Suggested diagnostic steps, cheapest first

1. ~~Check Go-side stats log for `dir.enumerate`/`item.get` errors in the
   08:00–09:00 window~~ **Done (2026-08-05 ~17:00).** Zero error/fail/retry
   lines in that window. But real throughput: **2,505 store drain batches
   totaling 19,457 batched writes** in that single hour — the extension was
   actively and successfully processing enumeration-driven `Register()`
   calls at meaningful scale the whole time, not stuck or erroring. This
   weakens the "our extension is failing" hypothesis and supports "genuine
   slow progress on a very large domain, likely network-bound against the
   remote (Storj) backend" instead. Also reconfirmed over the *full* log:
   the most recent `snapshot`/`conflict` event of any kind is **2026-08-03
   20:59:51** — zero snapshot activity across the entire incident (00:43
   Aug 5 through at least 17:00 Aug 5), consistent with the user's edit
   still not having reached `item.modify` at all.
2. ~~Check `fileproviderctl evaluate`~~ **Done (2026-08-05 ~17:15) — wrong
   tool.** `evaluate <item>` is per-item (Finder action/decoration checks on
   one path), not a domain-wide summary; it's not the "lighter-weight
   dump" this doc originally guessed it was. The actual lighter-weight
   option, untried: `fileproviderctl dump -l/--limit-dump-size`, which
   might cap the ~1.2 GB/3-minute cost of a full dump. Worth trying if this
   incident recurs.
3. **Correlate `fileproviderd` CPU bursts against network activity** (e.g.
   `nettop` filtered to `fileproviderd`, or check for Storj/HTTPS connections
   during a high-CPU window) to test the network-bound-reconciliation
   hypothesis directly.
4. **Reproduce the Xcode-relaunch hypothesis deliberately, off this
   incident**: on a *healthy*, non-reconciling domain, run `make
   test-swift`/`test-swift-app` and watch `fileproviderctl dump`'s
   `+ database history` and `+ stream reset` fields immediately before/after,
   independent of whatever else is happening on `KopiaBrowser-verify` right
   now. This isolates whether the hypothesis in Open question 4 is real at
   all, without needing the current storm to resolve first.
5. **Once (1) is done**: if no enumeration errors turn up, the growth is
   more likely benign (real content discovery) and the honest answer is
   "this is a bigger version of the documented incident and needs more
   wall-clock time, possibly proportionally more than the 11-hour precedent
   given it's ~17x the entry count and apparently network-bound." If errors
   *do* turn up, that's a concrete bug to fix, not a waiting game.

## Mitigations considered

- **Keep waiting (current approach).** Zero risk, unknown ETA. Given the
  scale (~17x the documented precedent) and non-monotonic behavior, "just
  wait" no longer comes with the same confidence the original incident's
  writeup earned — we don't actually know this converges on its own anymore,
  we're assuming it based on a precedent that doesn't fully match.
- **Graceful reload now anyway.** Previously deferred (user decision,
  earlier in this incident) specifically because the graceful
  disconnect/reconnect mechanism was only ever verified against a domain
  that was *not* already mid-reconciliation. Still unverified territory.
- **Remove and re-add the domain (runbook §6).** Explicitly a last resort:
  runbook confirms this never touches the kopia repository itself, but it
  **does** discard anything not yet snapshotted — and there is a real,
  currently-unsnapshotted user edit in play (see Summary). Do not do this
  without first confirming that edit is either safely recoverable from its
  original source outside the mount, or already durable in the delta area
  somehow (which we currently can't check without opening the live
  `store.bbolt`, which we can't do while the domain is live — see design.md
  §5.2's lock-discipline note).
- **Escalate outside this project's own tooling** (Console.app / Apple
  diagnostics, or a Feedback Assistant report per the pattern in the forum
  thread cited in `fetchPartialContents.md`, if this turns out to be a
  `fileproviderd` behavior issue rather than something in our extension).
