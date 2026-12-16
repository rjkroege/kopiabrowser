---
id: 195
title: "rebaseToLatest and poll hold the commit slot while they wait on the network: do their reads outside it"
status: open
priority: medium
type: bug
created: 2026-12-16
updated: 2026-12-16
tags: [rebase, poll, commit-slot, network, 191, 047]
related: [191, 047, 034, 043, 126, 142]
---

# rebaseToLatest and poll hold the commit slot while they wait on the network

## What happened (host, 2026-12-16, build 3805, prompts/191 stage B)

With the upload host sent to a listener that never answers
(`tools/t191.sh b`):

| time | |
|---|---|
| 09:04:50 | commit attempt starts; its `snapshot.started` sets off a working-set enumeration (`workingSet.enumerateChanges`), which calls `rebaseToLatest` and waits for the slot |
| 09:06:50 | `upload.state slow` |
| 09:10:50 | the attempt is cut ("upload made no progress"), retry due in 4 min; the slot goes to the waiting `rebaseToLatest` |
| 09:10:50 → 09:18:37 | `rebaseToLatest` sits in `repo.Refresh` against the blocked storage, holding the slot |
| 09:14:50 | retry due; can't start (slot held) |
| ~09:16:20 | the script gives up and removes the block |
| 09:18:37 | the rebase finishes, the enumeration replies, and the retry starts in the same second; it commits |

So on a stalled network any rebase or poll holds up the commit's
retries, the user's "Try again now" / Snapshot Now, and Finder's
working-set reply. The Mac didn't sleep and every timer fired on time.

## Why

`rebaseToLatest` (session/snapshots.go) and `poll` take the debouncer's
slot (`s.deb.acquire()`) first and do everything inside it:

| step | storage | store |
|---|---|---|
| `repo.Refresh(ctx)` | index and format blobs | — |
| `ListSnapshotManifests` | manifest blobs | — |
| latest compared with `baseManifest` / `BaseManifestTime`, subpath checks | — | read |
| `DescendVia` (subpath domains) | directory objects | — |
| `gokopiafp.Rebase` | the new tree's directory objects | **write** (Register, AdvanceBase, tombstones) |

`poll` is the same: listing (storage), then compare with and write
`manifestSet` (store).

The slot exists so that store writes from a rebase and from a commit never
interleave (prompts/047). The network reads are inside it only because
that was the simplest place for them.

The stopgap in 191 (option 1, fix-191-progress): `rebaseToLatest` and
`poll` get a progress watch that cancels them after the stall threshold
(2 min) with no completed storage call. That bounds how long the slot is
held but still costs a commit up to ~2 min per rebase or poll.

## Proposal: read outside the slot, apply inside it

1. **Read (no slot):** `repo.Refresh`, `ListSnapshotManifests`, work out
   `latest`. If `latest` is not newer than the base (the common case:
   nobody else committed), stop without ever taking the slot. Otherwise,
   for a subpath domain, `DescendVia`. These go through the shared read
   handle, which kopia allows from several goroutines; the commit
   refreshes the same handle itself.
2. **Apply (slot):** take the slot, re-read `baseManifest` and
   `BaseManifestTime` from the store, re-run the "latest is newer than
   base" check against them, `Rebase`, release.

`poll` likewise: list outside the slot; inside it, compare and write
`manifestSet` only if `baseManifest` is unchanged since the read,
otherwise skip this round.

### The race this has to survive

Our own commit lands between the read phase's listing and the apply
phase taking the slot. The commit moves `baseManifest` to our new
manifest, so the listing is stale: its latest is older than our base.

- Rebase: the `BaseManifestTime` check (prompts/034, 043) skips a rebase
  onto something older than the base. Re-running it after taking the
  slot is what makes the split safe. Without the re-check, the rebase
  would reconcile against a tree older than our own commit and resurrect
  what that commit deleted (034).
- Poll: a stale listing written to `manifestSet` would drop our
  just-committed manifest, and the next poll would report it "added".
  Hence the base-unchanged condition.

Tests: for both functions, the interleaving where a commit lands between
the read and the apply (a fake repo that commits from inside
`ListSnapshotManifests`'s return, or a hook between the phases).

### What it doesn't fix

`Rebase` reads the new tree's directories from storage *inside* the slot,
interleaved with its store writes. That only happens when another client
really committed. A stall at exactly that point would still hold the slot
(bounded by the 191 watch). Fixing it means loading the tree before
taking the slot, a much bigger change to `gokopiafp/rebase.go`.

The read phase also needs a bound (keep the 191 watch on it), or a hung
rebase still keeps a Finder enumeration waiting.

## Cost

About 60–80 lines across `rebaseToLatest` and `poll`, plus the
interleaving tests. It touches prompts/047's serialization, which has
bitten us before: run the full runbook §10 gate, including vm-merge126
(two writers).
