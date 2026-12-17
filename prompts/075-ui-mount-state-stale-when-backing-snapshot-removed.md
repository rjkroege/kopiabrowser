---
id: 075
title: "UI keeps showing a domain as mounted after its backing kopia content is gone (deleted snapshot/manifest), with no detection or indication"
status: done
priority: medium
type: bug
created: 2026-09-03
updated: 2026-11-09
tags: [ui, domainconfig, rebase, pinned-manifest, staleness]
---

## Status (2026-11-09): done

Merged to main as 3d0429b4 (2026-11-05). Closed with Remaining 3 (picker keeps
a deleted snapshot's row), 4 (deleted subpath not classified as gone) and 7
(second mount of one source refused) still open; see "Remaining" and the VM
check below. Filed as 142.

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

nb: maintenance runs so snapshots can go away

  - **Answer (2026-11-05):** agreed, this is a normal event, not a rare one.
    Retention (`kopia snapshot expire`, run by maintenance and by any
    `snapshot create`) deletes old manifests, and a later full maintenance
    GCs their contents. A pinned mount of an old snapshot is exactly what
    retention removes first. The design treats "backing content gone" as an
    expected state with its own UI row and a Remove button, not as an error.
    It also means the check must run on every app listing, not once.

- **Incident (2026-09-03)**: "Pictures @ Dec 25, 2024 at 10:14" (pinned
  `a00bf139…`). The manifest and every snapshot of
  `user2@host2:/Users/user2/Pictures` were gone. Found only by hand with
  the CLI, then removed with `--remove-domain-id`.
- **Two gaps**: (1) live domains can't tell "source gone entirely" from an
  ordinary rebase or a transient error; (2) pinned domains are never checked
  again, so the first sign is a failed read.

live domain is r/w? or a r/o mount?

  - **Answer (2026-11-05, from the code):** both. "Live" here means *not
    pinned* (`pinnedManifest == ""`); read-only is a separate flag.
    `poll` and `rebaseToLatest` return early only for pinned sessions
    (`session/snapshots.go`), so a live read-only mount polls and rebases
    exactly like a live r/w one. Consequences:
    - Detection (Steps 1 and 3) is the same for live r/o and live r/w.
    - The "next commit resurrects the source" question (Step 3) applies only
      to live r/w. A live r/o mount can never commit, so for it "source
      gone" is final, the same as a pinned mount.
    - Removal: a live r/o or pinned mount has no local edits, so Remove can
      skip the 116 loss check. A live r/w mount with dirty edits must go
      through it.

- **Asked for**: a distinct "backing content unreachable" state in the domain
  list, built on the `conflict.detected` → UI-notice precedent (design Q8); a
  one-step way to remove the domain; a regression test that the error is
  classified apart from transient failures; a runbook entry.
- **Work since then, as of 2026-11-03** (from git log and the current code):
  - 070/071 (done 2026-08-31): `DomainConfig` stays in sync with
    FileProvider registration. As the issue says, this is a separate gap and
    did not fix it.
  - 091 (done) and 092 (backlog; subpath fix, commit guard and Unmount UI
    landed in `1592c656`): the domain UI is now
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

create a new local throw-away kopia repo for these tests. do not interfere with the
production repo.

pre-step: provide a mechanism to tell the kopiabrowser to (temporarily) use the throw-away
kopia repo instead of the production repo. possibly this already exists.

  - **Pre-step findings (2026-11-05, checked in code): no safe mechanism
    exists.**
    - `--add-test-domain` (`KopiaBrowserApp.swift`) calls
      `DomainModel.connect(storagePath:)` → `attachRepository` →
      `RepositoryStore.save`. That writes the **one** repository record
      (service `org.liqui.kopiabrowser.repository`, synchronizable by
      default). It would replace the production connection on this Mac and,
      through iCloud Keychain, on the user's other Macs. Every existing
      domain would then look up its source in the test repo. Do not run it.
    - In a Release build it does nothing: `RepositoryPolicy` refuses
      `filesystem`, so the save never happens. The live deploy is Release
      (`dist/export`, rev `a99bc5c5`).
    - The test twin service `org.liqui.kopiabrowser.repository.test` exists
      but is selected only when `Shared.isRunningTests` (XCTest loaded). The
      extension (`DomainSession.swift:89`) and the app both resolve the
      repository only through `RepositoryStore.openSpec()`: one record, no
      per-domain choice.
    - The sandbox exception for `/tmp/kopiabrowser-testrepo/` is in the
      Debug `Provider.entitlements` only, not in the release variant.
    - Domain list: one `domains` key in the App Group defaults, shared by
      every domain.
  - **Options** (user to choose; see the session log 2026-11-05):
    1. **Go + Swift unit tests only, no live mount.** Steps 3/4 are Go code
       tested against a `tools/mkrepo.sh` repo (private sources, like the
       existing committing tests). Step 1's classifier is a pure function
       tested with mocked source/snapshot lists. No app change for
       isolation. Live check of Steps 1/2 then needs option 2 or 3.
    2. **The VM** (guest macOS 26.6.2, used for 095). Fully separate
       Keychain, App Group and fileproviderd. Must confirm the guest isn't
       signed in to iCloud Keychain with the same Apple ID, or the test
       record syncs back.
    3. **A "test profile" in Debug builds.** A launch flag/defaults key that
       switches the Keychain service to the `.test` twin
       (non-synchronizable) and the domain list to a separate key; the
       extension learns the profile from the domain (e.g. an ID prefix),
       since fileproviderd launches it without arguments. Costs: real code in
       the repository-resolution path, and the host's live Release deploy
       would have to be replaced by a Debug build while testing.

- **Fold in 097**: once Step 1 exists, the 097 CLI can report the same
  classification per domain.
- Before starting, re-check the live `DomainConfig` read-only, using only
  the app's own listing. Don't touch the production repo to set up the bad
  state; set it up in the test repo (runbook §3).

## Implementation (2026-11-05)

> **Merged to main (2026-11-05)** from branch `075-backing-content-gone-wip`.
> The live check ran in the VM ([[123-vm-test-tooling]]); results are in
> "Live check in the VM" below. Go and Swift unit tests pass (Swift on the
> VM guest, `make vm-test-swift`). The issue stays in-progress for
> Remaining items 3–6.

**Decisions (user, 2026-11-05):**
- Testing: unit tests now (Go against the fake repo, Swift classifier with
  plain inputs); live check later in the VM. No test-profile code in the app.
- A live r/w mount whose source has no snapshots left keeps committing; its
  next snapshot recreates the source (recorded in design.md Q8).

**Done, not yet built into the app or checked live:**
- Step 3 (Go): `gokopiafp.ErrNoSnapshots`, `session.ErrSourceGone`,
  `PollResult.sourceMissing`, `session/backing.go`. A successful listing with
  no snapshots marks the domain; a failed listing never does. The state is a
  store meta key (`backingMissing`), reported once per transition by log,
  `stats backing` and a `source.missing`/`source.restored` event. The
  working-set feed no longer logs "rebase to latest failed" for it every
  time.
- Step 4 (Go): `checkPinnedBacking` on every reopen of a hydrated pinned
  store (never fails the open). A first open with nothing to hydrate from
  returns `backing-gone`. A read of a collected object returns `kfp_read` −6
  or `content.ensure` `backing-gone`, not the generic I/O / `op-failed`.
- Swift extension: `backing-gone` and `read--6` → `.cannotSynchronize`; the
  events are logged.
- Steps 1/2 (app): `KopiaBrowser/BackingCheck.swift` (pure classifier, added
  to the app target) and an **Unavailable** section in `SnapshotPickerView`
  with Remove. It re-lists whenever the app becomes active. Pinned and
  read-only domains are removed directly; read-write ones go through the
  Loss Check.
- Tests: `session/backing_test.go` (5 tests, fake repo); `go test ./...`
  green. Swift: `BackingCheckTests` (in `DomainModelTests.swift`) and two
  cases in `ExtensionErrorMappingTests`. These are **not run yet**: every
  `make test-swift*` target runs `quit-app`, which stops while the live
  Provider runs. The classifier logic was compiled and run standalone with
  `swiftc` (same cases, all pass). The picker and extension edits only had
  a syntax check (`swiftc -parse`).
- runbook §2 "Backing content gone", §5 `backing` stats kind, §7 codes.

**Remaining:**
1. ~~Decide E2~~: done. Commits are blocked once the source's contents are
   collected (see case E2).
2. ~~Swift unit tests~~: pass on the VM guest (`make vm-test-swift
   ARGS=--fixture`, 2026-11-05): KopiaExtensionTests 158 (1 skipped: the
   source-scan test, no source tree on the guest), KopiaBrowserTests 81,
   including `testBlockedCommitsRefineSourceMissing`. Nothing ran on the host.
3. Picker: the snapshot rows of an expanded source keep a deleted snapshot
   (with its switch on) after a re-list (case B).
4. Not covered: a subpath domain whose subpath was deleted in the latest
   snapshot (rebase fails in `DescendVia`; not classified as gone).
5. The "failed listing marks nothing" path wasn't exercised live (case G).
6. 097 can reuse `BackingCheck` once it exists.
7. ~~Separate issue~~: filed as
   [[125-restore-domain-refused-beside-live-mount]].

## Live check in the VM (2026-11-05)

Setup: guest `goldenmac.local` (macOS 27.2, not signed in to iCloud,
checked by `guest-icloud-check.sh` before every step). Debug build of this
branch, built on the host into `build/vm` and deployed with `make
vm-deploy`. Repository: the synthetic P0 repo on the guest
(`/tmp/kopiabrowser-testrepo`, `make vm-fixture`), never the production repo;
the host's domains were unmounted by the user throughout. Repo changes went
through `make vm-kopia` (the deployed kopia CLI, v0.23.2 fork build
3e8ecf24). UI actions and checks used AppleScript on the guest (a row helper
that reads each picker row's texts and clicks its button or switch).

Sources and domains:

| Source (under `test@kopiabrowser:/tmp/kopiabrowser-testrepo/`) | Snapshots | Domain |
|---|---|---|
| `source` (the P0 fixture) | 3, plus the mount's own commits | `KopiaTest`, live read-write (`--add-test-domain`) |
| `src-ro` | 2 (`ac6ea50d`, `7eccf3bf`) | `LiveRO`, live read-only (`--add-domain … --read-only`) |
| `src-pin` | 2 (`f08a25b7` old, `4862207e` new) | pinned to `f08a25b7`, via the picker's "Mount read-only" switch |
| `src-gc` | 2 (`9042cb05` old has `never-read.bin`) | pinned to `9042cb05`, via the picker |
| `src-gc2` | 2 (`92ac1f05` old has `stale-index.bin`) | pinned to `92ac1f05`, via the picker |

Each older pinned snapshot held a file of random bytes that no other
snapshot references, so full maintenance really collects it.

Cases (✅ as designed; ⚠️ found a problem):

- **A. Baseline.** All domains mounted and serving files; no Unavailable
  section in the picker. ✅
- **B. Pinned manifest deleted, source still has snapshots**
  (`snapshot delete f08a25b7`, then the app brought to the front). The
  picker shows an Unavailable section with "src-pin @ …: Snapshot deleted
  from the repository", the "files may still open until maintenance" text
  and one Remove button. ✅ The mount kept serving the already-downloaded
  `shared.txt`. ⚠️ The expanded `src-pin` source row still listed the
  deleted snapshot, switch on (cached snapshot rows; Remaining 3).
- **Step 4. Reopen check on a hydrated pinned store**
  (`--reload-domains`, then `--poll-now` to restart the Providers). Logged
  `backing missing: pinned … manifest="f08a25b7…"`, `stats backing
  {"what":"pinned",…,"missing":true}`, the `source.missing` event and the
  Swift `BACKING MISSING` line; the session still opened (graceful=true). ✅
- **C. Read of content that maintenance collected.**
  - First try (`src-pin`): `maintenance run --full --safety=none` only
    marked the contents deleted, and the read still worked. After more
    passes it still read fine: the extension's prefetch cache already had
    the bytes from an earlier read (`stats prefetch … "op":"hit"`). Not a
    bug, but such a file stays readable after GC.
  - `src-gc`, a never-read file: ⚠️ the read failed as
    `op-failed: … error getting cached content from blob …: BLOB not found`,
    not `backing-gone`. The extension's index still listed the collected
    content, so the read failed on the pack blob, which `isContentGone`
    didn't cover. **Fixed** (`readRetryingMissingBlob`, session/backing.go):
    on a missing pack blob, refresh the index and retry once; a blob that
    maintenance only moved reads fine, a collected one then fails as gone.
    Covered by `TestMissingBlobRefreshesIndexAndRetries`,
    `TestMissingBlobAfterRefreshIsBackingGone` and
    `TestTransientReadErrorIsNotBackingGone`.
  - After the fix, `src-gc` (fresh Provider, current index):
    `backing-gone: … content 5013ac87… not found`. ✅
  - After the fix, `src-gc2`, the stale-index path in one running Provider
    (session opened, then the snapshot was deleted and collected, then the
    read): `pack blob missing, refreshing the index and retrying`, then
    `content gone from the repository`, then `backing-gone`. ✅
  - fileproviderd: one fetch attempt per read with `.cannotSynchronize` (two
    with the old `.serverUnreachable`), and no retry in the next 2–3
    minutes. No storm. `cat` sees "Operation timed out" (ETIMEDOUT) in both
    cases. Finder's presentation wasn't checked.
- **B2. Pinned domain whose source has no snapshots left** (also deleted
  `4862207e`). Still listed as "Snapshot deleted"; Remove removed the domain
  at once (no dialog), the CloudStorage folder went away, and the `src-pin`
  source row disappeared. ✅
- **D. Live read-only source gone** (deleted both `src-ro` snapshots,
  `--poll-now`). Logged `backing missing: source …src-ro`, `stats backing`,
  the `source.missing` event. Picker: "LiveRO: Source has no snapshots in the
  repository" with the read-only text ("can't recreate the source. Nothing is
  lost"). Remove removed it at once, with no sheet; gone from the domain list
  and CloudStorage. ✅
- **E. Live read-write source gone** (deleted every `source` snapshot,
  `--poll-now`). Logged `backing missing: source …source`. Picker:
  "KopiaTest: Source has no snapshots…" with the read-write text ("the next
  edit … recreates the source. Remove runs the Loss Check first"). Remove
  opened the Unmount sheet (Loss Check and Unmount / Force Unmount / Cancel);
  Cancel kept the domain. ✅ Writing `recreate.txt` into the mount committed
  within ~15 s: a new snapshot of the whole tree (65 files), `backing
  restored`, `source.restored`, and the row went back to normal. ✅
- **E2. Same, but after full maintenance collected the deleted source's
  contents.** First run: every commit failed with "uploading: object not
  found" (`snapshot.failed`, trigger `shutdown`), about every 5.5 s
  indefinitely. The unchanged files' object IDs point at collected
  contents, so no snapshot can be written. Under normal maintenance
  (full safety) this needs every snapshot of the source deleted explicitly
  (retention always keeps the latest) and no commit for about two
  full-maintenance cycles. The test used `--safety=none`, so the
  in-between state (contents marked deleted, packs still present) wasn't
  tried. **Decided (user, 2026-11-05):** treat it as backing gone and stop
  retrying. **Fixed:** `createSnapshotChecked` (session/backing.go) blocks
  commits when a commit fails on missing content (after one index refresh
  for a missing pack blob) and a successful listing shows the source has no
  snapshots. It logs once, emits `commit.blocked`, and stores
  `commitsBlocked` in the store meta; `doSnapshot` skips while it's set and
  `snapshot.create` returns `backing-gone`. The extension records the
  domain in the App Group key `commitsBlocked`; the picker then shows
  "Source's contents removed from the repository" with a Copy-out note.
  `source.restored` clears both. Go tests:
  `TestCollectedSourceBlocksCommits`,
  `TestMissingContentWithSourcePresentStaysRetryable`,
  `TestMissingContentWithFailedListingStaysRetryable`,
  `TestCommitMissingBlobRefreshesAndRetries`. **Re-checked live** on the
  same domain (build 739a40a3-dirty): an edit's debounce commit failed once
  at 03:09:09, was logged as `commits blocked` with 2 unsaved items, the
  Swift side logged `COMMITS BLOCKED` and wrote the App Group key, and no
  commit was tried afterwards (the failure count stayed at 127). The picker
  showed `KopiaTest` under Unavailable as "Source's contents removed from
  the repository" with the copy-out note.
  **Unblock, live (03:35–03:39):** recreated the source from another client
  (`kopia snapshot create /tmp/kopiabrowser-testrepo/source
  --override-source=test@kopiabrowser:/tmp/kopiabrowser-testrepo/source`).
  The extension's next poll (03:38:39, after listing the mount woke it)
  logged `commits unblocked` and `backing restored`, and the App Group key
  emptied. The rebase onto the new snapshot kept both unsaved edits
  (`after-gc.txt`, `e2-edit.txt`) and removed the clean `recreate.txt`,
  which the external snapshot doesn't have (last-writer-wins). A new edit
  (`after-unblock.txt`) committed on the debounce at 03:39:34 (`kb2c891e…`,
  6 reused, 3 hashed). `kopia show` of all three files in that snapshot
  matches the mount. The picker lists `KopiaTest` as a normal read/write
  mount again.
- **G. Repository unreachable while the app lists.** Made the repo
  unreadable (`chmod 000`) and brought the app to the front. ⚠️ The whole app
  froze (no UI elements visible to Accessibility; `sample` showed the main
  thread blocked in the Go FFI) until the repo was readable again.
  `DomainModel` is `@MainActor`, and `listSources`/`listSnapshots` called the
  FFI synchronously on it (since 90f140f9); 075's re-list on every activation
  made it hit far more often. **Fixed:** both are `nonisolated` (they run on
  the global executor). Re-checked: the window stays responsive and shows
  "Loading sources…" with the previous results. Against an unreadable
  filesystem repo the listing never returned an error in 3 minutes, so the
  "a failed listing marks nothing" path itself was not exercised live
  (Remaining 5; covered by the classifier tests).

Other findings:
- A second pinned mount of the same source is refused: `addDomain` runs
  `canMountSubpath` (091) whenever the source already has a domain, and that
  rejects any pair that isn't two non-overlapping subpaths ("a full-source
  domain and a subpath domain of the same source can't coexist"). So two
  snapshots of one source, or a pinned plus a live mount, can't both be
  mounted (Remaining 7). Hit while setting up B.
- A pinned domain's CloudStorage folder name contains U+202F (narrow
  no-break space) from the date formatter, e.g.
  `KopiaBrowser-src-pin@Nov5,2026at12:20 AM`; shell scripts need a glob.
- Not done in the VM: UI notices while the app is closed (deferred by
  design), Finder's view of a failed read, a real network outage (only an
  unreadable filesystem repo).
