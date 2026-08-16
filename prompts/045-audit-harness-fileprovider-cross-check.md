---
id: 045
title: "Audit harness: cross-check store.bbolt against FileProvider's own materialized item tree, not just the repository"
status: backlog
priority: high
type: tooling
created: 2026-08-15
updated: 2026-08-15
tags: [audit, childaudit, fileproviderctl, staleness]
---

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
