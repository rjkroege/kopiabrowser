---
id: 058
title: "fileproviderd permanently retries update-item on synthetic .metadata_never_index sentinels, itemNotFound"
status: done
priority: medium
type: bug
created: 2026-08-25
updated: 2026-11-12
tags: [fileproviderd, spotlight, reconciliation, indexing]
---

## Goal

Explain and fix (or document as an accepted external limitation) why
`fileproviderd` permanently retries an `update-item` request against every
synthetic `.metadata_never_index` sentinel child (both under live `.git`
directories and under `.snapshots/…`) with `itemNotFound`, backing off but
never resolving, growing in count over time.

## Context

The `.metadata_never_index` sentinel is a synthetic, zero-byte file our
enumerator injects as a child of every `.git` directory (live and
historical) and of `.snapshots` itself, per
[[049-snapshots-spotlight-mitigation-cheap-tactics]] and its generalization
in [[053-eisdir-contentpath-retry-storm]] (`gokopiafp/session/snapshots.go`'s
`neverIndexSentinelItemFor`/`isNeverIndexSentinelID`, `ops.go`'s
`opDirEnumerate`/`opItemGet` handling). `item.get` on the sentinel's ID
succeeds today (`ops.go:379-384` intercepts it before the normal store
lookup and returns a synthetic `Item` — confirmed by reading the code, this
issue is not that path).

This exact symptom was first spotted, unexplained, on 2026-08-06 — see
[[005-dir-enumerate-cache]]'s Notes: *"a persistent `.snapshots` item on
`KopiaBrowser-verify` stuck retrying `update-item` with FP -1005 'The file
doesn't exist', throttled ~every 30 min and climbing. Worth its own
investigation sometime."* That "sometime" never happened and it never got
its own numbered issue — this file is that issue, filed after a live
recheck (2026-08-25, prompted by a "why is fileproviderd working so hard"
check, `prompts/always.md`) found it not only still present but
**worse in scope**: 40-41 distinct throttled entries in two dumps taken ~6
minutes apart on `org.liqui.kopiabrowser.provider` (one `snap:`-rooted,
the rest keyed by plain item IDs like `i52189/.metadata_never_index`,
`i46832/.metadata_never_index` — i.e. spread across many live `.git`
directories, consistent with 053's generalization multiplying the original
single-`.snapshots`-instance case by however many `.git` dirs the domain
has), backoffs already stretched to 15-20+ minutes (retry `count` 9-10).

Sample error line (from a live `fileproviderctl dump`):
```
i:docID(4456532) update-item: 🛑 last:'...' next:'...(32s137ms)' count:5
  error:'NSError: libfssync.FileTreeError<__C.FPItem> 0
  "itemNotFound(i52189/.metadata_never_index, at: nil, originalError:
  Optional(Error Domain=NSFileProviderErrorDomain Code=-1005
  "The file doesn't exist."" ...))"'
```

`update-item` is not one of our FFI ops (`kfp_call`'s ~15 ops per
`design.md` §3-Q2) — it is `fileproviderd`'s own internal action name, so
this itemNotFound is happening in the daemon's own tracking-DB/materialize
path, not inside `gokopiafp` or `Extension.swift`. Plausible mechanism,
untested: this looks like Spotlight/mdworker (or fileproviderd on its
behalf) trying to write back an indexing-exclusion attribute or otherwise
materialize the sentinel to confirm its emptiness, and finding no real
on-disk placeholder backing it once it tries — consistent with 049's own
flagged doubt that `.metadata_never_index` is reliably honored on recent
macOS (**this project's deployment target is macOS 26 "Tahoe," newer than
the "no longer obeyed on Sequoia" reports 049 already found**). If so, the
sentinel isn't just ineffective (049's original worry) but actively
counterproductive: it manufactures a permanently-unresolvable per-`.git`-dir
retry queue entry that didn't exist before 053 generalized it.

