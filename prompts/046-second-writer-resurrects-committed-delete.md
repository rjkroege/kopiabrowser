---
id: 046
title: "A genuinely-newer manifest from a second writer whose own copy predates a committed delete silently resurrects it"
status: done
priority: high
type: bug
created: 2026-08-15
updated: 2026-08-31
tags: [rebase, tombstone, delete, resurrection, data-loss]
---

## Goal

Stop `rebaseToLatest` from silently re-registering an item that was
correctly deleted and committed on this domain, merely because some other
manifest — genuinely newer by wall-clock `StartTime`, but built from a tree
that predates the delete — later becomes the read handle's "latest".

## Context

Raised by the user's live recollection while verifying
[[044-rebase-does-not-signal-live-enumerator]]'s fix: `alice`, `carol`,
and `random-contacts` under `pim/_people` were visible in Finder, were
deleted there, vanished from Finder — and the delete was never reflected in
the repository; all three (plus the pre-existing five) are back in
`store.bbolt` today. The working assumption during 042/044 (that
`store.bbolt` being internally consistent with the repo meant it was
"correct") did not distinguish "these 8 were always there" from "3 of these
8 were deleted and got silently resurrected."

This is a residual gap in [[034-rebase-resurrects-deleted-item-after-upload-commit]],
not a new mechanism. 034 fixed the case where **our own** read handle lags
**our own** just-committed delete (guarded in `rebaseToLatest` by requiring
`latest.StartTime.After(baseManifestTime)`). That guard has no way to
distinguish a manifest that is genuinely causally descended from our delete
from one that is simply later by wall-clock but was built by a different
writer whose local copy never saw the delete at all — because
`store.CommitSnapshot` purges **every** outstanding tombstone store-wide the
instant **any** commit lands (`gokopiafp/store/store.go`, the
`sortedKeys(s.modified)` loop in `CommitSnapshot`), not just tombstones
related to that specific commit. Once purged, `rebaseDir`
(`gokopiafp/rebase.go`) has no record that a name was ever deleted — an
external tree that still contains it is indistinguishable from a legitimate
new addition.

**Confirmed two ways, both passing (i.e., reproducing the bug) as of this
writing:**

- `gokopiafp/session/rebase_second_writer_resurrection_test.go`
  (`TestSecondWriterResurrectsDeleteCommittedByFirstWriter`): deterministic
  two-client repro — A deletes `alice/` and commits; B (opened before the
  delete, never sees it) makes an unrelated edit to the same directory and
  commits later; A's next ordinary `rebaseToLatest` (no stale-handle race
  needed) resurrects `alice/`.
- `gokopiafp/session/rebase_delete_ordering_fuzz_test.go`
  (`FuzzRebaseDeleteOrdering`): random orderings of {A deletes a candidate,
  A commits, B commits an unrelated edit, A polls/rebases} over 25 steps.
  **52 of 60 seeds reproduce the resurrection** — this is not a narrow race
  window, it is the default outcome whenever a second writer's commit lands
  after a delete-commit and before every subsequent rebase.

**Ruled out** (also empirically, not just by inspection):
`gokopiafp/session/rebase_dirty_sibling_test.go` and
`rebase_continuous_write_poll_race_test.go` — an uncommitted local edit
(single or continuous/concurrent, run under `-race`) to a *different* item
in the same directory does **not** block reconciliation of an unrelated
external addition, and does not itself trigger resurrection. The
resurrection mechanism is specifically about *committed* deletes meeting a
second writer's stale-content manifest, not about local dirty state in
general.

## Task — fixed via [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]] (2026-08-16)

