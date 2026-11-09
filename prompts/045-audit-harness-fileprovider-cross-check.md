---
id: 045
title: "Audit harness: cross-check store.bbolt against FileProvider's own materialized item tree, not just the repository"
status: superseded
priority: high
type: tooling
created: 2026-08-15
updated: 2026-11-08
tags: [audit, childaudit, fileproviderctl, staleness]
---

## Closed (2026-11-08): superseded by 120

The user's call: 120 sub-prompt Z's in-extension "Audit Subtree" action
(`enumeratorForMaterializedItems` / `enumeratorForPendingItems`, same `Item`
mapping fileproviderd gets) is more useful than the standalone sqlite tool
and covers this issue's check. Nothing here was built. The restart notes
below stay as reference. Their verified finding (fileproviderd's
`FP_snapshot` table is keyed by our store IDs with real names) is carried
into 120 Z as an optional cross-check source.

## Restart notes (2026-11-08)

Start here. Below this section the history is in order; "Going-forward
proposal (2026-11-03)" is the plan these notes build on.

**State:** not started. The original Task (store.bbolt vs fileproviderd's
item tree, per directory) has no code. `actionaudit` (the 2026-08-16
addendum) is a different, finished tool and stays separate.

**Read first:** this issue's "Going-forward proposal"; 120 "Context" and
"Sub-prompt Z" (it plans the same comparison, from inside the extension);
080 and `gokopiafp/cmd/backlogserver/reconcile.go` (read-only sqlite
access, and why auto-discovery can pick the wrong db); runbook §4 (kvdump
and the live store lock) and §9; design.md §0 terms; `childaudit`'s
`loadItems`/`buildChildren` (store side, with `bolt.Options.Timeout`).

**What changed since 2026-11-03:**
- 124: every r/w session runs in KopiaWriter, so the writer, not the
  Provider, holds `store.bbolt` open (flock). The store is still at
  `Shared.stateDir(for: domainID)`
  (`<App Group>/domains/<id>/store/store.bbolt`, checked on the guest).
  Copy it with `cp` first or
  open it read-only with a timeout.
- The VM (guest `goldenmac.local`, `make vm-fixture`) is the place to build
  and baseline this. Its fixture KopiaTest domain is small (79
  fileproviderd rows) and disposable. 120's sub-prompt Z targets the
  host's production `debugexercise` mount and needs the user's go-ahead
  per session; this doesn't.

**Verified 2026-11-08 on the guest (read-only, on a `cp` of the db):**
- fileproviderd's db for our domain is
  `~/Library/Application Support/FileProvider/<uuid>/database/db` (+ `-wal`,
  `-shm`; copy all three). Tables include `FP_snapshot`, `FS_snapshot`,
  `enumeration_view`, `reconciliation_table`, `tombstone_table`,
  `engine_state`, `jobs`.
- **`FP_snapshot` is the item tree, keyed by our store IDs, unobfuscated:**
  `id`, `parent_id` (BLOBs that cast to text: `i6`, `i5`, …), `filename`
  (real names), `metadata_kind` (0 file, 1 dir, 2 symlink),
  `metadata_is_dataless`, sizes, dates, `content_version`,
  `structural_version`. The root is `NSFileProviderRootContainerItemIdentifier`
  (store `root`), filename `source`; trash is
  `NSFileProviderTrashContainerItemIdentifier`. So the Task's
  "obfuscated `X{N}Y` identifiers" problem does not exist on this route.
