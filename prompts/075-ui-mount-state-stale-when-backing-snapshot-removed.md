---
id: 075
title: "UI keeps showing a domain as mounted after its backing kopia content is gone (deleted snapshot/manifest), with no detection or indication"
status: backlog
priority: medium
type: bug
created: 2026-09-03
updated: 2026-11-03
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

## Summary of existing text (2026-11-03)

- **Issue**: a domain whose backing kopia content is gone (pinned manifest
  deleted, or every snapshot of a live source deleted, e.g. via the `kopia`
  CLI) looks the same in the app as a healthy domain. Nothing checks for it
  or shows it.
- **Incident (2026-09-03)**: "Pictures @ Dec 25, 2024 at 10:14" (pinned
  `a00bf139…`). The manifest and every snapshot of
  `user2@host2:/Users/user2/Pictures` were gone. Found only by hand with
  the CLI, then removed with `--remove-domain-id`.
- **Two gaps**: (1) live domains can't tell "source gone entirely" from an
  ordinary rebase or a transient error; (2) pinned domains are never checked
  again, so the first sign is a failed read.
- **Asked for**: a distinct "backing content unreachable" state in the domain
  list, built on the `conflict.detected` → UI-notice precedent (design Q8); a
  one-step way to remove the domain; a regression test that the error is
  classified apart from transient failures; a runbook entry.
- **Work since then, as of 2026-11-03** (from git log and the current code):
  - 070/071 (done 2026-08-31): `DomainConfig` stays in sync with
    FileProvider registration. As the issue says, this is a separate gap and
    did not fix it.
  - 091 (done) and 092 (backlog; subpath fix, commit guard and Unmount UI
    landed in `7f9c95b2`): the domain UI is now
    `SnapshotPickerView`, built from `repo.sources` plus `model.domains`. A
    live domain whose source has no snapshots left still gets a row, because
    it comes from `model.domains`, but nothing marks it as stale. **A pinned
    domain whose manifest is gone gets no row at all.** Its toggle
    (`readOnlyBinding`) only exists on a snapshot row from `snapshot.list`,
    so the app can't show it or remove it, and `--remove-domain-id` is still
    the only way to remove it. `ContentView` has no other domain list.
  - 095/096 (done): the repository connection is Keychain-only and opened
    from memory. This doesn't change the detection logic, but the app can
    already open the repo itself (`listSources`/`listSnapshots`) without the
    extension.
  - 116 (Loss Check and Unmount, `UnmountCheck.swift`): an existing unmount
    confirmation flow that a "remove dead domain" action could reuse or skip.
  - 097 (backlog): a CLI that reports what is mounted and where. It would be
    a natural place for a "backing content present?" column.
  - **Code today, unchanged in the parts this issue cares about**:
    - `session.poll` returns early for pinned sessions. For a live source
      with no snapshots it reports `Count: 0` and lists every known manifest
      as Removed, with no special handling.
    - `rebaseToLatest` returns a plain `errors.Errorf("no snapshots for
      source …")`, which the extension only logs.
    - `repo.open` checks a pinned manifest only on the first hydrate
      (`LoadManifestInfo`). After that it reopens from `store.bbolt` without
      checking.
    - Reads go by object ID, so a pinned domain probably keeps working until
      kopia maintenance garbage-collects its contents. After that, reads
      probably fail as `op-failed` → `.serverUnreachable` (not verified).
    - `Extension.handleGoEvent` only writes `conflict.detected` to the log.
      Despite design Q8, there is still no app-side UI notice to extend.

## Going-forward proposal (2026-11-03)

- **Still valid, not overtaken.** Nothing since 2026-09-03 detects missing
  backing content. The picker rework made the pinned case worse, because the
  orphaned domain now has no row at all.
- **Step 1, app-side check (cheapest, highest value; no extension or FFI
  changes)**: in `SnapshotPickerView`/`DomainModel`, after `listSources()`
  succeeds, compare each `DomainConfig`:
  - live or subpath domain: its source is missing from `repo.sources`, or
    `listSnapshots(source)` comes back empty → mark it **"source has no
    snapshots in the repository"**;
  - pinned domain: its `pinnedManifestID` is missing from
    `listSnapshots(cfg.source)` → mark it **"snapshot deleted"**.
  - Only mark a domain stale after a *successful* listing. A failed or
    unreachable listing must never mark anything stale, following the
    no-guessing rule in `feedback_no_refuse_open_on_heuristic`.
- **Step 2, make orphans visible and removable**: add an "Unavailable
  domains" section, or synthetic rows, to the picker for every
  `DomainConfig` that Step 1 marks stale. Pinned orphans need this most,
  since they have no row today. Give each row a **Remove** button that calls
  `model.removeDomain`. That replaces the manual
  `kvdump` → CLI → `--remove-domain-id` steps. A pinned read-only domain has
  no local edits to lose, so it can skip the 116 loss check. A live domain
  with dirty edits must still go through the loss check first.
- **Step 3, live-domain semantics (Go)**: make "no snapshots for source" in
  `rebaseToLatest`, and `Count == 0 && prev non-empty` in `poll`, return a
  distinct code (e.g. `CodeSourceGone`), not a plain error. Emit a
  `source.missing` event once per transition, to the log and the stats log.
  First decide on purpose what a live domain's next commit should do here.
  Today it would probably create a fresh snapshot whose lineage parent
  points to a deleted manifest, which silently brings the source back. That
  might be the right behavior ("the mount is the backup"), but it needs a
  test and a design.md line either way.
- **Step 4, pinned domains (Go, lower priority)**: on `repo.open` of an
  already-hydrated pinned store, run a cheap `LoadManifestInfo(pinnedManifest)`
  existence check and log `pinned manifest missing` without failing the open
  (the contents may still be readable until GC). Also map a
  content/object-not-found read error to `CodeNotFound`, not
  `op-failed`/`.serverUnreachable`, so fileproviderd doesn't retry it
  forever. That is the same storm risk 074 hit.
- **Defer**: forwarding events from the extension to the app (the
  never-built Q8 UI notice) isn't needed if the app does Step 1 on its own.
  Take it up only if the stale state must show up while the app window is
  closed.
- **Tests**: Go: delete all manifests of a test source → `poll` and
  `rebaseToLatest` return the new code, while a transient listing error does
  not; delete a pinned manifest → the open check logs and the session still
  opens. Swift: a `DomainModel` unit test with mocked sources and snapshot
  lists that classifies stale, healthy, and listing-failed (not stale).
- **Fold in 097**: once Step 1 exists, the 097 CLI can report the same
  classification per domain.
- Before starting, re-check the live `DomainConfig` read-only, using only
  the app's own listing. Don't touch the production repo to set up the bad
  state; set it up in the test repo (runbook §3).