Implemented as manifest lineage tracking, not the time-based purge either
this doc or 047's original text sketched (see 047's Implementation section
for why a wall-clock check structurally can't close this). Every snapshot is
now tagged with the manifest its store base was built from; a tombstone is
kept (never purged on commit) until a reappearing name's manifest can prove,
by walking that lineage chain, that it genuinely descends from the delete's
own capture — otherwise it's blocked and surfaced as `conflict.detected`
(delete-wins), matching this doc's own "safer first pass" suggestion below.
`TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and all 60
`FuzzRebaseDeleteOrdering` seeds are green (previously 52/60 reproduced the
bug). Not yet deployed to the live extension — see 047's Implementation
section; continue treating live deletes as unverified until that lands.

## Task — original (not started, kept for history)

Candidate fix directions (not yet designed in depth — needs its own pass,
same as 034 got):

- Stop purging a tombstone on *any* commit; purge it only once we can prove
  no reachable manifest still needs it — e.g., once a real rebase has
  reconciled against a manifest whose own lineage is confirmed to
  post-date the delete's commit, not just whose `StartTime` is later.
- Alternatively (and probably safer as a first correctness pass, mirroring
  how edit/edit conflicts are already handled): when `rebaseDir` finds a
  name present upstream that this store has a *record of having deleted*
  (even if the tombstone row itself was purged — would need retaining that
  fact longer, e.g. a separate longer-lived "recently deleted" log), treat
  it as a `conflict.detected` event requiring surfacing rather than a silent
  `Added`. Decide the default policy (delete-wins vs. last-writer-wins) —
  today's silent-add is implicitly "recreate-wins," which is very likely
  wrong for a delete.
- Whatever the fix, both `TestSecondWriterResurrectsDeleteCommittedByFirstWriter`
  and `FuzzRebaseDeleteOrdering` must pass (currently failing on purpose, as
  the regression demonstration) before this is considered fixed, matching
  034's own acceptance-criteria pattern.

## Notes

- **This domain is live-vulnerable to recurring right now.** The production
  domain was just recreated (fresh full re-enumeration) as part of verifying
  044, and currently has all 8 `_people` children — including the 3 the user
  already deleted once. Until this is fixed, the *next* time anything is
  deleted in Finder and any other commit lands afterward (including this
  session's own routine debounced auto-snapshots of unrelated edits
  elsewhere in the domain), the same resurrection can recur. Treat further
  live deletes on this domain as unverified until fixed.
- Independent of [[044-rebase-does-not-signal-live-enumerator]]: 044 was
  about a correct `store.bbolt` state never reaching Finder. This is about
  `store.bbolt` itself becoming *incorrect* via rebase. Both were found
  during the same verification pass and can look superficially similar
  ("children that shouldn't be missing/present"), but are opposite-direction
  bugs with different fixes.

## Design Notes, Fixing

- conceptually, there are three trees:
	- the repo's newest snapshot for the domain. Call R
	- the filesystem. Call it F
	- the internal boltdb view of the tree. Call it M
- conceptually... these are bit like git clones. Each one has a series of 
versions. I.e. R1 R2 etc. where given any Ri, Rj, then j>i means Rj is newer.
## Live verification (2026-08-31)

Replicated the precise two-writer mechanism live — not just the simpler
single-session case 047's Implementation section spot-checked on 08-16 —
using the disposable `tools/testsnap.sh`/KopiaTest harness (production "a"
and "Pictures" were taken fully offline for the duration, per this
architecture's single shared repo config; see [[project_live_domain_topology]]
for how that was done and restored):

1. Deleted `media/photo-01.jpg` in the mounted KopiaTest domain (writer A);
   committed as manifest `58b7ba29...`.
2. Ran `kopia snapshot create` directly against the untouched on-disk `$SRC`
   fixture (writer B, bypassing KopiaBrowser entirely) — produced manifest
   `c4857c54...`, timestamped *after* the delete but built from content that
   never saw it (root object identical to the pre-delete pristine manifest).
3. Triggered a poll/rebase (`testsnap.sh refresh`).

Result: the file stayed deleted. `os_log` showed `conflict.detected` for
that exact item (`i35`) — delete-wins, matching the design. No resurrection.
This closes the "broad delete-focused live re-check still outstanding" gap
noted in [[project_046_second_writer_resurrection]].

- fileprovider tells KopiaBrowser  about how the finder tree has changed
	- move, delete, write events
	- each such event has a corresponding Fi, Fi+1, Fi+2, 
	- there may exist a mutation Fh where h > all previous versions
	and none of these mutations have yet been delivered to the KopiaBrowser
- KopiaBrowser must tell finder about changes in the repo not caused by
the finder. Presumably this is what `signalEnumerator is for`. Read Fruitbasket
code example and make note here on how FruitBasket handles the backing repo
- the repo is a Merkle tree
