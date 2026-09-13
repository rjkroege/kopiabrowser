---
id: 088
title: "A handful of items are permanently stuck dirty (commit-time \"not found among siblings\") — debounce keeps re-firing forever, producing long chains of manifests with a byte-identical root tree"
status: done
priority: high
type: bug
created: 2026-09-10
updated: 2026-09-13
tags: [snapshot, debounce, store, commit, manifest, wharf]
---

## Goal

The production repo's source `rjkroege@adaskin:/a` (domain "a") has accumulated
a long run of snapshots — at least ~50 consecutive manifest entries spanning
2026-09-08 20:58 through 2026-09-10 05:55 (36+ hours) — whose uploaded root
tree object ID is **byte-for-byte identical** every single time
(`kef8851b9af2560cecb86ca45f7178f1a`), yet the debounce/snapshot machinery
keeps firing and creating a fresh manifest anyway. Root-caused to a small set
of items that are **permanently** dirty: every snapshot attempt picks them up
as modified, uploads them, and then fails to commit them back
("not found among siblings") — so they stay dirty forever, `DirtyCount()`
never reaches zero, and every session reopen (see `prompts/087`'s relaunch
cadence) re-arms the debounce timer for content that in practice never
actually lands in the tree.

## Context

**Discovered live**, 2026-09-10, from a direct user question ("the production
repo has many identical snapshots. why did the debounce logic believe that it
had to make a snapshot when kopia backend confirms no change?").

**`kopia snapshot list rjkroege@adaskin:/a --all --show-identical
--manifest-id`** (read-only query against the live production repo) shows the
pattern directly — same root object ID, different manifest ID and timestamp,
repeated dozens of times:
```
2026-09-08 20:58:13 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:8c79b7eb... files:4968217 dirs:1423506 (hourly-16)
2026-09-09 05:59:17 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:3188ebb5... files:4968217 dirs:1423506 (hourly-15)
2026-09-09 06:59:43 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:463954d4... files:4968217 dirs:1423506 (hourly-14)
  ... (same root ID continues through every hourly/daily snapshot below) ...
2026-09-10 05:42:48 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:6e488e65... files:4968217 dirs:1423506 (latest-10)
2026-09-10 05:44:01 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:99f73f80... files:4968217 dirs:1423506 (latest-9)
2026-09-10 05:45:31 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:c0bb031d... files:4968217 dirs:1423506 (latest-8)
  ... (eight more, ~60-90s apart, same root ID) ...
2026-09-10 05:55:23 EDT kef8851b9af2560cecb86ca45f7178f1a 9.1 TB ... manifest:3652ce6c... files:4968217 dirs:1423506 (latest-1,hourly-1,daily-1,weekly-1,monthly-1,annual-1)
```
Note the `2026-09-10 05:42:48`–`05:55:23` cluster: **10 identical-root
snapshots in 13 minutes**, at roughly the same ~60–90s cadence
`prompts/087` found for `Provider.appex` process relaunches — consistent
with the "Recover a debounce lost to an earlier shutdown" logic (below)
re-arming on every fresh session open.

**`extension-stderr.log` confirms the exact mechanism.** Every snapshot
attempt in this window logs the same four items going in dirty, then
immediately being skipped at commit:
```
2026/09/10 05:52:21 [snapshot] commit skip (not found among siblings): id="i1537395" type="f" parent="i1206933" name="fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11"
2026/09/10 05:52:21 [snapshot] commit skip (not found among siblings): id="i1537412" type="f" parent="i1206933" name="CACHEDIR.TAG"
2026/09/10 05:52:21 [snapshot] commit skip (not found among siblings): id="i3170393" type="f" parent="i1218125" name="CACHEDIR.TAG"
2026/09/10 05:52:21 [snapshot] commit skip (not found among siblings): id="i3178885" type="f" parent="i1218125" name="fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11"

2026/09/10 05:54:26 [snapshot] modified going into upload (trigger=shutdown): id="i1537395" ... dirty=true tombstone=false
2026/09/10 05:54:26 [snapshot] modified going into upload (trigger=shutdown): id="i1537412" ... dirty=true tombstone=false
2026/09/10 05:54:26 [snapshot] modified going into upload (trigger=shutdown): id="i3170393" ... dirty=true tombstone=false
2026/09/10 05:54:26 [snapshot] modified going into upload (trigger=shutdown): id="i3178885" ... dirty=true tombstone=false
2026/09/10 05:54:27 [snapshot] commit skip (not found among siblings): id="i1537395" ...
2026/09/10 05:54:27 [snapshot] commit skip (not found among siblings): id="i1537412" ...
2026/09/10 05:54:27 [snapshot] commit skip (not found among siblings): id="i3170393" ...
2026/09/10 05:54:27 [snapshot] commit skip (not found among siblings): id="i3178885" ...
```
Same four items, every cycle: go in dirty → get uploaded → fail to commit
("not found among siblings") → stay dirty → picked up again next cycle.
**These four items have never once successfully committed.** `grep -c
"commit skip"` over the whole `extension-stderr.log`: 18,912 occurrences.
Per-item counts: `i1537412` and `i1537395` each skipped **2,015 times**,
`i3170393`/`i3178885` each skipped **~1,045 times**; the earliest occurrence
of this exact pattern in the log is **2026-08-12** — this has been going on
for roughly a month, not a one-off. (A long tail of other item IDs appear
2–3 times each, i.e. most stragglers *do* resolve within a cycle or two —
these four are the outliers that never resolve.)

All four stuck items share the same two names —
`CACHEDIR.TAG` and `fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11` — under
two different parent directories (`i1206933`, `i1218125`), strongly
suggesting some kind of cache directory whose contents are being repeatedly
rewritten by whatever's generating them, in a way that keeps racing the
snapshot upload.

**Relevant code, `gokopiafp/session/session.go` (session open path)**:
```go
// Recover a debounce lost to an earlier shutdown: if the store still holds
// un-snapshotted edits, arm the timer so they get captured (design Q7).
if !a.ReadOnly && st.DirtyCount() > 0 {
    s.deb.schedule()
}
```
Every fresh `DomainSession.open()` — i.e. every time the extension process
gets relaunched (`prompts/087`) — checks `DirtyCount()` and, since these four
items are permanently dirty, always re-arms the debounce timer. This is
*correct* behavior for its stated purpose (recovering real un-snapshotted
edits after a crash/restart) — the bug isn't here, it's that `DirtyCount()`
never legitimately reaches zero because of what happens next.

**`gokopiafp/createsnapshot.go`'s `commitSnapshotToStore`** (the post-upload
commit step) resolves each modified record's new position in the
just-uploaded tree by walking its parent chain (`listChildren`, memoized).
When a record's parent-chain walk can't find it among its resolved parent's
children (`errNotInUploadedTree` / "not found among siblings"), the comment
explains why that's a *skip*, not an abort:
```go
// An ancestor directory isn't in this snapshot: rec was created or
// renamed after the overlay was frozen. Leave it dirty for the next
// snapshot instead of aborting the whole commit.
```
This is designed for a **transient** race (a rename/create landing after the
overlay froze) that resolves on the *next* snapshot. For these four items,
it never resolves — every subsequent attempt hits the identical failure,
forever. `CreateSnapshot` (the outer function) has no logic that detects
"this same item has failed the same way N times in a row" — it just retries
unconditionally on the next debounce/shutdown trigger, uploads the exact
same tree content again (since the stuck items' actual bytes never make it
in), and gets the exact same root object ID back from kopia's
content-addressed storage — hence the long chain of identical-root manifests.