Contributing but not sole cause of `fileproviderd`'s current CPU load: this
retry queue (40-ish entries, each backed off 15-30+ min) cannot by itself
explain the sustained ~100%-duty-cycle database-thread activity observed
the same day — see [[006-item-get-dominates-storm-call-volume]]'s and
[[019-fileproviderd-runs-forever]]'s 2026-08-25 notes for the dominant
cause (a still-unfixed item.get-dominated reconciliation replay). This
issue is about the smaller, distinct, indefinitely-growing side queue.

## Task

- Confirm live whether the sentinel is being materialized/read at all by
  `fileproviderd`/Spotlight on this macOS version, and what `update-item`
  is actually trying to do (candidate: attach a Spotlight
  never-index-eligible marker; candidate: a generic per-item metadata sync
  fileproviderd does for *every* newly-enumerated item, sentinel or not —
  check whether ordinary real files also generate `update-item` calls that
  simply succeed, to isolate what's special about the synthetic ones).
- If the sentinel is confirmed inert or counterproductive on this OS
  version (per 049's own stated bar — verify, don't assume from
  documentation): stop emitting it (revert the `.git`-scoped generalization
  from 053, and/or the original `.snapshots` instance from 049) rather than
  leave a dead, retry-generating placeholder in place.
- If some other fix keeps the sentinel useful (e.g. giving `item.get` more
  complete metadata, or handling `update-item`'s underlying request some
  other way FileProvider expects), implement and verify the retry stops
  accumulating (`fileproviderctl dump | grep -c '🛑'` under `itemNotFound`
  entries should stop climbing, ideally return to the pre-053 baseline of
  ~1 documented in `prompts/skills-reconciliation-monitoring.md`'s "Known
  permanent floor" section).
- Either way, update `prompts/skills-reconciliation-monitoring.md`'s "Known
  permanent floor" note, since it currently understates this (a single
  long-lived `.snapshots`-only instance) relative to what's actually
  present today (dozens, one per live `.git` directory).

## Acceptance criteria

- [ ] Root mechanism of `update-item`/itemNotFound against the sentinel
      identified (or documented as unresolvable-from-this-side, if it's
      genuinely internal-only `fileproviderd` behavior with no lever on our
      end).
- [ ] Either the sentinel emission is removed (confirmed-inert case) or the
      retry is confirmed to stop growing (fixed case) — verified live via a
      before/after `fileproviderctl dump` throttled-`itemNotFound` count on
      the production domain, not just a fresh test domain (fresh domains
      won't have accumulated the backoff history that makes this visible).
- [ ] `prompts/skills-reconciliation-monitoring.md` updated with the
      corrected baseline.

## Notes

Not urgent/blocking on its own — each entry is throttled and backs off, so
this is background noise rather than a runaway loop. Filed at medium
priority because it has been silently present and apparently growing since
at least 2026-08-06 (three weeks) without ever being tracked as a real
issue, and 053's generalization made it structurally worse (one instance to
potentially hundreds, one per `.git` directory) without anyone checking
whether the underlying tactic still worked on this OS version first — which
049's own Task section explicitly warned against doing.

## Update 2026-11-12

- Cause found and fixed in code: `opItemModify` lacked `opItemGet`'s `isNeverIndexSentinelID` short-circuit and answered not-found — fileproviderd's `update-item` on the sentinel. Fixed by 085 Bug 2 (9fd042e5, also `opItemDelete`); the resulting mtime-0001 modify loop fixed and live-verified by 119 (02994556).
- `.snapshots` instance gone with 054 (b6d154e7); sentinel answered only under a live `.git` since 164 decision 20 (10aa8284).
- Not done: this issue's before/after throttled-`itemNotFound` count on production, and `skills-reconciliation-monitoring.md`'s "Known permanent floor" still describes `.snapshots`.
- Resolution (2026-11-12, user): done without the production before/after count (the August baseline predates three code changes). `skills-reconciliation-monitoring.md` "Known permanent floor" updated: both old floor causes marked fixed; a lasting 🛑 on either is now a regression.
