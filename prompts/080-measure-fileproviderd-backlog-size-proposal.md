---
id: 080
title: "Proposal: a reliable way to measure fileproviderd's reconciliation backlog size — found a 2.86M-item Spotlight indexer blocking fileproviderctl dump along the way"
status: backlog
priority: high
type: research
created: 2026-09-04
updated: 2026-11-03
tags: [fileproviderd, reconciliation, monitoring, fileproviderctl, tooling]
---

## Goal

Propose (not yet implement) a way to measure the size of `fileproviderd`'s
own reconciliation backlog for a domain that's reliable **precisely when
it's needed most** — while the daemon is under heavy load — instead of the
current sole method (`fileproviderctl dump`), which this session found
degrades exactly then: intermittent multi-minute timeouts, and at least one
observed case of genuinely garbled/binary output on an otherwise-successful
run.

## Summary of existing text (2026-11-03)

- **Problem**: `fileproviderctl dump` (the only backlog measure when filed)
  hangs/times out exactly under heavy load (15+ consecutive 90s timeouts
  on 2026-09-03/04, domain "a") and twice returned garbled output, so its
  readings needed hand corroboration (PID, `ReportCrash`) every time.
- **Option 1 (`dump -l`)**: tried, negative — `-l` only trims the
  per-item listing; dump stalls earlier, inside an `FPSpotlightIndexer`
  section (2.71M pending / 2.86M total) that prints before the
  reconciliation summary.
- **`SupportsSearch`/`supportsStringSearchRequest`** is a red herring
  (Finder search UI only); the open Spotlight question is whether 049's
  `.metadata_never_index` (applied to `.git` trees only) covers the big
  imports (a large source tree, Chromium, VTK, WPT). Never checked here; carried
  by 081 (backlog).
- **Option 3 (direct SQLite read)**: tried, **works** —
  `sqlite3 -readonly "file:$DB?mode=ro"` against
  `~/Library/Application Support/FileProvider/<instance-uuid>/database/db`
  (WAL) returns in seconds while dump hangs, no observed interference.
  Verified on macOS 26.6.2 (25G83) only; private schema, version-pinned.
- **Triangulation**: `COUNT(*) FROM reconciliation_table` = Spotlight
  `total-indexable-count` = dump's `reconciliation (2858389 entries)` —
  three independent sources agree. So the raw row count is "every item
  fileproviderd knows", **not** the backlog.
- **`is_pending` decoded behaviourally** (no public decoder; SDK headers
  checked): `11` = pre-registration (`fp_id IS NULL`, only shrinks);
  `0`/`7` = resolved states fed from 11 (conservation holds across 55
  five-minute ticks); `2` = mostly deletion tracking; `6`/`9` = noise;
  later (`prompts/restart.md`) `12` = transient staging that folds back
  into 11. `is_pending` does not track uploads (`decoration_is_uploading`
  always 0 — wrong sampling granularity anyway). The largest
  scheduling bucket `(4,4)` is dataless/quiescent placeholders.
- **Side threads noted, not pursued**: `stream reset: yes` pending
  ~42 min with tiny `FP anchor: 179` (leading hypothesis: anchor expiry
  forces full resync); links to 077/079/082.
- **Options 2 (WAL-size rate proxy) and 4 (self-degrading Monitor loop
  over dump)** were proposed only.

**Prior work since filing (not yet reflected above):**

- `prompts/restart.md` — the interim workflow: a Claude-driven cron loop
  running the `GROUP BY is_pending` query every ~6 min and republishing a
  hand-maintained `reconciliation_backlog.html` Artifact; also the
  screen-lock flat-line explanation and the `12` finding.
- `gokopiafp/cmd/backlogserver` (commits `e38bb245`, `5dd683c5`,
  `ff74414a`, `00912088`, `1ae3a327`, `f53474fd`, `91455034`,
  `75e4498e`) — standalone Go dashboard that replaced that loop. It polls
  `reconciliation_table` `is_pending` counts via `sqlite3 -readonly`
  (`reconcile.go`), log-scale chart, paired with extension request rate,
  fileproviderd + extension CPU% via libproc (`cpustats.go`), cold-start
  annotations, `/api/reconciliation` JSON. In-memory only. Documented in
  `prompts/runbook.md` §5 ("Live dashboard"). This is option 3 built.
