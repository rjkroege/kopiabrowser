---
id: 075
title: "UI keeps showing a domain as mounted after its backing kopia content is gone (deleted snapshot/manifest), with no detection or indication"
status: backlog
priority: medium
type: bug
created: 2026-09-03
updated: 2026-09-03
tags: [ui, domainconfig, rebase, pinned-manifest, staleness]
---

## Goal

When a domain's backing kopia content (a pinned manifest for a historical
mount, or — more generally — the source itself) is no longer present in the
repository, KopiaBrowser's UI must detect and reflect that, instead of
silently continuing to list the domain as a normal, mounted domain
indefinitely.

## Context

Cross-reference: `runbook.md` §1 ("Domain configs... live in the app-group
`UserDefaults`") and §6 (domain reset/recovery); `design.md` §4/Q3 (rebase
mechanism, `conflict.detected` event as existing precedent for surfacing a
repo-side change to the UI) and Q9 (pinned-manifest "Restore from…" domains,
[[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]]). Related
but distinct from [[071-domainmodel-stale-toggle-state]] (which is about the
domains array not re-syncing when a domain is added/removed *externally*
while a window is already open) — this issue is about a domain whose
registration and `DomainConfig` entry are both still perfectly consistent,
but whose **backing content has become unreachable**, with nothing detecting
or surfacing that at all.

**Concrete incident that surfaced this, 2026-09-03**: `DomainConfig` (the
App Group's persisted domain list) listed `"Pictures @ Dec 25, 2024 at
10:14"` — a pinned read-only historical mount, `pinnedManifestID:
a00bf13952e486d4e04c3ec40df6d240`, source `user2@host2:/Users/user2/Pictures`
— as an ordinary, live-looking domain entry. A read-only `kopia` CLI check
found:

```
$ kopia manifest show a00bf13952e486d4e04c3ec40df6d240
error getting metadata for "a00bf13952e486d4e04c3ec40df6d240": manifest a00bf13952e486d4e04c3ec40df6d240: not found

$ kopia snapshot list user2@host2:/Users/user2/Pictures
(empty)
```

Every snapshot for that source — not just the one pinned manifest — has been
removed from the repository, presumably via the `kopia` CLI directly
(outside KopiaBrowser). Nothing in the app detected or indicated this: the
domain sat in `DomainConfig` and (per `Domains.plist`) in FileProvider's own
registration looking exactly like a normal domain, `Connected: false` like
everything else, no error surfaced anywhere the user would see it. It took a
manual, out-of-band CLI investigation (this session) to discover the domain
was dead. It was removed manually as part of this session's work (`--remove-
domain-id` + confirming the resulting `DomainConfig`, per
[[feedback_remove_domain_id_leaves_stale_domainconfig]] — already correctly
kept in sync by the 070/071 fix, so that specific mechanism isn't the gap
here).

**Why "during rebasing" matters**: design.md §4/Q3 describes the one existing
mechanism that already detects a repository-side change and reacts to it —
`gokopiafp.Rebase`/`session.rebaseToLatest`, which runs on every working-set
refresh for a **live, mutable-top** domain and already has a precedent for
surfacing a repo-side event to the UI (`conflict.detected`). A pinned-
manifest read-only domain (Q9's "Restore from…") doesn't rebase in that
sense — it's frozen at one manifest — but `session.open`/any attempt to read
from it would hit the same "manifest not found" error the CLI check above
hit, silently, at whatever layer first tries to resolve it. Two related but
separate gaps to close:
1. **Live domains**: when a poll/rebase discovers the *source itself* is
   gone from the repository (not just advanced past our base, but no longer
   present at all), that's a different case than the LWW conflict path Q8
   already handles, and isn't currently distinguished from "networking
   hiccup, try again later."
2. **Pinned-manifest domains**: there is currently no periodic check at all
   for whether a pinned manifest still exists — the first (and only) signal
   is whatever error surfaces the next time something tries to actually read
   through it, and design.md doesn't currently specify where that error goes
   or whether the UI ever sees it.

## Task

- Decide where a "backing content gone" check belongs for each domain kind:
  a lightweight existence check on `session.open`/poll for pinned-manifest
  domains (parallel to the manifest-cache-refresh mechanism design.md §4/Q3
  already documents for live domains); and, for live domains, distinguishing
  "source vanished entirely" from an ordinary rebase/conflict in whatever
  poll error handling exists today (`session/snapshots.go`,
  `session/rebase.go` per runbook.md's file references).
- Surface the result somewhere the user actually sees it: at minimum, the
  app's domain list should show a distinct, visible state for "this domain's
  backing content is unreachable" rather than looking identical to a healthy
  domain — design.md's `conflict.detected` → app-UI-notice pattern (Q8) is
  the existing precedent to extend, not a new mechanism to invent from
  scratch.
- Decide the UI's recommended action once detected: offer removal directly
  (skip the current manual `kvdump`-then-CLI-then-`--remove-domain-id`
  workflow this session had to do by hand), or at minimum make the broken
  state discoverable without an out-of-band `kopia` CLI investigation.

## Acceptance criteria

- A domain whose backing kopia content (pinned manifest, or — for a live
  domain — the source itself) no longer exists is visibly distinguishable in
  the app UI from a healthy domain, without requiring a manual CLI check.
- Regression coverage: a test exercising `session.open`/poll against a
  pinned manifest ID (or source) verified absent from the test repo asserts
  the resulting error/event is classified distinctly from an ordinary
  transient failure.
- `runbook.md` updated with whatever new detection/log line this adds, per
  design.md §11's preamble stipulation.

## Notes

- This is a **backlog** item, not started this session — filed to capture
  the finding per `always.md`'s "each work-item will start at a clean
  context" convention; the next session picking this up should re-verify
  current `DomainConfig`/live-domain state first rather than assuming this
  write-up's snapshot is still accurate.
- The specific "Pictures" domain that surfaced this has already been removed
  from this machine's `DomainConfig` and FileProvider registration as part
  of this session's separate cleanup — this issue is about the missing
  *detection* mechanism, not that one instance.