## Understand What's Happening

- Resolve `i1206933`/`i1218125` and the two stuck-item names to real
  filesystem paths (same technique as the `walk_paths.py` approach used
  earlier this session for reconciliation-table paths, or `fileproviderctl
  dump`) to see what's actually generating/rewriting
  `CACHEDIR.TAG`/`fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11` under these
  two directories, and why.
- Determine why these four specifically never resolve while the many
  2–3-occurrence stragglers do: is a parent directory itself never getting
  captured in the uploaded tree (so every child under it permanently fails
  "not found among siblings" regardless of the child's own state), or is
  something re-marking exactly these four dirty again *between* upload and
  commit, every single cycle?
- Check whether `BuildOverlay` (`overlay.go`) is even including these four
  items' *current* content in what gets uploaded each time, or whether it's
  uploading stale/already-committed content repeatedly because something
  about their dirty-but-uncommittable state confuses the overlay's
  dirty-vs-clean decision.
- Confirm whether this is specific to domain "a" (very large source, heavy
  concurrent reconciliation load per the `prompts/080` monitoring session)
  or would reproduce for any source with a rapidly-rewritten cache-style
  file under concurrent read/write pressure — a throwaway-prototype
  reproduction (per `prompts/079`/`082`'s pattern) would help pin this down
  without needing the production repo.
- Quantify the actual cost: how many *extra* manifest blobs has this written
  to the backend over the past month (18,912 skip events is an upper bound
  on retry attempts, not directly on manifests — check against actual
  snapshot count for the source over the same window)? The repo's own
  `kopia repo status` currently warns `Found too many index blobs (1505),
  this may result in degraded performance` — check whether this bug is a
  meaningful contributor to that, independent of normal retention-policy
  accumulation.

## Proposed Fix, 2026-09-11

Read `gokopiafp/overlay.go`'s `BuildOverlay`/`buildEntries` and
`store/store.go`'s `Record` struct directly (no live repro run — this is a
code-reading-grounded proposal, not a confirmed root cause). Key facts that
narrow the "why these four specifically" question from the Understand
section above:

- `commitSnapshotToStore` logs **"not found among siblings"** (leaf case),
  not **"ancestor not in tree"** — meaning `i1206933`/`i1218125` (the parent
  directories) *do* resolve correctly in the just-uploaded manifest tree
  every time. The failure is specifically that the parent's uploaded
  children listing doesn't contain an entry named `CACHEDIR.TAG` /
  `...-le64.cache-11`.
- `BuildOverlay` (`overlay.go:107-132`) walks `st.ModifiedRecords()` **once,
  synchronously, at the start of the snapshot cycle** — it freezes dirty
  file content via a hard-link (`freezeContent`) *before* the upload/tree
  walk begins, specifically so a racing edit to the source file can't
  corrupt what gets read. This means the leaf's *content* should be safe
  from a mid-upload rewrite.
- But `overlayDir.buildEntries` (`overlay.go:450-497`) is **lazy** —
  `st.ChildrenOf(d.rec.ID)` for a given directory is only queried when the
  kopia uploader actually walks into that directory, which for a 9.1TB
  repo can happen minutes after `BuildOverlay` was first called. If
  whatever regenerates these two specific cache files does so on a cadence
  fast enough that the record's `ParentID`/`Name` (or its presence as a
  live, non-tombstoned child of `i1206933`) is in flux *at the moment the
  uploader's lazy walk reaches that directory* — as opposed to at
  `BuildOverlay`-call time — the record could plausibly be excluded from
  that directory's uploaded children snapshot even though `freezeContent`
  correctly captured its bytes earlier. `Record` has no field capturing
  "what was true about this item's parent linkage at overlay-freeze time"
  to detect or protect against this drift (`store/store.go:64-102`).
