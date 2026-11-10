---
id: 164
title: "120 follow-up: every decision the user has to make (with recommendations), the follow-up issues 152-163, and how to fix them with worktree sub-agents"
status: backlog
priority: high
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, 120, decisions, coordination, worktrees, vm]
---

## Restart instructions (for Claude; read this first)

**Do nothing here until the user says to start.** When they do:

1. **Read first:**
   - `prompts/always.md`, `design.md` and `runbook.md` in full;
   - this issue;
   - the issue of each item you're about to hand out;
   - memory `project_120_restart.md` and the `kopiabrowser-deployment` skill.
2. **Find the base branch.**
   - If `120-fp-consistency` has been merged to main, branch from main.
   - Otherwise, branch from `120-fp-consistency`'s head. It was `6f3a5f53`
     or later when this was written; check with `git log -1`.
   - Write the base hash here under "Progress".
3. **What can be fixed.**
   - An issue whose fix depends on a decision below may be worked only
     after the user has filled in "Your decision" for it.
   - Issues with no open decision can start right away. The bugs 152, 153,
     155, 157 and 159, plus 160 and 161 (both approved), are in this group.
   - If a decision is still blank, ask the user about it (one batched
     question), and don't guess.
4. **One sub-agent per work group**, from the table in "Work groups":
   - use `Agent` with `isolation: "worktree"`;
   - run at most 3 at once. The VM is the bottleneck.
   - **Worktrees are created from main, not from the base.** The first step
     in every agent's brief is `git reset --hard <base>`, then verify with
     `git merge-base --is-ancestor <base> HEAD`. The 2026-11-09 round hit
     exactly this.
5. **Each agent's brief must say:**
   - read `always.md`, `design.md`, `runbook.md`, its issue(s) and this
     issue's decision lines;
   - write the failing test first, then the fix. Report the test failing
     before the fix and passing after;
   - Go tests: run `make test` or `go test ./session/...`, without
     GOMODCACHE;
   - Swift tests: run only `make vm-test-swift ARGS=--fixture`, under the
     VM token;
   - write results under "Findings" in its own issue, and leave 120, 121
     and this issue alone. The coordinator copies results over;
   - describe any new non-trivial bug under "New bugs" in its issue. The
     coordinator assigns numbers;
   - update `design.md`/`runbook.md` only in the same commit as the code,
     locally to the section;
   - commit on its worktree branch, never push. Final report: branch,
     commits, tests (before and after), findings;
   - the hard rules:
     - never `find`/`ls` under `~/Library/CloudStorage`;
     - never `kill` the Provider;
     - never `make test-swift`, `make app` or `make release` on the host;
     - never open fileproviderd's db directly (use `fpdb.Clone`);
     - never write to the production repo;
     - never `--add-test-domain` on the host;
     - use `/usr/bin/log`;
     - never `mkrepo.sh`, `rmrepo.sh`, `make clean` or `make test-cover`
       (the host fixture `/tmp/kopiabrowser-testrepo` is shared).
6. **VM token, one holder at a time; the coordinator holds it.**
   - Any `make vm-*` and any host `xcodebuild` needs it. The PlugInKit check
     fails when two host xcodebuilds overlap.
   - The agent sends `SendMessage to main`: "VM request: <purpose>", then
     ends its turn and waits.
   - The coordinator grants the token to one agent with SendMessage. If an
     agent hands back before the grant arrives, re-send the grant.
   - The holder runs `make vm-deploy`, `make vm-health`, its targets, then
     `make vm-fixture`, and sends "VM release".
   - Queue the requests in arrival order.
   - If `vm-ui-smoke` says the guest screen is locked, ask the user to
     unlock it in UTM.
7. **Integration (coordinator), as each agent finishes:**
   - review its diff;
   - merge it into the base branch with `--no-ff`, resolving conflicts.
     Expect them in `session.go`, `ops.go`, `rebase.go`, `store.go` and
     `Extension.swift`;
   - run `make test`;
   - copy its results into its issue's status, this issue's "Progress", and
     120/121 if they refer to it;
   - file any new bugs (next free number).
   - Groups that share files (see the table) run one after another, not in
     parallel.
