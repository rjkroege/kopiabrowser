---
id: 044
title: "rebaseToLatest never signals FileProvider's per-container enumerator: externally-added content stays invisible in the live Finder view even after the store registers it correctly"
status: backlog
priority: high
type: bug
created: 2026-08-14
updated: 2026-08-14
tags: [rebase, fileprovider, signalEnumerator, staleness]
---

## Goal

Make externally-added content actually show up in the live Finder view once
`rebaseToLatest` has registered it in `store.bbolt`, instead of staying
invisible until some other, currently-unidentified trigger (or a domain-wide
restart) forces a re-enumeration.

## Context

Found while re-verifying the fix for
[[042-kopia-paths-diff-pim-divergence-not-staleness]] against the live
`rjkroege@adaskin:/a` domain. The user pushed back on a claim that 042's
`pim/_people` gap had "self-healed" — `store.bbolt` did show all 8 real
children (`alice`/`bob`/`carol`/`imessages`/`oscar`/`parents`/
`random-contacts`/`sybil`) fully registered, but a live `ls -a` in
`$_mp/pim/_people` showed only 5: `bob imessages oscar parents sybil`.
`.DS_Store` was also present but is unrelated (pre-dates a `.kopiaignore`
rule; see 042's audit notes). That claim was wrong because it was checked
at the wrong layer — see Findings.

## Findings

Two independent layers hold two different answers to "what are `_people`'s
children," and only one of them is what Finder actually reads:

1. **`store.bbolt`** (`gokopiafp/store`, inspected read-only via `kvdump
   -children i29`): 8 children, matches the repository exactly.
2. **FileProvider's own materialized item tree** (`fileproviderctl dump
   org.liqui.kopiabrowser.provider`, the tool that reflects what's actually
   served to Finder/shell through the mount): `_people` is item `i3616`
   with exactly 5 registered children (`i3981 parents`, `i3983 sybil`,
   `i3988 oscar`, `i3987 imessages`, `i3985 bob`) — `alice`, `carol`,
   `random-contacts` are absent from this tree entirely, matching exactly
   what the user's `ls -a` showed.

`store.bbolt` being correct does not make Finder correct: FileProvider only
re-enumerates a container when it's told to. Tracing the signal path:

- `Session.rebaseToLatest` (`gokopiafp/session/snapshots.go`) calls
  `gokopiafp.Rebase`, then `s.markItemsChanged(res.Updated..., res.Added...)`.
- `markItemsChanged` (`gokopiafp/session/session.go`) only queues IDs into
  `s.itemUpd`, drained exclusively by `drainItemUpdates()` inside
  `snapshotsChanges` (`gokopiafp/session/snapshots.go`) — the `.snapshots/`
  history / upload-badge working-set feed, not the live top-level tree.
- Grepping the whole Swift extension for `signalEnumerator`
  (`app/KopiaExtension/Extension.swift`, 4 call sites) shows every call
  targets `.workingSet` only. There is no call anywhere that signals
  FileProvider's enumerator for a *specific* container (e.g. `_people`'s own
  `NSFileProviderItemIdentifier`) after a background rebase adds or changes
  its children.

So there is currently no code path that tells FileProvider "this directory's
listing changed, re-enumerate it" when `rebaseToLatest` discovers external
content. Whatever previously got `_people`'s `store.bbolt` record to 8
children evidently did so without that signal ever reaching FileProvider —
consistent with the live view staying stuck on whatever it last actually
enumerated.

**Not yet confirmed:** whether `.workingSet` signaling has *any* incidental
effect on live container re-enumeration (Apple's documented semantics
weren't re-verified here), and whether there's some other trigger (e.g.
periodic background maintenance) that would eventually catch this up
without an explicit per-container signal. Both are open questions this
issue's investigation should resolve before choosing a fix.

**Explicitly out of scope for a quick fix: restarting/killing the
extension.** `prompts/runbook.md` §0 documents that killing the Provider
process makes `fileproviderd` treat it as a crash and schedule a "stream
reset" — full domain reconciliation, measured at ~11 hours on a ~100k-item
domain. This domain's store has ~954K records, so that is not an
acceptable way to even test a hypothesis here, let alone a real fix. The
"Reload Extension" graceful path (`DomainModel.reloadExtension`,
`.disconnect`/`.reconnect(reason:options:.temporary)`) is documented as
**not yet empirically confirmed to avoid the stream-reset fallback** —
verify with `fileproviderctl dump` before relying on it for anything on a
live personal-data domain.

## Task — not started

- Confirm exactly what NSFileProviderManager API is needed to signal a
  specific container (`signalEnumerator(for: NSFileProviderItemIdentifier,
  completionHandler:)` against `_people`'s own identifier, most likely) and
  wire it into `rebaseToLatest`'s result handling — likely alongside (or
  instead of) the existing `.workingSet` signal, scoped to the parent
  directories of `res.Updated`/`res.Added` items (probably de-duplicated:
  one signal per distinct changed container, not per item).
- Reproduce this safely first: use the P0 test repository
  (`tools/mkrepo.sh`, `testSource`/`testRepoDir` — the fixture
  `gokopiafp/kopiafp_test.go`'s `openTestRepo` already uses) or a disposable
  `--add-test-domain`, never the live production domain, to drive an
  external snapshot addition through `rebaseToLatest` and confirm today's
  behavior (store updates, live enumeration doesn't) before and after a fix.
- Decide whether the fix belongs in Go (`gokopiafp/session`, exposed through
  the FFI as a new signal/callback the Swift side already polls) or in
  Swift (`Extension.swift`, reacting to the existing `didUpdate`/stats event
  stream) — whichever avoids adding a new FFI surface if the existing event
  channel already carries enough information.
- Once a fix lands, re-verify live: does `pim/_people` (still short 3
  children as of this issue's filing) pick up `alice`/`carol`/
  `random-contacts` without a restart?

## Notes

- Independent of [[042-kopia-paths-diff-pim-divergence-not-staleness]]'s own
  fix (the `rebaseDir` `AdvanceBase`-ordering correction, done): that fix
  makes `store.bbolt`'s own bookkeeping self-healing under interruption, but
  does nothing about getting FileProvider to notice a correct `store.bbolt`
  state. Both are needed for content to actually become visible end-to-end.
- `i29` (`store.bbolt`'s item ID for `_people`) and `i3616`
  (FileProvider's own item identifier for the same logical item) are
  different ID namespaces for the same item — expected, not a bug; noted
  here only because it's easy to mistake for one while cross-referencing
  `kvdump` output against `fileproviderctl dump` output.