- This is a *plausible*, not confirmed, mechanism — it's consistent with
  every observed fact (permanent for exactly these two pathologically-hot
  cache files, never for anything else, same two names/parents every time)
  but needs the live diagnostic below to actually confirm before spending
  effort on a structural fix.

**Recommended first fix (safe regardless of root cause): a persisted
stuck-record circuit breaker**, bounding the *symptom* (infinite identical
manifests, perpetual debounce re-arming) independently of whatever the
eventual root-cause fix turns out to be:

1. Add `Record.FirstCommitSkipAt time.Time` (new `omitempty` field,
   backward compatible). In `commitSnapshotToStore`'s two skip branches
   (`overlay.go` leaf case at `createsnapshot.go:266-274` and the ancestor
   case at `:326-332`), set it the first time a given record ID skips, and
   clear it (back to zero) the moment that record successfully commits.
   Persisting on the record itself (not an in-memory map) matters because
   `prompts/087`'s ~90s relaunch cadence would otherwise reset any
   in-memory counter long before it could reach a meaningful threshold.
2. Once `FirstCommitSkipAt` is older than a threshold (propose 1 hour,
   tunable — comfortably longer than any legitimate transient
   create/rename race this skip logic was originally designed for), two
   changes:
   - Log distinctly: `"[snapshot] STUCK RECORD (skipped for over Xh, not
     found among siblings)"` instead of the routine skip line, so this is
     `grep`-able/alertable instead of requiring the `kopia snapshot list
     --show-identical` archaeology this issue's own investigation needed.
   - Exclude records past the threshold from whatever `DirtyCount()`
     (`gokopiafp/session/session.go`) counts for the purpose of the
     session-open recovery check (`if !a.ReadOnly && st.DirtyCount() > 0 {
     s.deb.schedule() }`). This directly breaks the loop this issue
     documents: 087's relaunch → fresh session open → `DirtyCount() > 0`
     solely because of permanently-stuck records → debounce re-armed →
     another no-op snapshot. Still let stuck records participate in
     *manual*/shutdown-triggered snapshot attempts, so if the underlying
     cause resolves on its own (the external tool stops rewriting the
     file, or it gets deleted) they can still recover on the next
     opportunity — only automatic re-triggering stops.
3. Regression test (already called for in Acceptance criteria below): a
   `createsnapshot_test.go` case where a record is deliberately made to
   fail "not found among siblings" on every cycle for longer than the
   threshold, asserting (a) it stays dirty/visible as stuck rather than
   silently vanishing, (b) `DirtyCount()`'s session-recovery variant
   excludes it after the threshold, (c) a normal transient 1-2-cycle
   straggler (the existing test coverage) is *not* affected by the new
   threshold logic.