8. **After all merges:**
   - run one full runbook §10 gate on the merged build, under the token:
     `make test`, `vm-deploy`, `vm-health`, `vm-test-swift ARGS=--fixture`,
     `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e`, `vm-fixture`;
   - run `actionaudit` (runbook §9), because most of these touch the write
     path;
   - rerun the fp120 scenario on a guest KopiaTest
     (`tools/fp120-scenario.sh all`, runbook "A scenario against a
     table"). The 158 and 159 MISMATCHes should be gone. Update
     `tools/fp120-expected.tsv` limits as needed;
   - don't run on debugexercise or the host without a fresh go-ahead.
9. **Never merge to main or push without the user asking.** Report a
   summary of at most 10 bullet points, one sentence each, when done.

## Decisions for the user

Fill in **Your decision** for each (yes / no / changed). "Rec" is Claude's
recommendation. Each line names where the proposal is written in full.

### Working-set feed (147)

1. **Change journal, stage 1.** Persist the pending sets on close.
   → 160. **Already decided: yes** ("stage 1 is good", 2026-11-10).
2. **Batching experiment, then paging with `moreComing`.** → 161.
   **Already decided: yes** ("yes. do that.").
3. **When should KopiaWriter close a session, once `invalidate` no longer
   does?** (156)
   - Rec: on domain removal or reconfiguration, and on writer exit (after
     160 has persisted the pending sets).
   - Also after a long idle period (30 min with no Provider attached and
     nothing pending), so an abandoned domain doesn't hold the store open
     forever.
   - Your decision:
4. **Measure W2/W3 on the host for a day** (162, after the guest check).
   - Rec: yes, once 162's detector has been shown to fire on the guest. It
     only adds log lines.
   - Your decision:

### Mutation answers (148)

5. **`stillPendingFields` for fields we don't store.**
   - Rec: store mtime on its own as 143 plans, and never return a partial
     pending set (risk of a retry loop like 119).
   - After 143 lands, check on the guest whether `fields=192` repeats. If
     it does, store `creationDate` (BirthTime already exists for package
     files).
   - Your decision:
6. **`.mayAlreadyExist` matching.** This unblocks 154.
   - Rec: yes, cheapest matching first. A file matches a clean record with
     the same parent, name, type, size and mtime (to the second).
   - A directory matches by name and type.
   - With no match and no contents, return a nil item, as the header says.
     No content hashing for now.
   - Your decision:
7. **`.deletionConflicted`: keep giving the item a new ID.**
   - Rec: yes. IDs are never reused (I3), and the header allows it.
   - Your decision:
8. **`baseVersion`: keep last-writer-wins for modify, but answer
   `.deletionRejected` for a stale delete.**
   - The case: a clean item whose base changed through a rebase after the
     `baseVersion` it was deleted against.
   - Rec: yes. Without it, a remote edit is silently lost to a local delete
     that was made against the older version. fileproviderd then re-creates
     the item with the new content.
   - Your decision:

### Fetch (149, 163)

9. **`.strictVersioning`: honour it.** In `fetchPartialContents`, fail with
   `.versionNoLongerAvailable` when the flag is set and our version differs
   from the requested one.
   - Rec: yes. It's about 5 lines on `fetchConsistently`. It only means
     "don't mix versions in one file". It is not Apple's version browser,
     which 163 researches separately.
   - Your decision:
10. **`.versionNoLongerAvailable` from `fetchContents`: never return it.**
    - Rec: yes, never. The header doesn't ask for it, and we return the
      current version with a matching item (F1).
    - Your decision:
11. **`.knownSparseRanges`: set it when the reported range is `[0, size)`.**
    - Rec: yes. It's one line, low value but free.
    - Your decision:
12. **Directory versions (`dir-version`): information only, except for
    packages.** fpstate and fpaudit would treat a package's version
    mismatch as real.
    - Rec: yes, and do it together with 157.
    - Your decision:
13. **Keep a symlink's `local:<gen>` version across a commit** (stops one
    placeholder rewrite).
    - Rec: no for now. It's low value; revisit if the churn shows up live.
    - Your decision:
