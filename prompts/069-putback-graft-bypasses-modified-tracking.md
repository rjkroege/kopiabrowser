---
id: 069
title: "Put-back grafts bypass the store's `modified` tracking (Store.Register reuse) — no dirty badge, no crash-safety net, confuses actionaudit"
status: done
priority: high
type: bug
created: 2026-08-28
updated: 2026-08-30
tags: [putback, store, modified-tracking, actionaudit, data-safety]
---

## Goal

Every put-back graft (same-domain `PutBack` and cross-domain `PutBackTo`,
[[063-ui-for-cross-domain-putback-send-extension]]) is silently invisible to
the store's own `modified` tracking, because `opPutBackAccept` grafts via
`Store.Register` — a method designed for a different purpose (lazily
faulting in an already-known base child during ordinary enumeration), not
for registering a genuinely new placement. Fix the classification gap
without breaking the "no re-hash, no re-upload" CleanReuse trick that made
`Register` look like the right tool in the first place.

## Context

Found while running `gokopiafp/cmd/actionaudit` (runbook.md §9) against the
live Archive read-write domain, as due diligence while assessing whether
[[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]],
[[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]], and
[[064-cross-domain-putback-separate-processes-per-domain]]'s shared
still-open "run `cmd/actionaudit` against the live domain" acceptance
criterion could finally be closed, now that 063's app-based Put Back gave
put-back its first real live traffic to check. Read
`gokopiafp/session/putback.go` (`opPutBackAccept`), `gokopiafp/store/store.go`
(`Store.Register`, `Record.Modified()`, `putRecordLocked`), and
`gokopiafp/cmd/actionaudit/parse.go` (what counts as a "logged action").

## Findings (2026-08-28, live)