**Root-cause diagnostic to run before/alongside the above** (cheap,
non-invasive): gate a one-time verbose dump behind the
`FirstCommitSkipAt` zero→non-zero transition — log the record's
`ParentID`/`Name`/`Generation` at the moment `freezeContent` ran, and
separately what `i1206933`'s lazily-resolved uploaded children actually
contained (names only) when the leaf lookup failed. This would give the
concrete evidence needed to confirm or rule out the lazy-walk-vs-freeze-time
drift theory above, closing the "why these four specifically" question
this issue's own Understand section still lists as open — without needing
to keep re-deriving it from static code reading.

## Shipped, 2026-09-11: diagnostics + circuit breaker deployed (root cause still open)

Implemented and deployed the "Proposed Fix" above almost exactly as written,
plus one structural correction found while wiring it up: the persisted
circuit breaker now covers **all four** `commitSnapshotToStore` skip
branches (leaf "not found among siblings", leaf "ancestor not in tree", and
the two ancestor-refresh equivalents), not just the original leaf case —
see "New evidence" below for why that turned out to matter immediately.

**Code changes** (`gokopiafp/store/store.go`, `gokopiafp/createsnapshot.go`,
`gokopiafp/session/session.go`):
- `Record.FirstCommitSkipAt time.Time` (new, `omitempty`), set once per
  record on its first commit-time skip via the new `Store.MarkCommitSkipped`,
  cleared in `Store.CommitSnapshot` the moment a record actually lands in
  `updates`.
- `Store.DirtyCountExcludingStuck(threshold, now)` — like `DirtyCount` but
  excludes records stuck past `threshold`. `gokopiafp.StuckRecordThreshold`
  = 1 hour.
- `gokopiafp.logCommitSkip` centralizes all four skip log sites: a one-time
  verbose diagnostic (record's `ParentID`/`Name`/`Generation` plus the
  actual sibling names that failed to contain it) on first occurrence, a
  loud `STUCK RECORD` line once past the threshold, the routine line
  otherwise.
- `session.go`'s session-open recovery check now calls
  `st.DirtyCountExcludingStuck(gokopiafp.StuckRecordThreshold, time.Now())`
  instead of the unfiltered `DirtyCount()` — a permanently-stuck record no
  longer re-arms the debounce timer on every `prompts/087` relaunch. Manual
  and shutdown-triggered snapshots still pick stuck records up via the
  unfiltered `DirtyCount`/`ModifiedRecords` used everywhere else.

**Tests** (new): `store.TestMarkCommitSkippedAndDirtyCountExcludingStuck`
(direct store-level test of the persistence/threshold/exclusion logic —
deterministic, doesn't rely on reproducing 088's real-world race) and
`TestCommitSkipMarksAndClearsFirstCommitSkipAt` (end-to-end companion using
the existing `afterOverlayHook` race-injection technique from
`TestCommitSkipsItemsCreatedDuringUpload`, confirming the real
`commitSnapshotToStore` skip path sets `FirstCommitSkipAt` and that a
follow-up successful commit clears it). Full suite green including
`go test -race ./...`.

**actionaudit**: run read-only against the live domain "a" store/log before
redeploying — 2100 missing / 97554 unexplained / 0 mismatch / 2635 info,
exit 1. Confirmed these are pre-existing historical findings (old bulk-import
manifests, the 046/047-resurrection shape the tool's own docs say to
expect) — zero of them reference 088's specific item IDs or filenames.
Matches `runbook.md` §9's own framing ("not expected to pass clean... the
goal is a stable, understood set of findings").