14. **`prefetch.growTo`: report an error on a short repository read
    instead of recording zeros.**
    - Rec: yes. It's small, and silent zeros are the worst failure.
    - Your decision:
15. **Document versions (Browse All Versions) from kopia snapshots.**
    → 163, research.
    - Rec: do the research only. Decide on building it from 163's findings.
    - Your decision:

### Enumeration and actions (150)

16. **Page directory listings by the last name sent instead of by offset.**
    - Rec: yes. It's small, and a resumed page then never skips a child
      (which fileproviderd may read as a delete). No multi-page listing has
      been seen live, so the priority is low.
    - Your decision:
17. **`dir.enumerateChanges`: keep answering "no changes, same anchor".**
    - Rec: yes, until the new `.error` log line shows a call.
    - Your decision:
18. **Working-set starting list: keep it empty, and run D step 2.**
    - D step 2: raise the `workingSet.enumerateItems` log line to `.error`,
      then compare `fileproviderctl dump` counts on the guest before and
      after a forced re-enumeration.
    - Rec: yes to both. If the counts drop, seed the list with
      `ModifiedRecords`.
    - Your decision:
19. **Trash enumerator: fail with `NSFeatureUnsupportedError`, as the header
    says, instead of returning an empty enumerator.**
    - Rec: yes, but only after a guest check that fileproviderd stops
      asking (32 calls a day now) and nothing breaks in Finder.
    - Your decision:

### Item builders (146) and Z (151)

20. **D1: the `.metadata_never_index` sentinel.** `item.get` returns it
    only while its parent exists and is named `.git`, and `not-found`
    otherwise.
    - Rec: yes. fileproviderd then removes stale sentinels, which is the
      intent.
    - Your decision:
21. **D2: a symlink whose target can't be read.** Fail the op as
    retryable, instead of answering the symlink with no target (the 065
    failure shape).
    - Rec: yes.
    - Your decision:
22. **xattrs set after create (`kMDItemWhereFroms`) aren't stored.** The
    proposal is to widen design.md Q5's documented limit.
    - Rec: not yet. First test on the guest whether a binary-plist value
      (the real shape) or a write before the first upload changes the
      result. If fileproviderd never sends a `modifyItem` for it, document
      the limit. If it sometimes does, it's a bug.
    - Your decision:

### Bug fixes that need a choice

23. **158 (name swap).** Two options:
    - (a) accept the rename by parking the sibling that holds the name
      under a hidden temporary name until its own rename arrives;
    - (b) answer differently, so fileproviderd sends the other rename
      first.

    - Rec: the agent quotes the header's `filenameCollision` text, then
      tries (b) on the guest first. It's less code and keeps the store
      simple. Fall back to (a) if fileproviderd never reorders.
    - Your decision:

### Branch and cleanup

24. **Merge `120-fp-consistency` to main.**
    - Rec: yes, after `actionaudit`. The rest of the §10 gate passed on the
      merged build (2026-11-09/10), and the host runs this build.
    - Your decision:
25. **Remove the old agent worktrees** under `.claude/worktrees/` (from
    the 120 round).
    - Rec: yes. All their branches are merged.
    - Your decision:
26. **Your cleanup in production `/a` (not a decision, a reminder).**
    - Folders: `debugexercise/fp120-20261110-170810` and
      `debugexercise/fp120-20261110-170923`.
    - Snapshots: `faacc5af36b63e17a67064de029bb093`,
      `1d5f723bc7eb8627f12f9ecd1ac3114d`, `bb6a50d72bf85c3f7cce007030cb1edb`,
      `af746d6b842920f856fa5f460a06733c`, `1dbf85afdba117d1247ded07e2624348`.
    - The swapA/swapB pending items (158) go away when the folder is
      deleted.