- **Known limit of backlogserver**: DB auto-discovery (newest `-wal`
  mtime under `FileProvider/*/database/db`) cannot prove the DB belongs
  to our domain — on 2026-09-14 it picked a stale DB (`3E339800-…`,
  `is_pending=62`) while the real domain held millions pending. It shows
  a ⚠ banner; pass `-reconciliation-db <path>` explicitly.
- Related closures that used this data: 006 and 087 (fileproviderd's own
  pacing dominates; our lock wait is noise, via 090's attribution
  logging), 086 (moot, Apple-side), 082 (moot), 079 (done), 077
  (superseded). 049 done; 081 (Spotlight) still backlog.
- Not built: WAL-rate proxy (option 2; the WAL is only used for
  discovery freshness), dump fallback loop (option 4), decoding of
  `is_pending` 6/9 or `fs/fp_scheduling_state` values.
- Environment drift: host is now macOS 27 (guest VM still 26.6.2); the
  schema and `is_pending` meanings were only ever verified on 26.6.2.

## Going-forward proposal (2026-11-03)

The measurement problem this issue set out to solve is solved in
practice: the direct SQLite read (option 3) works under load and is
already packaged as `backlogserver`. What is left is small and mostly
about trusting its numbers.

**Do:**

- **Re-verify on macOS 27 first.** Run the read-only `.schema` capture
  and the `GROUP BY is_pending` query against the live domain's DB; diff
  the schema against the 26.6.2 capture (the scratchpad copy is gone, so
  commit a trimmed `reconciliation_table`/`tombstone_table` schema
  snippet into this issue or `runbook.md` this time). If columns or
  values moved, update `reconcile.go` and the semantics notes.
- **Fix DB-to-domain identification in backlogserver** — the one real
  correctness gap. Find a deterministic mapping from our domain to its
  `FileProvider/<instance-uuid>/` directory (candidates: a per-domain
  `fileproviderctl dump <domain-uuid>` line naming the DB/instance path;
  a row in `engine_state`; a match between a known item filename in our
  `store.bbolt` and `FS_snapshot.filename`). Replace the
  newest-WAL guess with it, and keep the ⚠ banner only as a fallback.
- **Define the headline "backlog" number** and show it in
  backlogserver: count of `is_pending=11` (+ `12`) as "not yet
  registered", `is_pending=2` as "deletion work", and `tombstone_table`
  rows. Label it "as decoded on macOS N" and keep the raw buckets
  visible. Do not show `COUNT(*)` as the backlog.
- **Optional, cheap:** persist backlogserver's reconciliation samples to
  a small append-only file (e.g. JSONL in the App Group logs dir) so a
  restart or multi-day watch keeps history. Today it starts empty.
- **Update `prompts/skills-reconciliation-monitoring.md`**: make the
  SQLite query / backlogserver the primary method and demote
  `fileproviderctl dump` to a cross-check for `stream reset` and
  itemNotFound expired-vs-🛑 (which the DB does not give us directly).
- **Hand option 0 (Spotlight indexer) to 081** and say so here; it is a
  performance question, not a measurement one, since the SQL path does
  not depend on dump getting past `FPSpotlightIndexer`.

**Drop:**

- Option 2 (WAL-size rate proxy): superseded — a direct row count is
  available and cheap, and backlogserver already charts the trend plus
  fileproviderd CPU as a "how hard is it working" signal.
- Option 4 (self-degrading Monitor loop around dump): superseded by
  backlogserver; the PID/crash corroboration it wanted is covered by
  backlogserver's cold-start annotations and CPU sampling.
- Further `is_pending` decoding (6/9, scheduling-state enums): low value;
  revisit only if a macOS 27 schema change forces it.
- The `stream reset` / `FP anchor` side thread: out of scope; file
  separately only if it recurs.

