---
id: 044
title: "rebaseToLatest never signals FileProvider's per-container enumerator: externally-added content stays invisible in the live Finder view even after the store registers it correctly"
status: fixed
priority: high
type: bug
created: 2026-08-14
updated: 2026-08-30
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

## Task — fixed in code 2026-08-15, live verification still outstanding

Landed in `972fd8e3` ("gokopiafp+app: signal FileProvider's per-container
enumerator on rebase (issue 044)"):

- `gokopiafp/rebase.go`: `Rebase` now computes and returns
  `RebaseResult.TouchedContainers` — the live-tree directory IDs whose
  listing actually changed (child added/removed/updated), de-duplicated.
- `gokopiafp/session/session.go` + `snapshots.go`: `rebaseToLatest` calls
  `s.markContainersTouched(res.TouchedContainers...)`; `workingSetChanges`
  drains them into `WorkingSetChanges.TouchedContainers`, carried over the
  existing `workingset.changes` FFI op (no new FFI surface needed — this
  answers the Task's open "Go vs Swift" question: threaded through the
  event channel Swift already polls).
- `app/KopiaExtension/Enumerator.swift:102-111`:
  `WorkingSetEnumerator.enumerateChanges` calls
  `NSFileProviderManager(for:).signalEnumerator(for: DomainSession.fpID(id))`
  once per touched container, alongside (not instead of) the existing
  `.workingSet` signal.
- Reproduced and covered against the real P0 fixture, not the live domain:
  `gokopiafp/session/touched_containers_test.go` (end-to-end through the
  exact JSON boundary Swift decodes) and `rebase_dirty_sibling_test.go`
  (a locally-dirty sibling doesn't suppress the signal for an unrelated
  external addition in the same directory).

**Live-verified 2026-08-30.** Domain ID re-resolved fresh
(`017E977D-2734-4082-8631-F796EF9A70A0` — the old ID from this issue's
filing had churned, as [[project_live_domain_topology]] warned it would;
confirmed against `fileproviderctl dump`'s obfuscated identifier, not
assumed). Confirmed the *running* `KopiaExtension.framework` (built
2026-08-30 06:53, currently loaded by both live `Provider.appex` processes)
actually contains the fix (`strings` showed `markContainersTouched`,
`drainContainersTouched`, and the exact log format string
`"workingSet.changes: signaling %ld touched container(s)"`) before trusting
any live behavior to it.

Baseline: `pim/_people` still showed exactly the same 5 children as at this
issue's original filing (`bob`/`imessages`/`oscar`/`parents`/`sybil`,
still missing `alice`/`carol`/`random-contacts` — that specific historical
gap is unrelated to this fix and was not separately investigated here).
Attached `log stream` (category `extension`) and a `tail -f` on the Go
stats log *before* any change, per the runbook's "log show gotcha" (a
post-hoc `log show` can silently drop lines under volume).

A genuine external addition landed at the source (not synthetically driven
through the local `kopia` CLI against the production repo, which
[[always.md]] restricts to read-only inquiry — `/a` is independently
written by other real tools per prompts/045, so a natural external change
was simply waited for). The next scheduled poll caught it cleanly:

```
stats poll {"count":36,"added":1,"removed":1,...,"base":"ecfe2813...","latest":"2a7bad77..."}
stats rebase {"prevManifest":"ecfe2813...","manifest":"2a7bad77...","updated":2,"added":1,"removed":0,"conflicts":0}
workingSet.changes: +3 -0
workingSet.changes: signaling 3 touched container(s)
```

Immediately after, `ls -a` on the live mount's `pim/_people` showed the new
`puddle.md` — appeared with **zero** restart or manual "Reload Extension",
and `fileproviderctl dump` confirmed `stream reset: no` across all three
domains' reconciliation entries at the time. This is the exact acceptance
criterion from this issue's Task section, satisfied end-to-end on the real
production domain, not just the P0 fixture.

Reconfirmed along the way, already known (`cmd/actionaudit/main.go:403-409`
and its `TestLoadItemsReturnsPromptlyAgainstALiveWriteLock` regression test
already document and handle this — not a new finding): **`kvdump` cannot
read a live domain's `store.bbolt` while the domain is actively mounted**
— `session/store.go` opens it with an exclusive (non-`ReadOnly`)
`bolt.Options{Timeout: 5*time.Second}` for the entire life of the session,
so a concurrent `ReadOnly` open just times out with an error rather than
hanging. `kvdump` itself has no such `Timeout` guard (`cmd/kvdump/main.go`
passes a plain 3s `Timeout`, same posture, so it also fails fast rather
than hangs — it simply cannot succeed while the domain is live either way).
Confirms the store side of a live investigation has to go through the
extension's own stats log (`rebase`/`poll` events already carry
`updated`/`added`/`removed` counts) rather than `kvdump`, for as long as
the domain stays mounted.

## Notes

- The unconfirmed questions from the original filing (whether `.workingSet`
  signaling has any incidental effect on live re-enumeration; whether some
  other background trigger would eventually catch this up) were never
  separately resolved — the fix sidesteps them by signaling the specific
  container explicitly rather than relying on either.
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