## Follow-up issues from 120 (152 onwards)

| # | Pri | Type | What | Needs decision |
|---|---|---|---|---|
| [[152-item-get-on-closing-session-answers-not-found]] | high | bug | An op on a closing session answers `not-found`, so fileproviderd deletes the item's disk copy | — |
| [[153-store-rename-accepts-cycle-and-bad-parent]] | medium | bug | `Store.Rename` accepts a move into the item's own descendant, or under a tombstone or file. Also: deleting root answers `op-failed`; ancestor walks can loop | — |
| [[154-create-mayalreadyexist-without-contents-retries-forever]] | medium | bug | A reimport create with no contents opens `""` and is retried forever | 6 |
| [[155-rebase-forgets-uncommitted-moves]] | high | bug | A rebase drops or swaps an uncommitted move/rename (data loss) | — |
| [[156-invalidate-closes-writer-session]] | high | bug | A graceful Provider exit closes the writer session, dropping the feed | 3 |
| [[157-package-rebase-keeps-pkg-generation]] | medium | bug | A package changed by a rebase keeps its old `pkg:<gen>` | (12) |
| [[158-name-swap-via-temp-deadlocks-renames]] | high | bug | Swapping two names via a temp name retries forever; store keeps old names | 23 |
| [[159-tagdata-stored-in-archive-encoding]] | medium | bug | Finder tags are stored in fileproviderd's archive encoding, not Finder's | — |
| [[160-persist-pending-working-set-changes-on-close]] | high | feature | 147 stage 1: persist pending changes on close; fixes W1, W1b, W4 | 1 (yes) |
| [[161-page-working-set-feed-by-suggested-batch-size]] | medium | research | 20,100-file experiment, then page the feed with `moreComing` | 2 (yes) |
| [[162-measure-working-set-loss-windows-w2-w3]] | medium | research | Measure W2/W3 first; decide on a journal from the numbers | 4 |
| [[163-kopia-snapshots-as-file-versions]] | medium | research | `.strictVersioning` explained; can kopia history appear as macOS document versions? | 9, 15 |
| this issue (164) | high | research | The decisions above and the coordination plan | — |

Small items with no issue of their own go to the group named below, once
they're approved: decisions 5, 7, 8, 10, 11, 13, 14, 16–22.

## Work groups (one sub-agent each)

Groups that share files run one after another. The order also respects
dependencies.

| Group | Issues / decisions | Main files | Runs after |
|---|---|---|---|
| A | 156 + 160 (+3) | `session.go` close/adopt, `Extension.swift` invalidate, `Writer/main.swift` | — |
| B | 155, then 157 (+12) | `rebase.go`, fpstate/fpaudit (12) | — |
| C | 153 + 158 (+23) | `store.go` Rename, `ops.go` modify | — |
| D | 159 | Swift `Item`/`Extension` tagData, `metadata` | — |
| E | 152 | `session.go` in-flight/getLocked, ops not-found paths | A |
| F | 154 (+6, 5, 7, 8) | `ops.go` create/delete, `store.go` | C |
| G | 161 | feed drain, `Enumerator.swift` | A |
| H | 162 | log lines, counting script | A, G |
| I | 163 research (+9, 10, 11, 15) | Swift fetch path (9, 11) | — |
| J | small approved items: 13, 14, 16–22 | various; split if the list is long | B, C |

First wave: A, B, C (then D and I as VM-light fillers). E, F and G follow
as their predecessors merge.

## Progress

_(coordinator: base hash, per-group branch, merge commit, gate results)_

## Notes

- Built 2026-11-10 from the Findings of 146–151 and the user's comments in
  147 and 149. The full proposals are in those issues. This is the index.