- Not yet checked: what `FS_snapshot` and `enumeration_view` hold (likely
  the on-disk side and which containers were enumerated: the "skip
  directories fileproviderd never enumerated" input).
- **"Which db is ours" is still open.** `.../FileProvider/org.liqui.kopiabrowser.provider/Domains.plist`
  lists our domain identifiers (here `B86B1BEB-…`, DisplayName `KopiaTest`)
  but no `<uuid>` dir name, and that identifier does not appear in the db
  or its WAL. Candidates: a link through `engine_state` or another plist;
  else require the db's root children to equal the store's root children
  and fail loudly otherwise.

**Decide with the user before coding:**
1. Standalone tool (`gokopiafp/cmd/fpaudit`, reads a copied sqlite db plus
   a copied store) versus 120 Z's in-extension "Audit Subtree" action
   (`enumeratorForMaterializedItems`, no private db). Recommendation: the
   sqlite tool first. It is read-only, needs no build or deploy, works on
   release builds (no logs; see 109), and the ID mapping is verified. Z
   can call it later.
2. Whether 045 then closes as superseded by 120 Z, or stays as the spec of
   this one check.

**First steps:**
1. On the guest: `.schema` of `FS_snapshot`, `enumeration_view`,
   `engine_state`; find the domain↔uuid link.
2. Write the comparer: for each directory present in both, its children in
   `FP_snapshot` (`parent_id`) vs the store's live (non-tombstoned)
   children. Report `STALE_LIVE`, `GHOST_LIVE`, `META_DRIFT` (as defined
   in the proposal), plus a header with the pending count from
   `reconciliation_table` (refuse or warn when not near 0). Map `root` ↔
   `NSFileProviderRootContainerItemIdentifier`; skip trash and package
   descendants (fileproviderd never sees those, session/package.go).
3. Go tests with a small synthetic sqlite db and store.
4. Baseline on a settled fresh VM fixture: expect zero findings. Then
   provoke the 044 shape (for example, change the source with the CLI,
   `--poll-now`, check before and after the enumerator signal) and see
   that it is reported.
5. Runbook §9 entry; update its stale "actionaudit is not expected to
   pass clean until 047" line while there.

**Constraints:** never run `make app`/`release`/`test-swift*`/`quit-app`
or KopiaBrowser on the host (live release with a mounted domain). Never
recursively `find` a mounted domain. Never open a live `store.bbolt`
without `Options.Timeout`, or a live fileproviderd db other than read-only
on a copy. Use `/usr/bin/log`.

## Summary of existing text (2026-11-03)

- **The ask:** a read-only tool (extend `gokopiafp/cmd/childaudit` or add
  one) that compares each directory's children in `store.bbolt` with what
  FileProvider actually serves (`fileproviderctl dump`). It should flag the
  case where the store is right but the live listing is stale. Run it as a
  standing health check, not by hand.
- **Why:** `childaudit` (`b09641f8`) reported 0 gaps across 220,695
  directories, yet `pim/_people` was missing 3 of 8 children live (044).
  Store-only checks also missed a `make app`-triggered stream reset the
  same day. Both were caught only by reading `fileproviderctl dump`.
- **Open design points in the Task:** map dump's obfuscated `X{N}Y`
  identifiers back to store IDs (`DomainSession.storeID`/`fpID`). Decide
  between a periodic check and an on-demand one. Optionally assert on
  `+ stream reset:` and reconciliation counts after a rebuild.
- **The 2026-08-16 addendum built something else:** `gokopiafp/cmd/actionaudit`
  (`b3336186`), which compares logged mutations (Go `extension-stderr.log`)
  with `SnapshotDiff` between kopia manifests. It also covered the
  Swift-side logging gaps, `PollEvent.Base/Latest`, and `RebaseEvent` on
  every rebase. Its first live run confirmed the 046/047 resurrection
  (thetrove files). Known weaknesses: no point-in-time path resolution,
  count-only rebase check, retention-thinned manifests, and it cannot tell
  other writers apart. runbook.md §9 made it mandatory for write, upload
  and rebase changes.
- **Landed since:**
  - 044 enumerator signalling: `972fd8e3` (2026-08-15), live-verified
    2026-08-30. The specific bug that motivated this audit is fixed.
  - 047 single-writer actor and lineage tombstones: `aaaa0d33`. 046 closed
    on top of it.
  - 034 closed (`0fd3fb50`) after a month-long log audit found zero
    resurrections.
  - 090 attribution logging: done.
  - `backlogserver` (`gokopiafp/cmd/backlogserver/reconcile.go`) reads
    fileproviderd's private sqlite `reconciliation_table` read-only. That
    is 080's technique; see runbook §5.
  - `linkaudit` (`a98805e4`, 116), another targeted audit tool.
- **Status of actionaudit:**
  - 077 (about 95K findings after a crash and storm) is superseded by
    [[120-sanity-check-extension-fileproviderd-communication]] (working
    tree, uncommitted).
  - 109 (actionaudit cannot run on release builds: no Go log, no config
    file under Keychain-only repositories, 095) is still open.
- **Nothing in this issue's original Task has been started.** No tool
  reads `fileproviderctl dump` or fileproviderd's item tables and compares
  them with `store.bbolt`.

## Going-forward proposal (2026-11-03)

- **Fold into 120 rather than building a separate tool.** 120 (consistent
  extension↔fileproviderd responses) is the natural home for this issue's
  check, which compares the store with what fileproviderd materialized.
  The two overlap heavily. When 120 is written, make this issue's
  per-directory child diff one named check inside it. Then mark 045
  superseded, or keep it as the spec for that one check.
  `prompts/120-sanity-check-extension-fileproviderd-communication.md` did
  not exist yet as of this edit. Only 077's Notes link to it.
- **Read fileproviderd's sqlite db, not the `fileproviderctl dump` text.**
  The Task's identifier-obfuscation problem may be obsolete. 080 found
  `reconciliation_table`/`tombstone_table` with real `fp_id` columns, and
  `backlogserver` already opens that db read-only.
  - First step: in that db's `.schema`, find which table holds the
    materialized item tree (per-item parent and filename, keyed by `fp_id`).
    Confirm that `fp_id` equals the store ID that `DomainSession.storeID`
    produces (`"root"` maps to `.rootContainer`).
  - Use `fileproviderctl dump` only as a fallback. It can hang behind the
    Spotlight indexer (080).
- **Solve "which db is ours" first.** `backlogserver`'s auto-discovery
  cannot confirm that a FileProvider `<uuid>` belongs to our domain, and it
  picked a stale db live on 2026-09-14. The audit needs a positive check.
  For example, the db's root children must match the store's root children,
  or the uuid must map to our domain identifier through a fileproviderd
  table. A wrong db must make the audit fail loudly.
- **Minimum viable check, read-only:** for each directory fileproviderd
  has materialized, compare its children with the store's live children for
  the same ID. Report three cases:
  - `STALE_LIVE`: the store has a child that fileproviderd lacks. This is
    the 044 shape.
  - `GHOST_LIVE`: fileproviderd has a child that the store has tombstoned
    or does not have.
  - `META_DRIFT`: name or parent differs for the same ID.

  Skip directories fileproviderd never enumerated. Copy `store.bbolt` with
  `cp` first, or open it with `bolt.Options.Timeout` (see
  `feedback_bbolt_readonly_needs_timeout`). Open the sqlite db `mode=ro`.
- **Fold in the stream-reset assertion.** Add a "did a stream reset or a
  backlog spike happen since the last run" probe, from the dump header or
  `engine_state`. Pair it with the deploy skill's rebuild-while-running
  checks.
- **Expect noise during reconciliation.** Run the check only when
  `is_pending` is near zero. Otherwise it will report in-flight
  differences, the same mistake 077 made with actionaudit mid-storm.
- **Scheduling:** start on demand, with a CLI under `gokopiafp/cmd/` and a
  runbook §9 entry. Only after a clean, understood baseline on a settled
  domain, add it to `backlogserver` as a periodic sample.
- **Obsolete or stale:**
  - The Note "don't start until 044 is verified live" no longer applies;
    044 is done.
  - runbook §9's "actionaudit is not expected to pass clean until 047
    lands" is stale, because 047 shipped. Update it to "expect a clean run
    on a settled domain" when 120 or 109 next touches §9.
  - The Task's "fuzzy-match obfuscated names" concern becomes moot if the
    sqlite route works.
- **How it relates to actionaudit:** the two are complementary and should
  stay separate. actionaudit checks extension log against kopia (did our
  writes land correctly). This check is store against fileproviderd (does
  the system's view match ours). 120 should run both and fill the remaining
  gap: whether each response to fileproviderd agrees with the store at
  reply time. actionaudit's 109 gap (release builds) applies to any
  log-based check in 120 too. The sqlite and store comparison needs no
  logs, so it also works on release builds.

## Goal

Extend (or add alongside) `gokopiafp/cmd/childaudit` a read-only tool that
cross-checks a domain's `store.bbolt` against what FileProvider actually
serves to Finder (`fileproviderctl dump`'s materialized item tree per
container), not just against the kopia repository. Run it as a standing
health check, not just a one-off manual comparison.

## Context

`childaudit` (added in commit `b09641f8`, alongside the
[[042-kopia-paths-diff-pim-divergence-not-staleness]] fix) cross-checks a
store's registered directory children against what their own Base ObjectID
actually contains in the repository. Run against the live domain, it
reported **0 partial-gap findings across all 220,695 tracked directories** —
store.bbolt was clean.

And yet [[044-rebase-does-not-signal-live-enumerator]] found `pim/_people`
visibly missing 3 of its 8 real children in both `fileproviderctl dump` and a
live `ls -a`, at the same time `store.bbolt` had all 8 correctly registered.
`childaudit`'s blind spot is structural: it only ever reads `store.bbolt` and
the repository. It cannot see, and so cannot flag, a directory where the
store is fully correct but FileProvider's own materialized enumeration
simply never got told to re-list — exactly the gap 044 diagnosed and fixed
(`TouchedContainers` / `signalEnumerator`).

This is also the second time in one day (2026-08-15) that store-only
verification produced false confidence: a routine `make app` rebuild while
the extension was running silently replaced the on-disk `Provider.appex`
binary, `fileproviderd` treated it as a crash, and scheduled a full stream
reset (`+ stream reset: yes`, ~380K-entry reconciliation) — discovered only
by reading `fileproviderctl dump` directly, not by anything store-side.
Standing guidance: [[feedback_verify_against_live_mount_not_just_store]].

## Task — not started

- Extend `childaudit` (or add a new tool) to also diff, per directory:
  `store.bbolt`'s registered children vs. `fileproviderctl dump`'s
  materialized children for the same container identifier. Flag any
  directory where the two disagree — the "store correct, live enumerator
  stale" shape 044 found by hand.
- `fileproviderctl dump`'s own identifiers are privacy-obfuscated
  (`X{N}Y` — first/last char shown); the audit needs a reliable way to map
  its output back to real store item IDs (see `DomainSession.storeID`/`fpID`
  in `app/KopiaExtension/DomainSession.swift` for the existing ID-mapping
  convention) rather than fuzzy-matching obfuscated names.
- Decide whether this becomes a periodic/scheduled check (so staleness is
  caught automatically, not just when someone happens to compare an `ls -a`
  against a `kvdump`) or stays a manual on-demand tool.
- Consider whether the same harness should also assert against
  `+ stream reset:` / reconciliation-count fields in `fileproviderctl dump`
  after any extension rebuild-while-running, given the same-day discovery
  that a plain `make app` (not just an explicit kill or Reload Extension) can
  trigger one.

## Notes

- Do not start this until [[044-rebase-does-not-signal-live-enumerator]]'s
  fix is verified live and the domain is healthy again.

## Addendum (2026-08-16): action-vs-diff audit — a different, more direct check

The task above cross-checks static state (`store.bbolt` vs. what
FileProvider serves). This addendum adds an orthogonal, more directly
actionable check: does every FileProvider-requested mutation
(create/modify/delete) actually show up, correctly, in what the kopia
repository's own snapshot history says happened? An item reappearing in a
snapshot diff with **no** logged cause is exactly
[[046-second-writer-resurrects-committed-delete]]'s resurrection signature —
this is the sharpest tool available for catching that bug (and its
single-session variant, [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]])
in the wild.

### Swift logging audit (this addendum's first task)

Every `NSFileProviderReplicatedExtension` / `NSFileProviderEnumerator` entry
point in `app/KopiaExtension/Extension.swift` and `Enumerator.swift`, and
whether it was logged as of commit `e6805ff4`:

| Entry point | File | Logged? |
|---|---|---|
| `item(for:)` | Extension.swift | start only — no done/failed |
| `fetchContents` | Extension.swift | start/done/failed ✓ |
| `fetchPartialContents` | Extension.swift | start/done/failed ✓ |
| `createItem` | Extension.swift | start/done/failed ✓ |
| `modifyItem` | Extension.swift | start/done/failed ✓ |
| `deleteItem` | Extension.swift | start/done/failed ✓ |
| `performAction` (FetchNow) | Extension.swift | entry line only, no per-case done/failed |
| `performAction` (PutBack) | Extension.swift | entry line only — no done/failed at all |
| `performAction` (SnapshotNow) | Extension.swift | entry line + success line, no failed |
| `enumerator(for:)` | Extension.swift | logged (single line, sync) ✓ |
| `invalidate()` | Extension.swift | not logged |
| `DirectoryEnumerator.enumerateItems` | Enumerator.swift | **not logged at all** — the actual per-container listing call, most relevant to 044/045 |
| `DirectoryEnumerator.enumerateChanges` | Enumerator.swift | not logged (intentional no-op, but still a real FileProvider-requested call) |
| `WorkingSetEnumerator.enumerateItems` | Enumerator.swift | logged (start only) |
| `WorkingSetEnumerator.enumerateChanges` | Enumerator.swift | logged, but its `catch` block doesn't log the failure |
| `WorkingSetEnumerator.currentSyncAnchor` | Enumerator.swift | not logged |

Fixed as part of this addendum: `DirectoryEnumerator.enumerateItems` gained
start/done/failed logging (the standout gap — the one enumerator that had
none at all); `item(for:)` and `performAction`'s three cases gained
done/failed logging; `WorkingSetEnumerator.enumerateChanges`'s catch block
now logs the error; `currentSyncAnchor`, `DirectoryEnumerator.enumerateChanges`,
and `invalidate()` each got a one-line addition for completeness.

### Which log the audit tool actually reads

Swift's `extLog` (`os_log`, subsystem `org.liqui.kopiabrowser`) and the Go
stdlib logger (redirected via `kfp_set_log_path` to
`$CONTAINER/logs/extension-stderr.log`) are **different sinks**. Unified
logging also throttles repeated `.info` lines under heavy volume (runbook.md
§2's documented gotcha). The Go log already durably mirrors every mutation
at the store level (`[session] item.create/modify/delete ...` lines,
`session/ops.go`) and carries every stats event. So the audit tool below
reads **only** `extension-stderr.log` — "log the kopia snapshot id at the
point of polling to the same log" means that Go extension log, not unified
logging. The Swift-side logging fixes above are a separate, independent
improvement for human debugging via `log show`, not an input to the audit
tool.

### Snapshot id at the point of polling

`gokopiafp/stats/stats.go`'s `PollEvent` (emitted by `Session.poll()`,
`session/snapshots.go` — the literal `repo.poll` op, driven by
`Extension.swift`'s 15-minute timer / FetchNow action) gained `Base`
(the store's `baseManifest` at poll time) and `Latest` (the newest manifest
ID currently visible for the source) fields.

`RebaseEvent` (emitted by `Session.rebaseToLatest()`, the path that actually
advances the mutable top — invoked from every working-set
`enumerateChanges`, design Q4's "polling for external changes") gained
`PrevManifest`, and is now recorded on **every** successful
`gokopiafp.Rebase(...)` call, not just when `Updated+Added+Removed+Conflicts
> 0`. That gate was itself a real gap: `Rebase` (`rebase.go:91`) advances
`baseManifest` unconditionally even when the root ObjectID is unchanged
(nothing else to reconcile), and previously that transition went completely
unlogged.

### `kopia diff` has no JSON output — corrected approach

Checked directly (`kopia diff --help-full`): the real `kopia diff` CLI has
no `--json` flag, only a text/pager diff or `-f`/`--files` (external diff
command). `kopia/internal/diff` is also unimportable from `gokopiafp` (Go
`internal/` visibility — already hit and documented in
`gokopiafp/cmd/kopia-paths/systemauth.go`'s comment). So this addendum's
"parse kopia diff's json output" is implemented as our own recursive
snapshot-to-snapshot tree diff, `gokopiafp.SnapshotDiff` — the same
content-addressed-pruning pattern `rebase.go`'s `rebaseDir` and
`childaudit`'s `auditOne` already use (`ManifestRoot` + `ReadDir` +
`DecodeDirEntry`, comparing children by name, recursing only into
directories whose ObjectID actually changed).

### `gokopiafp/cmd/actionaudit`

New read-only tool, same conventions as `childaudit`/`kopia-paths`. Parses
`extension-stderr.log` for `stats snapshot`/`stats rebase`/`stats poll`
blocks and the `[snapshot] modified going into upload`/`commit skip` lines
(`createsnapshot.go`), then for each manifest transition in the source's own
`ListSnapshotManifests` history runs `SnapshotDiff` and checks:

- **Own-upload completeness**: a transition matching a `stats snapshot`
  event's diff must contain exactly the paths implied by that upload's
  `modified going into upload` lines (resolved to paths via a `store.bbolt`
  read, same as `childaudit`'s `loadItems`/`buildChildren`). `MISSING`
  (expected, absent from the diff) and `UNEXPLAINED` (present in the diff,
  no matching logged action) are reported separately — `UNEXPLAINED` on a
  path whose last logged action was a delete is 046/047's resurrection
  signature directly.
- **Rebase completeness**: a transition matching a `stats rebase` event's
  diff entry count is checked against `updated+added+removed` (coarser than
  the upload check — per-path IDs aren't threaded through `RebaseEvent` yet;
  noted as future work).

### Mandatory use, and the 047 caveat

`runbook.md` now requires an `actionaudit` run (read-only, safe against the
live domain) before considering any change to the write path
(`session/ops.go`), snapshot upload (`createsnapshot.go`), or rebase/poll
(`rebase.go`, `session/snapshots.go`) verified.

**This tool is expected to report `MISSING`/`UNEXPLAINED` findings against
the live domain today.** It cannot show a clean run until
[[047-single-writer-actor-and-poll-confirmed-tombstone-purge]] is
implemented — the tombstone-purge-on-write race it exists to catch is still
present. A run that finds nothing should be treated with more suspicion than
one that finds the expected 046/047-shaped anomalies.

### Results: first live run, 2026-08-16

Two bugs found and fixed in the tool itself before a trustworthy run was
possible:

- `bolt.Open(..., ReadOnly: true)` for `-store` was missing `Timeout`
  (`cmd/childaudit`'s `loadItems` has one; this copy-paste missed it). The
  live extension holds `store.bbolt` open read-write for its entire process
  lifetime (an exclusive flock), so the first run hung for 30+ minutes with
  near-zero CPU — indistinguishable from slow network I/O without checking
  the actual code path. Fixed, with a direct reproduction test
  (`TestLoadItemsReturnsPromptlyAgainstALiveWriteLock`). See
  [[feedback_bbolt_readonly_needs_timeout]]. Consequence: `-store` cannot
  point at a live domain's actual file while the extension is running at
  all — the workaround is a plain filesystem `cp` of `store.bbolt` to a
  scratch path first (sidesteps bbolt's locking entirely) and pointing
  `-store` at the copy.
- A failed `-store` load aborted the whole run instead of degrading to raw
  `parentID/name` paths (the fallback `resolvePath` already supported).
  Fixed to warn and continue.

**Headline finding, confirmed live, not just in tests:**
`sortme/imported-stuff-to-sort/thetrove/{cookies.txt,hts-log.txt,index.html,hts-cache}`
were deleted cleanly (tombstone=true, correctly captured as `removed` in its
own diff — no `MISSING` finding) in manifest `b02fa4dfb48ef33b80b0a8a19821f005`
(2026-08-16 09:55:37), then reappeared with **zero logged cause** as `added`
in the very next manifest, `433876a6159c33440de4570fa7f6b334` (2026-08-16
11:45:03) — the domain's `baseManifest` as of this writing, i.e. live on the
production domain right now. Both manifests logged `trigger=debounce`. This
is 046/047's exact resurrection signature, found by the tool built to catch
it on its first real run. Recorded in
[[project_046_second_writer_resurrection]].

**The rest of the run's ~180 other findings were not treated as reliable
evidence** and should not be either without re-verifying:
- 162 of 183 logged upload manifests are no longer in the live repository's
  44-manifest retained history at all (kopia retention/thinning over the
  18-day log window) — these produce an uninformative `INFO`
  "thinned by retention" finding, not a correctness signal.
- Several `MISSING`/`UNEXPLAINED` findings among older, still-retained
  manifests look like path-resolution drift, not real bugs: `resolvePath`
  walks the **current** `store.bbolt` snapshot's parent chain for an item id
  logged **days earlier**, and this domain's tree has been heavily
  reorganized/renamed since — a parent id can legitimately resolve to a
  different-looking path today than it had at log time. `SnapshotDiff` and
  the log parser have no point-in-time path resolution; only the most
  recent 2-3 manifest transitions (closest to the audit run itself) are
  trustworthy on this axis without further work.
- Some `UNEXPLAINED added` entries elsewhere in the run may also be
  legitimate content from another real client/tool writing into this same
  kopia repository (`rjkroege@adaskin:/a` is not exclusively written by
  KopiaBrowser), not resurrections — `actionaudit` cannot currently tell
  the difference from log data alone.

Future work, not done here: thread real per-path ids through `RebaseEvent`
(currently coarse count-only `MISMATCH`), and give `resolvePath` a
point-in-time capability (e.g. resolving through the store's own historical
manifest snapshots rather than the current live tree) so older-manifest
findings stop being confounded by tree reorganization.
