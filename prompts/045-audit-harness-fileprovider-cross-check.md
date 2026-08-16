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