**Closing this issue** then means: macOS 27 re-verification recorded,
domain identification made deterministic (or explicitly left as a
documented limit), headline metric defined, skills doc updated, and the
Spotlight lead formally handed to 081.

## Context

Cross-reference: `prompts/skills-reconciliation-monitoring.md` (the
existing "Getting a dump" workarounds — background+kill wrapper, WAL-size
liveness proxy — all built around `fileproviderctl dump` as the only
source, with no alternative when dump itself won't respond).

**What this session actually hit, concretely** (2026-09-03/04, domain "a"):
during the heaviest stretches, `fileproviderctl dump` went from reliably
returning within 90s to failing **15 consecutive times over ~1h35m**, and
separately produced a `reconciliation=501`-with-garbled-binary-output
reading on two distinct occasions — once genuinely coinciding with a
process crash, once with no crash at all (same process, unchanged PID,
confirmed via `ReportCrash`) — i.e. the tool's own output cannot currently
be trusted at face value without independent corroboration (process
identity, crash logs) every single time. That corroboration workflow is
exactly what this session did by hand, repeatedly, for hours — worth
turning into something more direct.

**Update, same session: option 1 tried, negative result — but it surfaced
the real answer.** `-l/--limit-dump-size` does **not** help:
side-by-side under the same live load, an unlimited `dump <domain>` and a
`dump <domain> -l` both timed out at the same 90s kill window, returning
almost the same small number of lines (68 vs. 71) — neither got anywhere
near the `reconciliation (N entries)` line. `-l` evidently caps the
*per-item listing* further down in the output, not whatever the dump does
before it even gets there, so it doesn't touch the actual bottleneck.

**What both attempts were stuck on, though, is the real finding**: both
killed runs stopped mid-way through an **`FPSpotlightIndexer`** section —

```
description: <FPSpotlightIndexer:com.apple.FileProvider/org.liqui.kopiabrowser.provider/FD30348C-... [1 ops]>
operation: ( "<FPSpotlightIndexOneBatchOperation: 0x90ed74540, B25C4E44  executing>" )
needs-indexing: yes
pending-indexable-count: 2709882
total-indexable-count: 2858389
```

— an **active Spotlight indexing operation carrying 2.7 million pending
items** (out of 2.86M total), on almost exactly the same scale as the
`reconciliation` counts this whole session was tracking. This section
prints *before* the reconciliation summary in `dump`'s own output order, so
whenever it's slow/locked, the reconciliation numbers are unreachable
regardless of `-l`.

**Correction, same session**: initially framed this as "contradicts
`Domains.plist`'s `SupportsSearch: false`" — that was reasoning from the
wrong property. Checked against the actual SDK header
(`NSFileProviderDomain.h`, `FileProvider.framework`): the real, documented
property is `supportsStringSearchRequest` (*"Whether the system should use
this domain's `NSFileProviderSearching` implementation to support search
experiences. Defaults to NO."*) — that governs whether **Finder's
interactive search UI** queries our extension directly (a feature we don't
implement, so it correctly reports `NO`). It has nothing to do with
Spotlight's own **background indexer** walking domain content into its
system-wide index — that's the separate mechanism
[[049-snapshots-spotlight-mitigation-cheap-tactics]] already targets, via
the `.metadata_never_index` extended attribute (and `metadata_never_index`
files). So there's no contradiction to explain — the real, still-open
question is simply whether `.metadata_never_index` is actually being
applied broadly enough to cover whatever tree produced this 2.86M-item
queue, given 049's own status is `done` (closed as a "lower-road
alternative," not a full fix) yet an indexer at this scale is still
running live. That's the thing worth investigating, not a `SupportsSearch`
flag that was never going to affect this.

**Update, 2026-09-04: option 3 (direct SQLite read) tried — works cleanly.**
Environment this was verified against: macOS 26.6.2 (BuildVersion 25G83,
Darwin 25.6.0, arm64), `sqlite3` CLI 3.51.0. Per the risk notes under item 3
below, treat everything here as **version-pinned to this exact build**, not
a stable interface.

Opened read-only against the live, actively-written (WAL mode) database with
no observed interference with `fileproviderd`:

```
sqlite3 -readonly "file:$DB?mode=ro" ".schema"
```

against
`~/Library/Application Support/FileProvider/<instance-uuid>/database/db`.
12 tables total: `FP_item_jobs`, `FP_snapshot`, `FP_throttle`,
`FS_item_jobs`, `FS_snapshot`, `FS_throttle`, `background_downloader`,
`engine_state`, `history`, `jobs`, `reconciliation_table`,
`tombstone_table`.

The two directly relevant to backlog measurement:

- **`reconciliation_table`** — one row per item under reconciliation, with
  parallel `fs_*`/`fp_*` (on-disk side / provider side) columns:
  `fs_scheduling_state`/`fp_scheduling_state` (TINYINT, each with a
  dedicated index, plus a compound
  `reconciliation_state_scheduling_ordering` index on
  `(fs_scheduling_state, fp_scheduling_state, scheduling_priority DESC,
  scheduling_timestamp)`), `is_pending` (own `reconciliation_is_pending`
  index — the most direct "still outstanding" flag), `fs_deletion_status`/
  `fp_deletion_status`, `fs_content_status`/`fp_content_status`,
  `fs_materialization_status`. Triggers maintain an `enumeration_anchor`
  used for FileProvider's own change-enumeration cursors — confirms this
  table is the live source of truth `enumerateChanges` ultimately derives
  from.
- **`tombstone_table`** — small, focused: deleted items awaiting
  propagation (`fs_id`/`fp_id`, `enumeration_anchor`, `last_change`),
  garbage-collected via trigger once both anchor and last_change go NULL.
  A pending-deletion-specific backlog count.

Full 1,192-line `.schema` output saved to
`/private/tmp/claude-501/-Users-rjkroege-tools-kopiabrowser/a981af43-4233-41a5-8295-9cd8b191ddb2/scratchpad/fpd-schema.txt`
(scratchpad — not repo-tracked; re-capture if needed in a future session).

**Proof-of-concept queries, same session, same live domain "a" (all
read-only, `sqlite3 -readonly "file:$DB?mode=ro"`, each completed in well
under a 30-45s safety window — no hang, no interference)**:

```sql
SELECT is_pending, COUNT(*) FROM reconciliation_table GROUP BY is_pending;
```
```
is_pending  count
0           1049120
2           4955
6           8
7           134931
9           12
11          1669363
```
Total across all rows: **2,858,389** — an exact match to the
`total-indexable-count: 2858389` the `FPSpotlightIndexer` reported in the
Context above. Strong confirmation that the Spotlight indexer's queue is
walking (in effect) every row of this table, not tracking something
separate — ties this measurement path and the 081 Spotlight investigation
together more tightly than assumed when 081 was filed.

```sql
SELECT fs_scheduling_state, fp_scheduling_state, COUNT(*) AS n
FROM reconciliation_table GROUP BY fs_scheduling_state, fp_scheduling_state
ORDER BY n DESC;
```
```
fs_state  fp_state  n
4         4         1183825
0         4         854817
2         4         819219
0         1         279
2         1         238
4         2         8
1         4         3
```

```sql
-- content_status (fs, fp), materialization_status (fs), deletion_status (fs, fp)
```
```
content_status:          fs=2,fp=0 → 2373312   fs=2,fp=2 → 345550   fs=2,fp=1 → 139527
materialization_status:  (blank)   → 2858271    fs=0      → 118
deletion_status:         fs=0,fp=0 → 2854411    fs=35,fp=0 → 3850   fs=3,fp=0 → 70   fs=10,fp=0 → 58
```

`tombstone_table` row count: **3,994**.

Column-value meanings (what `2`, `4`, `35`, etc. mean semantically) are not
yet decoded — these are raw enum/bitmask values from an undocumented
private schema (per the version-pinning caveat above). The
`fs_scheduling_state=4, fp_scheduling_state=4` bucket (1,183,825 rows, the
single largest) is the natural next thing to characterize — e.g. sample a
few `fs_id`/`fp_id` rows from it and cross-reference against `FS_snapshot`/
`FP_snapshot` to see what real items look like in that state, before
treating any of these numbers as a settled "backlog size" metric. Not done
yet.

**Also notable**: this query set was run in the same ~5-minute monitor
window where `fileproviderctl dump` hung/timed out again (the same
established flaky pattern) — direct, same-session, live proof that the
SQLite path sidesteps dump's own reliability problem rather than just a
theoretical possibility.

**Fifth data point, 2026-09-04 10:23 — `fileproviderctl dump` finally
succeeded, and independently confirms the SQL numbers.** After roughly
20+ consecutive timeouts over the preceding ~90 minutes (the ongoing
monitor's own log), one run got past `FPSpotlightIndexer` and reached the
real reconciliation section:

```
+ FP anchor: <page:<nil> anchor:179>
+ domain version: 0
+ scheduling state: running
+ stream reset: yes
  - scheduler: <l:com.apple.fileproviderd.stream-reset ⏳  registration:<from:2026-09-04 09:41:04 +0000 count:2> watchers=org.liqui.kopiabrowser.provider/C{4}5>
+ reconciliation (2858389 entries):
```

`2858389` is an **exact match** to both this issue's own `is_pending`
`GROUP BY` total (Context above) and the `FPSpotlightIndexer` total from
Task 0 — three independent measurements (SQL row count, Spotlight
indexer's own accounting, and `fileproviderctl dump`'s own reconciliation
count) now agree on the same number. Strong triangulated confirmation
that this figure is the real, stable "total items under reconciliation"
for this domain, not a garbled reading or a coincidence.

**New, not-yet-investigated thread this surfaced**: `stream reset: yes`,
with a scheduler entry showing a pending (⏳, not yet resolved)
`com.apple.fileproviderd.stream-reset` registration, `from:2026-09-04
09:41:04 +0000 count:2` — i.e. registered roughly 42 minutes before this
reading, requested twice, still outstanding. `fileproviderd` itself did
**not** restart across this window (same PID, 59209, continuously up
since ~05:40 this session per repeated liveness checks; no crash logged)
— so this isn't a process-level reset. Whether it's an FSEvents-stream
continuity reset (there's a `+ FSEvent: UUID=... StreamID=928721963` line
immediately above it in the same dump) or something else, and whether a
pending-for-40+-minutes stream reset is itself a symptom worth chasing
(possibly tying into [[079-survey-bulk-materialization-performance-levers]]'s
performance concerns, or [[077-actionaudit-massive-unexplained-diff-after-crash-and-storm]]'s
still-open "why so many unexplained actionaudit entries" question) is not
yet investigated — flagging here rather than following it now, since it's
outside this issue's own scope (measuring the backlog, which this data
point already helped confirm).

**Plausible explanation surfaced 2026-09-04** (external research, a
user-supplied transcript: "Investigating Slow Apple Fileproviderd
Performance," `~/Downloads/Investigating Slow Apple Fileproviderd
Performance.md`): the working-set/enumeration design is documented as
forcing a full resync from scratch whenever a sync anchor expires. Our
own `+ FP anchor: <page:<nil> anchor:179>` reading (same dump, same
timestamp) is a suspiciously small anchor value given millions of items
processed — consistent with an anchor having recently reset/expired
rather than having advanced monotonically across the whole session. This
would explain the pending `stream-reset` scheduler entry as an ordinary
(if not fully understood) consequence of anchor expiry, not evidence of
data loss or a bug — but this is inference from an external report, not
directly confirmed against our own logs; still worth treating as the
leading hypothesis rather than an open mystery.

**Enum/status values checked against the public SDK — no match.** Searched
every header in `FileProvider.framework`'s public SDK
(`NSFileProviderDomain.h`, `NSFileProviderItem.h`,
`NSFileProviderEnumerating.h`, `NSFileProviderReplicatedExtension.h`,
`NSFileProviderManager.h`, `NSFileProviderTesting.h`, etc.) for anything
scheduling/deletion/content-status/materialization-shaped. The only
matches are prose (doc comments) and one unrelated public enum,
`NSFileProviderMaterializationFlags` (`NSFileProviderReplicatedExtension.h:84`,
currently just one bit, `KnownSparseRanges = 1 << 0`) — nothing with
literal numeric values lining up with `reconciliation_table`'s
`fs_scheduling_state`/`fp_scheduling_state`/`*_content_status`/
`*_deletion_status`/`*_materialization_status`/`is_pending` columns.
Confirms (doesn't just assume) these are private `fileproviderd`-internal
values with no public decoder ring — reinforces the version-pinning
caveat under item 3 below.

**Row-sample from the largest bucket — important correction to how to read
these numbers.** Sampled `reconciliation_table` rows in the largest
`(fs_scheduling_state, fp_scheduling_state)` bucket (`4, 4` →
1,183,825 rows) joined to `FS_snapshot` on `fs_id`:

```sql
SELECT fs.filename, fs.metadata_kind, fs.metadata_is_dataless, fs.metadata_size,
       r.is_pending, r.fs_content_status, r.fp_content_status
FROM reconciliation_table r
JOIN FS_snapshot fs ON fs.id = r.fs_id
WHERE r.fs_scheduling_state = 4 AND r.fp_scheduling_state = 4
LIMIT 15;
```

Every one of the 15 sampled rows has `metadata_is_dataless = 1` — these are
placeholder (not-yet-materialized) items, not files with active work
pending. **This means a raw `COUNT(*) FROM reconciliation_table` (or even
the `is_pending` grouping above) is not automatically "the backlog" in the
sense this issue cares about** — the table tracks every known item
regardless of materialization state, and its single largest bucket by far
looks like "known, dataless, quiescent," not "actively being fetched or
synced." Before treating any of these counts as a headline backlog number,
still-needed work: (a) confirm what `is_pending` actually gates (its
values didn't cleanly separate along the dataless/materialized line in
this sample — `is_pending` was 9 for some dataless rows and 0 for others),
and (b) find the column/combination that actually corresponds to "waiting
on real work" (fetch-in-progress, upload-in-progress, pending
delete-propagation) rather than "exists, not yet materialized." The
`is_pending` index name (`reconciliation_is_pending`) and its prominent
placement suggest it's meant to be exactly this signal, but the sample
above shows it isn't a clean dataless/materialized split, so its true
semantics are still unconfirmed, not just undocumented.

**Strong behavioral evidence toward decoding `is_pending`, 2026-09-04,
from ~6 hours of 5-minute trend sampling (55 consecutive intervals,
published as a live chart artifact this session).** Checked pairwise
across every interval, not just endpoints: **Δ(count where
`is_pending=0`) + Δ(count where `is_pending=7`) ≈ −Δ(count where
`is_pending=11`) at every single one of the 55 ticks**, typically
matching within ~0.2%. `is_pending` values 2, 6, and 9 stayed essentially
flat (noise-level ±20 the entire session) and don't participate in this
flow. This is a tight, real conservation relationship, not coincidence —
items are moving almost exclusively **out of `is_pending=11` and into
`is_pending=0` and `is_pending=7`** (in varying proportion tick to tick),
never the reverse (`11` never grew, `0` never shrank by more than
transient noise, across 6 hours).

**Interpretation** (behavioral inference from this flow, not a confirmed
semantic — still no public decoder, see above): `is_pending=11` looks
like the *initial/pending* state new or not-yet-processed items sit in;
`is_pending=0` and `is_pending=7` look like two different *resolved*
states items settle into once something completes. They're not the same
kind of "done," though — `0` is even (bit 0 clear) while `7`, like `11`,
is odd (bit 0 set), so `7` plausibly represents "resolved on one side
(`fs_`/`fp_`) but not fully on the other," rather than being fully
equivalent to `0`. This is the opposite direction from a naive "0 = needs
action, 11 = complete" reading — the data says `11` is the "before"
bucket that only ever shrinks, and `0`/`7` are "after" buckets fed by it.

**Follow-up, same session: is_pending does not track content-upload
state.** Checked whether any `is_pending` value correlates with an
active/pending content upload to the extension — it doesn't, cleanly
ruled out:

- Joined `reconciliation_table` to `FP_snapshot`'s
  `decoration_is_uploading`/`decoration_is_uploaded` columns across every
  `is_pending` value (0, 2, 6, 7, 9, 11). **`decoration_is_uploading` was
  `0` in every single sampled row, across every bucket** — never caught
  as active anywhere. `decoration_is_uploaded` was `1` in essentially
  every row that has an FP-side record at all (0, 2, 6, 7, 9) — content
  has already fully round-tripped for nearly the entire domain.
- `is_pending=11`'s real distinguishing feature, found by checking:
  **every one of its ~1.33M rows has `fp_id IS NULL`** — these are items
  known to our own store but with no FileProvider-side representation at
  all yet. It's a *pre-registration* state (not yet created as an OS-side
  item), not "awaiting upload" — refines the "11 = pending, 0/7 =
  resolved" framing above: 11 specifically means "not yet created on the
  FP side," and its split into `0` vs `7` downstream happens sometime
  *after* FP-side creation.
- `is_pending=7`'s distinguishing flag (`fp_updated_fields=65544`, bits 3
  and 16) is therefore some other kind of outstanding FP-side bookkeeping
  — not content transfer. A plausible next guess, given this session's
  other open thread, is Spotlight-indexing-pending, but a check against
  `speculative_fulfilled` (the column the schema's own
  `reconciliation_content_indexable_non_user_evicted` index is built on)
  came back inconclusive — `speculative_fulfilled=4` dominates `0`, `7`,
  and `11` alike, so it doesn't discriminate. Not resolved.

**Why the upload check came back empty everywhere**: a real content
transfer is almost certainly much faster than this issue's 5-minute
sampling interval, so a point-in-time SQL snapshot essentially never
lands mid-transfer — this technique is the wrong granularity for
"what's uploading right now." Answering that would need continuous
correlation against the extension's own stats log (which timestamps real
upload calls as they happen) rather than periodic SQL polling — the same
real-time-correlation approach [[082-benchmark-workingset-enumerate-changes-time-to-reply]]
already proposes for a related question.

**`is_pending=2` decoded, 2026-09-04 — a deletion-tracking bucket,
distinct from the 0/7/11 family above.** Profiled the same way: of its
5,039 rows, ~3,694 (73%) have a nonzero `fs_deletion_status` (35, 3, or
10) — and these account for nearly *all* deletion-flagged rows in the
**entire** table (the general breakdown found only 3,850/70/58 rows total
with those exact values across all 2.86M rows). Sampled rows with
`fs_deletion_status=3` directly: every one is a directory
(`metadata_kind=1`) named like a bare git repository (`tag.git`,
`sfsbook.git`, `runc`, `winmux.git`, `reverser.git`, ...) — consistent
with the tree-reorganization activity mentioned earlier this session
(moving/restructuring git repos triggers real directory deletions at
their old locations). The remaining ~27% (`fs_deletion_status=0`) is a
different, smaller population — content files and `.metadata_never_index`
markers (see [[049-snapshots-spotlight-mitigation-cheap-tactics]]), not
deletion-related — so `is_pending=2` isn't perfectly pure, but the
majority signal is clear and concrete: **`is_pending=2` tracks
deletion-in-progress bookkeeping**, unrelated to the creation/upload
lifecycle `0`/`7`/`11` track. This is now the third `is_pending` value
with a real, evidence-backed characterization (11 = pre-registration,
0/7 = post-registration resolved states, 2 = deletion tracking) — only
`6` and `9` (both tiny, single-digit-to-low-teens counts throughout)
remain uncharacterized.

## Task

Evaluate these, roughly in order of effort/risk. Item 1 is done (negative);
its finding promotes a new item 0 above the rest.

0. **New, highest priority given what #1 found: investigate the
   `FPSpotlightIndexer` directly.** `SupportsSearch`/`supportsStringSearchRequest`
   is a red herring (see the Context correction above — it governs
   interactive Finder search, not background indexing, and was never going
   to affect this). The real question: is
   [[049-snapshots-spotlight-mitigation-cheap-tactics]]'s
   `.metadata_never_index` mechanism actually covering whatever tree
   produced a 2.7M-pending/2.86M-total indexer queue — 049 closed as a
   "lower-road alternative," not a full fix, so a gap here wouldn't be
   surprising. Check whether the tree(s) driving this queue (the large
   imports from this session — a large source tree, a Chromium checkout, VTK
   archives, web-platform-tests) actually have `.metadata_never_index`
   applied, and if not, why the existing mitigation doesn't reach them. If
   it can be legitimately extended/fixed, that may resolve both the
   measurement problem (dump reaching the reconciliation section at all)
   and a real, separate, possibly bigger performance problem (2.86M queued
   items is enormous regardless of whether `dump` can see past it).
1. ~~Try `-l/--limit-dump-size` on `dump <domain>` under real load~~ —
   **done, negative**: see Context above. Ruled out; does not solve the
   reliability problem on its own.
2. **WAL-file growth as a *rate* proxy, formalized**: the existing skill
   doc already uses WAL-size growth as a coarse liveness check when dump
   won't respond at all. Consider sampling WAL size at a fixed interval and
   reporting bytes/sec as a standing "how hard is it working right now"
   metric, independent of dump entirely — doesn't give an exact backlog
   *count*, but a rate a human can sanity-check against "is this settling
   or still climbing" without waiting on dump.
3. **Direct, read-only inspection of fileproviderd's own tracking
   database** — higher-risk, higher-reward, needs real research before
   attempting: this session's `sample` output identified the daemon's own
   store as SQLite via Apple's `libprequelite.dylib` under
   `~/Library/Application Support/FileProvider/<instance-uuid>/database/`.
   A direct, read-only `sqlite3` query against that file (if its schema is
   inspectable and stable enough to find a reconciliation-count-shaped
   table/column) could sidestep needing the daemon itself to be free
   enough to answer an XPC request at all. Real risks to resolve before
   trying this for real: (a) undocumented, private schema that could
   change across macOS versions without notice — treat anything learned
   here as version-pinned, not a stable interface; (b) whether SQLite's own
   locking lets a read happen safely while `fileproviderd` holds the
   database open for writes (WAL mode, which this file appears to use per
   its `-wal` suffix, generally *does* allow concurrent readers, but
   confirm rather than assume); (c) this is `fileproviderd`'s private
   state, not ours — treat with the same "read-only, never interfere"
   discipline already standing for the production kopia repository, and
   verify read-only access genuinely can't corrupt or block the daemon
   before ever running a query against a live domain.
4. **A background Monitor loop that self-degrades gracefully**, formalizing
   what this session did by hand: on a dump timeout, fall back to (in
   order) a shorter re-try, then process-identity + crash-log corroboration
   (already scripted ad hoc this session), then the WAL-rate proxy from #2,
   surfacing "confirmed backlog size N" vs. "daemon busy, no reading, but
   confirmed alive and not crashed" as two distinct, clearly-labeled states
   instead of collapsing both into "dump failed."

## Acceptance criteria

This is a proposal issue: closing it means a decision has been made on
which of the remaining options (0, 2-4) is worth building, backed by at
least investigating option 0 (the Spotlight indexer lead) and reporting the
result — not that anything has necessarily been implemented. Option 1 has
already been tried and ruled out (see Context). If option 0 resolves the
Spotlight indexer situation and that alone makes `dump` reach the
reconciliation section reliably, options 2-4 may not be worth pursuing at
all.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Not a criticism of `fileproviderctl` itself — it's an Apple-provided
  diagnostic tool with its own constraints; the goal here is finding a
  measurement path that degrades better under the specific load pattern
  this project's domains produce, not fixing the tool.