- Ran (from `gokopiafp/`, `GOMODCACHE=/Users/rjkroege/.go-mod`):
  ```sh
  go run ./cmd/actionaudit \
    -log "$CONTAINER/logs/extension-stderr.log" \
    -config "$CONTAINER/kopia/config" \
    -store "$CONTAINER/domains/7D1896F0-503C-4C5C-B731-4005D4780EC6/store/store.bbolt" \
    -since "2026/08/28 00:00:00"
  ```
  against the live Archive (r/w) domain — scoped to today, so only the 5
  upload batches logged since midnight (most falling inside/after this
  session's put-back testing) were diffed.
- Result: **not clean** — 5 `MISSING`, 3 `UNEXPLAINED`, 0 `MISMATCH`. (An
  unscoped full-history run separately returned 49 missing / 335
  unexplained, but that backlog is dominated by manifests predating the
  extension's log retention entirely — ordinary home-directory paths across
  the domain's full multi-year history, expected per runbook §9's own "not
  expected to pass clean today" framing, and not further chased here.)
- The 3 scoped `UNEXPLAINED` findings line up with today's session's
  timestamps and carry file/directory names distinctive of today's put-back
  testing (`fencer.psd`, `055624.full.pdf`, `rjkroege/Documents/making`) —
  not the pre-existing historical noise.
- **Root cause, confirmed by reading the source, not guessed**:
  `opPutBackAccept` (`gokopiafp/session/putback.go`) grafts the resolved
  item via `s.st.Register(destParent, deJSON)`. `Store.Register`
  (`store/store.go:904`) unconditionally sets `BaseParentID: parentID` (the
  placement it's registering at). `Record.Modified()` (`store/store.go:127`)
  treats a record as unmodified whenever `ParentID == BaseParentID` (and
  `Name == baseName()`, `!Dirty`) — exactly the state `Register` always
  produces. `putRecordLocked` (`store/store.go:417`) computes `Modified()`
  at write time and only inserts into `s.modified` (the `modified` bucket)
  when true — so **every put-back graft is permanently excluded from
  `modified` tracking**, indistinguishable in the store's own bookkeeping
  from "this item was already here all along."
- Consequences of not being in `modified`:
  - `createsnapshot.go` only logs `[snapshot] modified going into upload`
    for records in `modified` — a graft is silently absent from that log,
    which is exactly what makes `cmd/actionaudit` (which correlates diffs
    against precisely that log line) report it as `UNEXPLAINED`, even
    though the graft is legitimate.
  - Stats `DirtyCount`/`store` events never see it.
  - `Item.isUploaded` (Swift, `!(ffi.dirty ?? false)`) is `true` immediately
    at graft time, before the destination domain's own next real snapshot
    has actually captured this placement — bypassing design.md's "Eviction
    safety" protection (meant to stop the OS from evicting/discarding
    something not yet durably captured). The underlying *content* is safe
    either way (it's already a durable repository object, referenced by
    ObjectID — reification just re-fetches bytes), so this is not raw data
    loss, but the record's *placement* in the destination's own snapshot
    history is not yet durable, and nothing marks it pending.
  - If the extension process is killed (not gracefully closed) before the
    graft's `s.deb.schedule()`-armed snapshot actually runs, crash-reconcile
    (design.md §5.2) has nothing to find for it — no dirty flag, no delta
    content file — so there is no retry/recovery signal if that snapshot
    never ends up happening for some other reason (e.g. the domain is
    removed before any further edit triggers one).
- **Not (yet) confirmed to be an actual upload failure**: the diffs show
  today's grafted paths DID appear correctly in the real, committed kopia
  manifests — the overlay's per-directory listing evidently still walks
  live `ChildrenOf` regardless of the parent directory's own `Modified()`
  status (the same mechanism ordinary create/delete under a Clean directory
  already depends on). So today's specific grafts were not lost. The risk
  is the narrower crash/no-further-edit window described above, plus the
  permanent loss of stats/eviction-safety/audit-cleanliness for every
  put-back ever done.

## Task

- [x] Decide the fix shape: either `Store.Register` shouldn't be reused for
      grafts at all (it exists for a semantically different case — a new
      `Store.Graft`-style method may be cleaner), or it needs a
      variant/flag that forces the resulting record into `modified` without
      changing its Base-driven CleanReuse behavior (the "no re-hash" trick
      must be preserved — only the tracking classification is wrong).
      **Done**: new `Store.Graft` (`gokopiafp/store/store.go`) — same shape
      as `Register` but leaves `BaseParentID` empty (never a real store item
      ID) instead of pinning it to the destination placement, so
      `Record.Modified()` reports true (design.md §5.2's "Moved/renamed"
      shape) while `Base` still carries the ObjectID for the uploader's
      `HasDirEntryOrNil` short-circuit. `opPutBackAccept`
      (`gokopiafp/session/putback.go`) now calls `Graft`, not `Register`.
      Also fixed `Store.Delete` to treat `BaseParentID == ""` as "no real
      prior placement to mask" (delete outright) rather than planting a
      tombstone at a parent ID that names nothing — a store leak a
      delete-before-first-snapshot graft would otherwise hit.
- [x] Add a regression test asserting a grafted record IS present in
      `Store`'s `modified`/`DirtyCount` accounting immediately after
      `opPutBackAccept`, and that the next snapshot logs a real
      `[snapshot] modified going into upload` line for it.
      **Done**: store-level `TestGraftTracksAsModified`,
      `TestGraftClearsModifiedAfterCommit`, `TestGraftRejectsCollidingName`,
      `TestGraftUnknownParentRejected`,
      `TestGraftDeleteBeforeSnapshotDoesNotLeakTombstone`; session-level
      extensions to `TestPutBackGraftsWithoutMaterialization` asserting
      `DirtyCount`/`Modified()` right after accept and the real log line
      naming the grafted item. All green (`go test ./...`).
- [x] Re-run `cmd/actionaudit -since <session start>` after the fix against
      a fresh live put-back to confirm today's specific `UNEXPLAINED` shape
      no longer recurs.
      **Done, 2026-08-30**: see Notes below.
- [x] Decide whether this also affects eviction-safety enough in practice
      to warrant its own dedicated test (mirroring
      `EvictionSafetyTests.swift`'s existing pattern) for a freshly-grafted
      item specifically.
      **Decided yes, added**: `TestFreshGraftIsSafeToEvictBeforeItsOwnSnapshot`
      (`gokopiafp/session/eviction_test.go`) — confirms a fresh graft still
      reports `dirty=false` (Finder may evict it) and that this is genuinely
      safe: `content.ensure` reifies correct bytes with no snapshot of the
      destination domain ever having captured the placement, because the
      content was already a durable repo object before the graft. Only
      placement durability was ever pending, not data.

## Acceptance criteria

- [x] A put-back graft (same-domain `PutBack` or cross-domain
      `PutBackTo`/063's app flow) is tracked in the store's `modified` set
      until its destination domain's next real snapshot actually captures
      it, then clears — verified by a Go test, not just live inspection.
- [x] `cmd/actionaudit` run against a live domain immediately after a fresh
      put-back shows no `UNEXPLAINED` finding for the grafted path.
      **Verified live 2026-08-30** — see Notes.
- [ ] [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]],
      [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]],
      and [[064-cross-domain-putback-separate-processes-per-domain]]'s
      shared "run `cmd/actionaudit` against the live domain" acceptance
      criterion is revisited once this fix lands — none of them should be
      closed on the strength of today's run, which found exactly this gap.
      Left unchecked deliberately: this is those *other* issues' criterion
      to close, not this one's — flagging here only that the blocker this
      note refers to is now cleared.

## Notes

- Found purely by running the mandatory-before-verifying-write-path-changes
  tool (runbook.md §9) as due diligence while assessing whether related
  open issues could be closed — not something the user reported
  experiencing as a symptom.
- Distinct from [[046-second-writer-resurrects-committed-delete]]/
  [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]'s
  tombstone-purge race — this is a different root cause (a store
  classification gap specific to put-back's reuse of `Register`), even
  though both surface via the same tool's `UNEXPLAINED` category.
- Affects every put-back ever performed, not something newly introduced by
  063's app-based flow — `opPutBackAccept`/`Store.Register` predate that
  issue (from [[064-cross-domain-putback-separate-processes-per-domain]]);
  063 simply produced the first live traffic that happened to get checked
  with `-since` scoping precisely enough to catch it.
- Priority `high`: not because content is at risk (it isn't, per the
  Findings above), but because it silently invalidates `cmd/actionaudit`'s
  usefulness for exactly the class of write this project treats as most
  failure-prone (design.md's Q8 conflict-handling and the 046/047 history),
  and removes eviction-safety's protection for a class of item the design
  explicitly meant to cover.

## Live verification (2026-08-30)

- Deployed via `make app` + a graceful `--reload-domains` reload — the
  running `Provider.appex` was bound to a stale DerivedData build location
  (runbook.md's documented gotcha), so both `app/build/Debug` and the
  DerivedData copy were rebuilt (`xcodebuild build-for-testing -scheme
  KopiaBrowserTests`) before quitting and relaunching the app fresh so
  `--reload-domains` actually fired. `fileproviderctl dump` confirmed
  `stream reset: no` both immediately after reload and after the put-back
  below — no storm triggered.
- This was also the first live deployment of prompts/046/047's fix (already
  merged into this branch's `gokopiafp` source since 2026-08-16, never
  previously deployed) — see
  `~/.claude/.../memory/project_047_single_writer_actor.md`.
- Performed one real put-back through the app's File menu:
  `scans/scan 2.jpg`, from the "Pictures @
  Dec 25, 2024" pinned domain into the live r/w domain (`app-process
  category=="putback"` log confirms the timing: 05:37:09).
- **`cmd/actionaudit` must be given `-source`** against this shared
  single-repository setup — omitting it (as the original 069 investigation's
  own example command line did) makes `ListSnapshotManifests` return the
  *entire* repository's manifest history across every source ever connected,
  so "the manifest immediately preceding this one" becomes essentially
  random instead of the same source's actual previous snapshot. First
  attempt without `-source` produced 76 UNEXPLAINED findings that were
  nonsense (dotfiles, unrelated home-directory paths) — diffing against a
  different source's unrelated manifest that merely happened to be
  chronologically adjacent repository-wide. Re-run with
  `-source "rjkroege@adaskin:/a"` was clean.
- Result: `[snapshot] modified going into upload` now logs both the grafted
  file AND its newly-created parent directory (`dirty=false` for both) —
  this line did not exist at all for grafts under the old `Register`-based
  code. `kopia diff` between the pre/post manifests shows exactly those two
  entries (`added directory ./scans`, `added file
  ./scans/scan 2.jpg`), ground truth.
  `cmd/actionaudit` (properly `-source`-scoped): **0 UNEXPLAINED, 0
  MISMATCH**. It did report 1 MISSING, but that's a `-store`-unavailable
  artifact — the live extension holds `store.bbolt` open with an exclusive
  flock for its process lifetime, so path resolution fell back to raw
  `parentID/name` (`"i18/scan 2.jpg"`), which can never
  match the diff's real path; confirmed via the `kopia diff` cross-check
  above, not a real gap.
- Side finding, unrelated to this fix: the domain UUIDs referenced in this
  issue's own Findings section above (`7D1896F0-...` for "Archive r/w") and
  in a background reconciliation-storm watcher script were **stale** — that
  domain's own store hadn't advanced since 2026-08-28, and it's no longer in
  `DomainConfig` at all. The actually-live domains today are different UUIDs
  (`8DF6CB0A-...` "a", `26FB83F8-...` "Pictures @ Dec 25, 2024"). Watcher
  fixed; full detail in
  `~/.claude/.../memory/project_live_domain_topology.md`.