**Redeploy — went wrong, then self-healed; flag for anyone repeating this.**
The live `Provider.appex` was running from a **DerivedData** build
(`~/Library/Developer/Xcode/DerivedData/KopiaBrowser-.../Build/Products/Debug/...`),
not `app/build/Debug` — confirmed via `ps aux` first, per `runbook.md`'s
documented gotcha. Rebuilt `build/libkopiafp.a` (`make libkopiafp`), then
ran the runbook's documented fix for that gotcha: `xcodebuild
build-for-testing -scheme KopiaBrowserTests ...`. **This killed the live
process** — its `codesign --force` step replaced the on-disk binary/signature
of an *actively registered, running* extension, which macOS/ExtensionKit
treated as an unannounced death (`fileproviderd` log: "Invalidating ...
(reason: extension was unregistered)", then a grace-timer warning). This is
the exact scenario `runbook.md` already warns about under "Picking up a code
change in the running extension: do not `kill` the Provider process" — the
DerivedData-gotcha fix procedure just doesn't itself carry that warning,
because it was written for the case where the app isn't currently running.
**Lesson for next time**: gracefully disconnect the domain (Reload Extension
button, or `--reload-domains`) *before* rebuilding a live-registered binary
by any method, DerivedData included — not only before a plain `make app`.

`fileproviderctl dump` afterward showed `+ stream reset: yes` for domain
"a" — the costly signal `prompts/025` documents (~11h full re-enumeration
on a much smaller domain). **No pre-incident baseline of this specific flag
was captured**, so whether it was newly set by this restart or already
present couldn't be confirmed with certainty. What *was* directly observed
in the ~4 minutes after the new process (PID 47403) came back up
automatically: `reconciliation_table`'s `is_pending=11` bucket (the
`prompts/080` monitor's steadiest signal all session, rock-solid at 62 for
hours) stayed at exactly 62 throughout; `is_pending=0` grew at the same
normal incremental pace as before the restart (+371 over ~4 minutes); CPU
on the new PID was low (9.6s over 4m1s alive, no relaunch churn). This is
evidence *against* an active mass-reconciliation storm, but is not a
substitute for sustained observation — **flagging this as open for the
`prompts/080` monitoring session to keep watching**; if a real storm was
triggered it should surface as a sustained departure from baseline over the
following hours, not disprovable from a single ~4-minute window.

**New evidence surfaced by the restart itself**: the diagnostic dump fired
for real for the first time, and it changed the picture. Immediately after
the restart, the four known stuck items (`i1537395`, `i1537412`, `i3170393`,
`i3178885`) failed with **"ancestor not in tree"**, not the original leaf
"not found among siblings" — and walking the ancestor-refresh chain showed
`i1206933`/`i1218125` (`fontconfig_caches`)'s own parent (`linux`) also
failing, all the way up to `i1203108`/`i1203238` (both named `out`) failing
**"not found among siblings" against their own parent's full sibling
list** — i.e. the top-level `out` build directory itself is not currently
present among its parent's uploaded children. This lines up with this
session's earlier finding that the user manually deleted
`project-a/{src2,src}/out` and added a `.kopiaignore` entry for it
— the entire ancestor chain above these four items may now sit under a
directory that's mid-deletion, which would make this a *different*, related
failure mode from the one originally documented (a real, in-progress
deletion racing the four items' own dirty state, rather than the
lazy-walk-vs-freeze-time-drift theory) rather than the same permanent race
recurring. **Still unconfirmed** — recorded here as fresh evidence for
whoever picks up the root-cause half of this issue next, not as a new
conclusion. The circuit breaker's coverage of all four skip variants (not
just the original leaf case) meant it correctly tracked `FirstCommitSkipAt`
through this shift without needing a code change.

**Status**: diagnostics and circuit breaker are live and confirmed working
(one-time diagnostic fired for the real stuck items; `DirtyCountExcludingStuck`
will stop re-arming the debounce for them once `StuckRecordThreshold` elapses
from this restart). The *root cause* fix — making these items actually
commit — remains open, now with a live, more specific lead (the `out`
directory deletion race) to chase instead of the original static-code-only
theory. Acceptance criteria's "no further commit skip lines for their IDs"
is therefore **not yet met**; re-check via the `## Understand What's
Happening` tasks (still open) once the deletion (if that's what's
happening) has had time to fully propagate.

## Update, 2026-09-11: full paths resolved; deletion confirmed landed on disk but never reached the store

Follow-up to the "New evidence" paragraph in the Shipped section above,
which flagged the `out`-directory-deletion theory as plausible but
unconfirmed. Now confirmed directly against the live mount and log.

**Full paths, resolved end to end** (closing the previously-open "top-level
segment above `project-a` unresolved" question from earlier in this session —
walked the remaining parent chain via the same safe `item.create` log-grep
technique, then located `project-a` itself with a non-recursive `ls` one
level under each top-level domain folder, never a recursive `find` on the
mount):

```
~/Library/CloudStorage/KopiaBrowser-a/making/project-a/src2/out/linux/fontconfig_caches/CACHEDIR.TAG
~/Library/CloudStorage/KopiaBrowser-a/making/project-a/src2/out/linux/fontconfig_caches/fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11
~/Library/CloudStorage/KopiaBrowser-a/making/project-a/src/out/linux/fontconfig_caches/CACHEDIR.TAG
~/Library/CloudStorage/KopiaBrowser-a/making/project-a/src/out/linux/fontconfig_caches/fb5c91b2895aa445d23aebf7f9e2189c-le64.cache-11
```

(Note: the `i7`-rooted segment of the parent chain resolved to an ID that
had been deleted-and-reused at least twice in the log's history — a real
hazard for this path-resolution technique in general, though it didn't
block reaching `project-a` here since the non-recursive `ls` approach found
it independently.)

**Live filesystem state, checked directly**: both `src2/out` and
`src/out` exist but are **completely empty** (no `linux/`, no
`fontconfig_caches/`, nothing) — `ls -la` on each shows only `.`/`..`. The
user confirmed verbally: "i deleted these files." A `.kopiaignore` entry
for this tree was added 2026-09-10 15:46, visible at the `project-a` root.
So on the OS/Finder side, the deletion is complete.

**But the extension's own store never processed it**: grepping the last
300k lines of `extension-stderr.log` for `item.delete` returns **zero**
matches — for these four items, their `fontconfig_caches` parents, or
anything else recently. All four items' last-known state (06:49:45 local,
pre-restart) is still `dirty=true tombstone=false`. This directly confirms
the restart-triggered "ancestor not in tree" failures documented in the
Shipped section above are exactly what a **stalled delete cascade** looks
like: the ancestor directories vanished from the live tree (hence "not in
tree" for `out`/`linux`/`fontconfig_caches` walking up from the leaves),
while the four leaf records themselves were never individually tombstoned
and still believe they're modified-but-live content.

**Sharpened theory, supersedes (doesn't necessarily contradict) the
original lazy-walk-vs-freeze-time-drift theory in "Proposed Fix" above**:
this may not require a hot-rewriting-cache-file race at all. A simpler
explanation now fits the original symptom too: if a recursive delete of a
large subtree (`out/`, ~tens of thousands of descendants per
`prompts/080`'s enumeration-gap numbers) doesn't atomically tombstone every
descendant — e.g. it walks and deletes in some order, or stops/errors
partway, or races against these four items' own independent dirty-marking
—  a handful of leaves could be left permanently orphaned: still dirty,
still believing they have a live parent, while the actual parent chain
above them is gone. That would produce the *original* "not found among
siblings" symptom too (the parent's uploaded children list wouldn't
include a leaf whose true current parent no longer meaningfully exists),
without needing the two cache files to be pathologically hot-rewritten at
all — it only requires that *this specific* recursive delete (of whatever
generated `out/linux/fontconfig_caches` in the first place, back on
2026-08-12 per the original occurrence date) had already left these four
items in this same orphaned state a month ago, for unrelated reasons this
investigation hasn't identified yet.

**Recommended next step**: check whether the delete-cascade logic
(`session/ops.go`'s recursive delete handling, referenced in `prompts/047`'s
lineage-tombstone work) has any known failure mode for a subtree containing
already-permanently-dirty leaves — e.g. does it skip/defer tombstoning a
record it can't currently commit, silently leaving it live? If so, that's
the actual root cause this issue has been chasing, and the fix is in the
delete path, not the commit-skip path this issue has focused on so far.
Not yet investigated — recorded here as the most concrete lead to date.

## Update, 2026-09-13: circuit breaker confirmed working in production; strong new evidence for the delete-cascade-skip theory

Two days of live observation since the 2026-09-11 redeploy, through the
`prompts/080` monitoring session's continuous sampling, now provide much
stronger evidence than the "recommended next step" above had at the time.

**The circuit breaker is doing exactly what it was built to do.**
`extension-stderr.log` now has **4,513** `STUCK RECORD` lines total,
correctly firing for all four original leaf items *and* their ancestor
chain (`i1206933`/`i1218125` `fontconfig_caches`, `i1203108`/`i1203238`
`out`, `i1203398` `linux`), with durations climbing past 38 hours by the
last occurrence. Since **2026-09-12 21:08:58**, there have been **zero**
further `STUCK RECORD` (or any commit-skip) lines for these records at
all — consistent with `DirtyCountExcludingStuck` now correctly excluding
them from the session-open recovery check once `StuckRecordThreshold`
elapsed, so they've stopped forcing automatic re-snapshot attempts. The
original *symptom* this issue opened with — an unbroken chain of
identical-root manifests — has not recurred since the fix deployed.

**The domain fully settled independently of these items.** The
`prompts/080` reconciliation-backlog monitor's `is_pending=2`
(deletion-tracking) bucket sat around 163k–193k for the entire two days
post-incident, then **collapsed to 512 around 2026-09-12 22:08 EDT** — a
drop of ~165k entries in a single ~20-minute sample window — and has held
at 512 ever since (reconciliation_table has been bit-for-bit static for
7+ hours as of this update). That collapse is almost certainly the bulk of
the `project-a/{src2,src}/out` subtree's other tens-of-thousands of
descendants finally getting tombstoned and committed.

**But the four specific leaf items — and their immediate `fontconfig_caches`/
`out`/`linux` ancestor records — never got an `item.delete` line, ever.**
Re-checked 2026-09-13: still zero matches across the log for any of these
IDs. So the picture is now sharper than "plausible theory": **the delete
cascade successfully tombstoned essentially the entire deleted subtree
except precisely the handful of records that were already
permanently-dirty-and-uncommittable at the time of deletion.** That's a
striking correlation to be coincidental — it's exactly the failure shape
the "recommended next step" predicted (a delete-cascade path that
skips/defers tombstoning a record it can't currently resolve, silently
leaving it live forever) rather than something explainable by bad luck or
unrelated noise.

**Current state**: domain "a" is otherwise fully idle and stable (see
`prompts/080`'s monitoring, `prompts/087`'s 2026-09-13 update on
`Provider.appex` stability). Four leaf records plus a handful of ancestor
directory records remain permanently orphaned — dirty, believing they have
a live parent, with no parent that actually exists in the uploaded tree
— and will stay that way until the delete-cascade path itself is fixed.
The circuit breaker keeps this from generating any further symptom
(no more manifest-chain growth, no more debounce churn), so this is now a
correctness/cleanliness issue (a few permanently-undeletable ghost
records) rather than an operational one.

**Recommended next step, sharpened**: read `session/ops.go`'s recursive
delete implementation specifically for how it handles a child record whose
`Dirty`/commit-skip state prevents it from being tombstoned in the same
pass as its siblings — this is now the leading, well-evidenced hypothesis
rather than one of several equally-plausible theories.

## Resolution (2026-09-13): root cause confirmed, no code change needed — self-resolved via a delayed delete

Picked back up to assess whether a code fix (per "Fix It" below) was still
needed. No Go changes were required: live evidence shows the delete-cascade
skip theory from the 09-13 update was correct, and the delete that had been
"stuck" simply finally fired.

**The recursive delete of both `out/linux` directories finally succeeded**,
2026-09-12 20:11:48/51 — `[session] item.delete ok: id="i1203398"
recursive=true` and the same for `i1206167` (the `src/out/linux` sibling),
each followed by a clean tombstoned commit at 20:12:21/23. **Zero prior
failed `item.delete` attempts for either ID appear anywhere in the log** —
this was never a delete that errored out and got abandoned; it simply never
reached the extension at all until that moment, roughly 2 days after the
user's 2026-09-10 15:46 `.kopiaignore` addition / stated deletion. That gap
lines up with independent evidence from this same window
([[080-measure-fileproviderd-backlog-size-proposal]]'s monitoring): the
domain's own deletion-tracking backlog (`reconciliation_table`'s
`is_pending=2` bucket) sat at 163k–193k for the full two days and collapsed
by ~165k right around 22:08 the same evening — i.e. the delete request was
real from the start, but sat behind a five-figure backlog in fileproviderd's
own reconciliation queue before it was ever dispatched to us. This is the
large-domain scale ceiling [[084-consider-abandoning-fileprovider]] already
documented and the project already decided to accept, not a bug in this
project's delete-cascade code.

**Once the delete actually ran, `purgeChildrenLocked`
(`gokopiafp/store/store.go`) worked exactly as designed** — no fix needed
there either. Verified directly against a scratch copy of the live store
(`gokopiafp/cmd/kvdump`, 2026-09-13):
- The four original leaf items (`i1537395`, `i1537412`, `i3170393`,
  `i3178885`) and their immediate `fontconfig_caches` parents (`i1206933`,
  `i1218125`) are **completely purged** — `kvdump -item` reports "no item"
  for all six, matching `purgeChildrenLocked`'s "delete descendants
  outright" design (§ its own doc comment).
- The `linux` directories themselves (`i1203398`, `i1206167`) are correctly
  `tombstone:true`, and the surviving `out` parents (`i1203108`, `i1203238`)
  are present and clean (no `dirty` field).
- A full `kvdump` dump of the current store finds **zero** records with
  `"dirty":true` anywhere — `DirtyCount()` is genuinely 0 during this quiet
  period, satisfying that acceptance criterion directly.
- Zero `commit skip`/`STUCK RECORD` log lines for any of these IDs since
  2026-09-12 20:12 — the identical-root manifest chain has not recurred.

**One residual, non-blocking observation**: a fresh `actionaudit` run scoped
to `-since "2026/09/12 20:12:00"` reports 3 `MISSING` findings — for exactly
`i1203398`/`i1206167`'s tombstone commit and a related `i1206168`
(`out/android`) tombstone. These are diff-tool artifacts of how actionaudit
compares a recursive-directory-tombstone commit against its immediate
predecessor manifest, not evidence of resurrection or data loss: directly
confirmed via `kvdump` (above) that all three are genuinely gone, not
orphaned or resurrected. Worth a narrow follow-up in actionaudit's own
directory-tombstone diff handling if this pattern recurs elsewhere, but out
of scope for this issue — the tool's own documented framing (`runbook.md`
§9) is "a stable, understood set of findings," which this is.

No `commitSnapshotToStore`/`purgeChildrenLocked` code change was made this
session — the already-deployed 2026-09-11 circuit breaker
(`FirstCommitSkipAt`/`DirtyCountExcludingStuck`) is what kept this from
causing any further operational damage during the 2-day wait, and the
regression tests from that fix
(`store.TestMarkCommitSkippedAndDirtyCountExcludingStuck`,
`TestCommitSkipMarksAndClearsFirstCommitSkipAt`) already satisfy this
issue's "pin the permanently-stuck scenario" acceptance criterion.

## Fix It

- Add a "stuck record" escape hatch to `commitSnapshotToStore`'s skip path:
  if the same record ID fails the same commit-time lookup N times in a row
  (or for longer than some duration), stop silently retrying it forever —
  either log it loudly as a standing defect (so it surfaces instead of
  silently re-triggering debounce forever), or find a way to force-resolve
  it (e.g. re-derive its parent-chain position fresh instead of trusting the
  memoized `listChildren` walk, in case that's what's stale).
- Once the actual cause of the permanent skip is understood (see Understand
  tasks above): fix it at the source so these four items commit successfully
  like every other straggler does, rather than only papering over the
  symptom with a retry-limit.
- Consider whether `CreateSnapshot`/`commitSnapshotToStore` should compare
  the new upload's root object ID against the previous snapshot's root
  before deciding whether a *debounce-triggered* (not manual, not shutdown)
  snapshot was worth keeping — i.e. detect "this upload produced content
  identical to what's already the latest snapshot" and consider skipping
  `SaveSnapshot`/policy-retention churn for that case. (Lower priority than
  the two items above: even with the stuck-item bug fixed, kopia's own
  scheduled-snapshot model legitimately produces identical-root manifests
  sometimes — e.g. two hourly snapshots with no changes between them — so
  this would be a genuine feature request, not just a bug fix, and needs its
  own design thought about whether KopiaBrowser wants that behavior at all.)
- Benchmark/verify: after a fix, confirm via `kopia snapshot list
  rjkroege@adaskin:/a --all --show-identical` that the specific
  `CACHEDIR.TAG`/`...-le64.cache-11` items under `i1206933`/`i1218125`
  actually commit (no longer appear in `commit skip` log lines going
  forward), and that `st.DirtyCount()` reaches zero during a quiet period
  with no other domain activity.

## Acceptance criteria

- [x] The four specifically-identified stuck items commit successfully —
  or, as it turned out, are removed successfully, which resolves the same
  symptom. `extension-stderr.log` shows no further `[snapshot] commit skip`
  lines for their IDs since 2026-09-12 20:12 (see Resolution above).
- [x] `DirtyCount()` reaches zero during an observed quiet period — confirmed
  2026-09-13 via a full `kvdump` scan of the live store: zero
  `"dirty":true` records anywhere.
- [ ] `kopia snapshot list rjkroege@adaskin:/a --all --show-identical` no
  longer shows long unbroken runs of byte-identical root object IDs — not
  independently re-checked this session (would need a live, read-only CLI
  query); the log-based evidence (zero commit-skip lines since the delete)
  is treated as sufficient, since a new identical-root run can no longer be
  driven by these specific items once they no longer exist.
- [x] `gokopiafp/cmd/actionaudit` run against a scratch copy of the live
  store, scoped to after the resolving delete: 3 MISSING findings, all
  directly confirmed (via `kvdump`) to be diff-tool artifacts of the
  tombstone commit itself, not resurrection or data loss — see the residual
  observation in Resolution above. No code change was made this session, so
  there is no new write-path change to verify beyond this.
- [x] Regression test pinning "same record fails commit the same way
  forever": already satisfied by the 2026-09-11 circuit-breaker fix's own
  tests (`store.TestMarkCommitSkippedAndDirtyCountExcludingStuck`,
  `TestCommitSkipMarksAndClearsFirstCommitSkipAt`).

## Notes

- Found via a direct, specific user question during the ongoing
  `prompts/080` reconciliation-backlog monitoring session, not sought out
  via code review — investigated live against the production repo
  (`kopia snapshot list`, read-only) and the real `extension-stderr.log`.
- Strongly correlated with, but distinct from, `prompts/087`'s finding of
  `Provider.appex` being relaunched roughly every 60–120 seconds: the
  "Recover a debounce lost to an earlier shutdown" logic in `session.go`
  means every one of those relaunches re-arms a debounce timer for these
  permanently-dirty items, so fixing 087's relaunch cadence would likely
  *reduce the frequency* of this issue's symptom (fewer relaunches, fewer
  redundant snapshot attempts) without fixing its root cause (the four items
  would still never actually commit). Both are worth fixing; neither fixes
  the other.
- The specific filenames (`CACHEDIR.TAG`, a well-known marker file used by
  caching tools like pip/npm to mark a directory as a cache — see
  <https://bford.info/cachedir/> for the convention) suggest this is likely
  inside some tool's cache directory that gets rewritten on a cadence fast
  enough to race every snapshot attempt — worth checking what's actually
  writing there once the path is resolved.
- This is a **backlog** item per this project's "each work-item starts at a
  clean context" convention (per `always.md`) — no code changes were made
  during this investigation, only read-only `kopia snapshot list` queries
  against the live production repo and log inspection.
