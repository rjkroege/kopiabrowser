---
id: 164
title: "120 follow-up: every decision the user has to make (with recommendations), the follow-up issues 152-163, and how to fix them with worktree sub-agents"
status: done
priority: high
type: research
created: 2026-11-10
updated: 2026-11-12
tags: [fileprovider, 120, decisions, coordination, worktrees, vm]
---

## Restart instructions (for Claude; read this first)

**Do nothing here until the user says to start.** When they do:

0. **The user approved these on 2026-11-10 (decisions 24, 25). Do them
   first:**
   - run `actionaudit` (runbook §9) for the 120 write-path changes, on the
     guest KopiaTest domain or on a `cp -c` clone of a host store. Never on
     the live store;
   - if it's clean, or every finding in it is understood, merge
     `120-fp-consistency` into main with `--no-ff`. **Don't push**;
   - remove the old agent worktrees under `.claude/worktrees/` and their
     `worktree-agent-*` branches. Check with `git branch --merged` that each
     branch is merged before deleting it.
1. **Read first:**
   - `prompts/always.md`, `design.md` and `runbook.md` in full;
   - this issue;
   - the issue of each item you're about to hand out;
   - memory `project_120_restart.md` and the `kopiabrowser-deployment` skill.
2. **The base branch is main** after step 0. Record its hash here under
   "Progress".
3. **What can be fixed.**
   - All 26 decisions are decided (2026-11-10). Every group can start,
     subject only to the "Runs after" order below.
   - Do exactly what each decision says. If an agent finds that a decision
     doesn't fit the code or the header, it stops and reports, and the
     coordinator asks the user. Don't improvise.
4. **One sub-agent per work group**, from the table in "Work groups":
   - use `Agent` with `isolation: "worktree"`;
   - run at most 3 at once. The VM is the bottleneck.
   - **Worktrees are created from main.** After step 0 that is the base,
     but still make the first step in every agent's brief `git reset --hard
     <base>`, then verify with `git merge-base --is-ancestor <base> HEAD`.
     The 2026-11-09 round got this wrong.
5. **Each agent's brief must say:**
   - read `always.md`, `design.md`, `runbook.md`, its issue(s) and this
     issue's decision lines for its group;
   - write the failing test first, then the fix. Report the test failing
     before the fix and passing after;
   - Go tests: run `make test` or `go test ./session/...`, without
     GOMODCACHE;
   - Swift tests: run only `make vm-test-swift ARGS=--fixture`, under the
     VM token;
   - write results under "Findings" in its own issue, and leave 120, 121
     and this issue alone. The coordinator copies results over. A decision
     with no issue of its own (group J) gets its results in the agent's
     final report, and the coordinator records them here;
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
   - The coordinator grants the token to one agent with SendMessage, in
     arrival order. If an agent hands back before the grant arrives,
     re-send the grant.
   - The holder runs `make vm-deploy`, `make vm-health`, its targets, then
     `make vm-fixture`, and sends "VM release".
   - If `vm-ui-smoke` says the guest screen is locked, ask the user to
     unlock it in UTM.
7. **Integration (coordinator), as each agent finishes:**
   - review its diff;
   - merge it into the base branch with `--no-ff`, resolving conflicts.
     Expect them in `session.go`, `ops.go`, `rebase.go`, `store.go` and
     `Extension.swift`;
   - run `make test`;
   - record it in its issue's status and under "Progress" here, and update
     120/121 where they refer to it;
   - file any new bugs (next free number).
   - Groups that share files (see the table) run one after another.
8. **After all merges:**
   - run one full runbook §10 gate on the merged build, under the token:
     `make test`, `vm-deploy`, `vm-health`, `vm-test-swift ARGS=--fixture`,
     `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e`, `vm-fixture`;
   - run `actionaudit`;
   - rerun the fp120 scenario on a guest KopiaTest
     (`tools/fp120-scenario.sh all`). The 158 and 159 MISMATCHes should be
     gone. Update the `limits` in `tools/fp120-expected.tsv` as needed;
   - **don't** run on debugexercise or the host without a fresh go-ahead.
9. **Never push, and never merge the fix branches to main, without the
   user asking.** When done, report in at most 10 bullet points, one
   sentence each.

## Decisions

Every decision is now **Decided** (the user's answer, quoted). Where the
user asked a question, the explanation it was decided on follows. The full proposals are in the issue named.

### Working-set feed (147)

1. **Change journal, stage 1: persist the pending sets on close.** → 160.
   **Decided: yes** ("stage 1 is good").
2. **Batching experiment, then paging with `moreComing`.** → 161.
   **Decided: yes** ("yes. do that.").
3. **When should KopiaWriter close a session, once `invalidate` no longer
   does?** (156) **Decided: yes** ("close in the way that you describe").
   The explanation and recommendation it was decided on:
   - *Background.* KopiaWriter is the background helper that keeps a r/w
     domain's session open: the store, the repository connection, and the
     30 s commit timer. Today, every time fileproviderd stops an idle
     Provider (`invalidate`), the Provider tells the writer to close that
     session (156). The fix stops this, so the session outlives the
     Provider. Then something else has to decide when it does close.
   - *What "abandoned domain" means.* A domain whose session is still open
     in the writer while no Provider will use it for a long time, or ever.
     Examples:
     - you haven't touched the mount for days, so fileproviderd never
       restarts the Provider;
     - the domain was removed with `fileproviderctl` or by the system, not
       through our app, so our "remove domain" path never sends the close;
     - the app crashed in the middle of removing a domain.
   - *What it costs if nothing closes it:*
     - the writer holds that domain's `store.bbolt` file lock, so tools like
       `kvdump` can't open it;
     - it keeps the repository connection and its memory;
     - it keeps polling and rebasing for other clients' snapshots: network
       traffic for a domain nobody is looking at.

     Edits aren't at risk: the 30 s debounce commits them either way.
   - *Rec.* Close on domain removal or reconfiguration, and on writer exit
     (after 160 has saved the pending sets). Also close a session that has
     had no Provider attached and nothing pending for 30 minutes. The next
     Provider simply opens it fresh, which costs one open (a few seconds).
4. **Measure W2/W3 on the host for a day** (162, after the guest check).
   **Decided: yes.**

### Mutation answers (148)

5. **`stillPendingFields` for fields we don't store.** Store mtime on its
   own (143), never return a partial pending set, and check `fields=192`
   on the guest after 143. **Decided: yes.**
6. **`.mayAlreadyExist` matching.** (154 waits on this.) **Decided: yes.**
   - *What it is.* An option fileproviderd sets on a `createItem` call. It
     is a request to us, not a reply: "here is an item I found on disk; it
     may be one you already have. If so, tell me which one."
   - *When fileproviderd sends it.* The header lists two cases:
     - fileproviderd lost its sync state and finds files on disk it can no
       longer map to our items, for example after a backup restore, a
       migration to a new Mac, or (likely for us) a database reset or stream
       reset. It then re-imports every file in the mount this way;
     - it merges two directories, because we answered the same ID for both.
   - *What happens today.* We ignore the option and treat each call as a
     brand-new file. The new record then collides with the existing name
     (`.filenameCollision`), and fileproviderd renames one of them. After a
     re-import you would see duplicate "(restored)"-style copies, and a new
     record per file to commit. A dataless file with no contents crashes
     into 154's endless retry.
   - *The proposal, cheapest checks first (the header asks for that order,
     because it may run on every file):*
     - same parent, same name, same type;
     - then, for a file, the same size and mtime (to the second) as a
       **clean** record;
     - a match returns that existing record (its ID and version), and
       fileproviderd adopts it with no upload and no duplicate. A directory
       matches on name and type, and its children are then matched one by
       one;
     - with no match and no contents (dataless on disk), return a nil item,
       as the header says, which fixes 154. No content hashing for now.
   - *Rec:* yes.
7. **`.deletionConflicted`: keep giving the re-created item a new ID.**
   **Decided: yes** ("never re-use IDs").
   - *Your question: do we use the kopia object ID as the item ID?* No.
     There are two different identifiers:
     - The **item ID** is what fileproviderd uses to name an item: `i33`,
       `i54`, and so on. The store mints them from a counter
       (`store.go` `nextIDLocked`), one per item. They are never derived
       from content and never reused, so two files with identical bytes
       still have different item IDs.
     - The **content version** is how fileproviderd decides whether to
       re-download. For a clean file it is the kopia ObjectID of its bytes
       (`local:<gen>` while dirty). Identical content gives the same
       version, which is correct and what makes an unchanged commit cheap
       (050).

     So "never reuse IDs" applies to item IDs only, and that's what
     decision 7 keeps.
8. **`baseVersion`: answer `.deletionRejected` for a stale delete.**
   **Decided: yes.**
   - *Your question: is this an unfixable rebase issue?* No. It's fixable,
     and the fix is the proposal. The scenario:
     - another Mac commits a new version of `report.txt`. Our session
       rebases onto it, and the store's record now holds the new content.
       The working-set feed is about to tell fileproviderd;
     - before fileproviderd has applied that update, you delete
       `report.txt` in Finder. fileproviderd sends `deleteItem` with
       `baseVersion` = the old version, the one it last knew;
     - today we ignore `baseVersion` and delete. The next commit removes
       the file, and the other Mac's edit disappears from the latest
       snapshot. It survives only in older snapshots, and nobody is told;
     - the header gives the fix: fail the delete with `.deletionRejected`
       when "the baseVersion is out of date". fileproviderd then puts the
       file back on disk with the new content. You see it reappear,
       updated, and can delete it again knowingly.
   - It's narrow: only a delete that races a remote update, on a file that
     wasn't edited locally. Modify keeps last-writer-wins (design Q8).
   - *Rec:* yes.

### Fetch (149, 163)

9. **`.strictVersioning`: honour it** in `fetchPartialContents`.
   **Decided: yes.**
10. **`.versionNoLongerAvailable` from `fetchContents`: never return it.**
    **Decided: yes.**
11. **`.knownSparseRanges` when the range is `[0, size)`.** **Decided: yes.**
12. **`dir-version` is information only, except for packages** (fpstate
    and fpaudit), done with 157. **Decided: yes.**
13. **Keep a symlink's `local:<gen>` across a commit.** **Decided: no.**
14. **`prefetch.growTo`: error on a short repository read instead of
    zeros.** **Decided: yes.**
15. **Document versions from kopia snapshots.** → 163. **Decided: research
    only.**

### Enumeration and actions (150)

16. **Page directory listings by last name, not offset.** **Decided: yes.**
17. **`dir.enumerateChanges` keeps answering "no changes".** **Decided:
    yes.**
18. **Keep the working-set starting list empty, and run D step 2** (raise
    the log line to `.error`, then compare guest `fileproviderctl dump`
    counts before and after a forced re-enumeration). **Decided: yes to
    both.**
19. **Trash enumerator fails with `NSFeatureUnsupportedError`**, after a
    guest check. **Decided: yes**, then **reversed 2026-11-11: don't ship;
    keep the empty trash answer.** The guest check (group J2) showed
    fileproviderd then keeps the trash container pending for good (throttled
    retry, Cocoa 3328) on every domain, with no visible change in Finder.
    Branch `j2-decision-19-trash` kept for reference.

### Item builders (146) and Z (151)

20. **D1: return the sentinel only under an existing `.git` directory.**
    **Decided: yes.**
21. **D2: a symlink target read failure fails the op as retryable.**
    **Decided: yes.**
22. **xattrs set after create (`kMDItemWhereFroms`).** **Decided: "do
    research and attempt to discover if needed".** On the guest:
    - repeat with a binary-plist value and with a write before the first
      upload;
    - check whether fileproviderd ever sends a `modifyItem` with
      `.extendedAttributes`;
    - find out why or why not.

    Then either document the limit in design.md Q5 or file a bug.

### Bug fix that needs a choice

23. **How to fix 158 (the name swap).** **Decided: approach (a).**
    - *"The agent"* means the sub-agent that will work on 158 (group C).
    - *The problem.* `mv A tmp; mv B A; mv tmp B` swaps two files' names.
      fileproviderd coalesces the three moves and sends us one rename at a
      time. The first is "rename item i33 (old B) to `swapB.txt`". But our
      store still has item i32 (old A) holding `swapB.txt`, because i32's
      own rename hasn't arrived yet. A directory can't hold two items with
      the same name, so we answer `.filenameCollision`.
    - *What goes wrong.* The header says that on `.filenameCollision` "the
      system will be responsible for resolving the collision, by renaming
      one of the colliding items". On macOS 27.2 it didn't: it retried the
      same rename (8 times in 22 min, then throttled) and never sent i32's
      rename. The store and the snapshots keep the old names, so the
      snapshot holds each file's contents under the other's name, and both
      files show as "waiting to upload" forever.
    - *Two ways out.* Both are allowed by the header, which says the
      extension "can chose to either resolve the collision by moving one of
      the items away, or reject …":
      - (a) **Move the other item away ourselves.** Accept i33's rename,
        and give i32 a hidden temporary name (in the same directory, not in
        snapshots). When i32's own rename arrives, it gets its real name.
        This is the header's first option.
      - (b) **Answer differently**, hoping fileproviderd then sends i32's
        rename first. No error code says "retry after the others", and the
        guest shows it doesn't reorder on `.filenameCollision`.
    - *Rec (changed from the first draft):* (a). It's the header's own
      first option, and the observed behaviour rules out relying on
      fileproviderd for (b). The agent must also handle a parked item whose
      rename never comes (for example, it was really deleted). At the next
      commit, report it to fileproviderd under its temporary name rather
      than losing it, and log it at `.error`.

### Branch and cleanup

24. **Merge `120-fp-consistency` to main**, after `actionaudit`. **Decided:
    yes** (restart step 0; no push).
25. **Remove the old agent worktrees.** **Decided: yes** (restart step 0).
26. **Cleanup in production `/a`: the user's own task, "I'll do it
    later".**
    - Folders: `debugexercise/fp120-20261110-170810` and
      `debugexercise/fp120-20261110-170923`.
    - Snapshots: `faacc5af36b63e17a67064de029bb093`,
      `1d5f723bc7eb8627f12f9ecd1ac3114d`, `bb6a50d72bf85c3f7cce007030cb1edb`,
      `af746d6b842920f856fa5f460a06733c`, `1dbf85afdba117d1247ded07e2624348`.
    - The swapA/swapB pending items (158) go away when the second folder is
      deleted.

## Follow-up issues from 120 (152 onwards)

| # | Pri | Type | What | Decisions |
|---|---|---|---|---|
| [[152-item-get-on-closing-session-answers-not-found]] | high | bug | An op on a closing session answers `not-found`, so fileproviderd deletes the item's disk copy | — |
| [[153-store-rename-accepts-cycle-and-bad-parent]] | medium | bug | `Store.Rename` accepts a move into the item's own descendant, or under a tombstone or file. Also: deleting root answers `op-failed`; ancestor walks can loop | — |
| [[154-create-mayalreadyexist-without-contents-retries-forever]] | medium | bug | A reimport create with no contents opens `""` and is retried forever | 6 (yes) |
| [[155-rebase-forgets-uncommitted-moves]] | high | bug | A rebase drops or swaps an uncommitted move/rename (data loss) | — |
| [[156-invalidate-closes-writer-session]] | high | bug | A graceful Provider exit closes the writer session, dropping the feed | 3 (yes) |
| [[157-package-rebase-keeps-pkg-generation]] | medium | bug | A package changed by a rebase keeps its old `pkg:<gen>` | 12 (yes) |
| [[158-name-swap-via-temp-deadlocks-renames]] | high | bug | Swapping two names via a temp name retries forever; store keeps old names | 23 (yes, a) |
| [[159-tagdata-stored-in-archive-encoding]] | medium | bug | Finder tags are stored in fileproviderd's archive encoding, not Finder's | — |
| [[160-persist-pending-working-set-changes-on-close]] | high | feature | 147 stage 1: persist pending changes on close; fixes W1, W1b, W4 | 1 (yes) |
| [[161-page-working-set-feed-by-suggested-batch-size]] | medium | research | 20,100-file experiment, then page the feed with `moreComing` | 2 (yes) |
| [[162-measure-working-set-loss-windows-w2-w3]] | medium | research | Measure W2/W3 first (host day approved); decide on a journal from the numbers | 4 (yes) |
| [[163-kopia-snapshots-as-file-versions]] | medium | research | `.strictVersioning` explained; can kopia history appear as macOS document versions? | 9 (yes), 15 (research only) |
| this issue (164) | high | research | The decisions above and the coordination plan | — |

## Work groups (one sub-agent each)

Groups that share files run one after another. The order respects
dependencies, and no group is blocked on a decision.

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
| J | small decided items: 14, 16–22 (13 is no) | various; split in two if long (Go: 14, 16, 17, 20, 21; Swift and guest: 18, 19, 22) | B, C |

First wave: A, B and C (the high-priority data-loss and deadlock fixes),
then D and I as VM-light fillers when a slot frees. E, F, G, H and J follow
as their predecessors merge.

## Progress

_(coordinator: base hash, per-group branch, merge commit, gate results)_

- **Step 0 (2026-11-10).** `actionaudit` on the guest KopiaTest, over a
  fresh fp120 scenario run (`fp120-20261110T223623Z`, guest build
  d859ca92): 4 uploads diffed, 0 UNEXPLAINED, 0 MISMATCH. The 16 MISSING
  are all in the first upload (`44815baf`) and are the descendants of the
  new scenario directory: `SnapshotDiff` doesn't recurse into a freshly
  added subtree (`snapshotdiff.go`), and `kopia ls -r 44815baf` shows all
  16. fpaudit: the same 7 MISMATCH as before (158, 159, xattr Q5).
  Merged `120-fp-consistency` into main as **5528308f** (`--no-ff`, not
  pushed). The six old agent worktrees and their branches were merged and
  clean, and are removed.
- **Base: main 0f947fcf** (5528308f plus this progress note).
- **Group A (156+160)** merged **1f14d489** (branch commit 182db3b7). Guest gate
  on the branch tree: vm-test-swift (ext 192/1 skipped/0 fail, app 91/0),
  ui-smoke, package-roundtrip, vm-e2e PASS; actionaudit 0/0/0. Live: invalidate
  sends `repo.detach`, next Provider adopts with `pendingChanges=true`; pending
  set survives `pkill KopiaWriter`. `make test` on main PASS. Interpretation
  taken: "nothing pending" for the 30-min idle close = no uncommitted edits and
  no upload; unreported working-set changes don't block it (160 saves them).
  Note for E: a request racing `repo.closeDomain` still gets `bad-handle`.
- **Group C (153+158)** merged **791c01fd** (branch afa17c08, 25ae8c86).
  Guest: vm-test-swift ext 193/1/0, app 91/0; fp120: swap rows gone, 2
  MISMATCH left (159 tag, xattr Q5), nothing pending; actionaudit 0
  unexplained/0 mismatch, 16 known MISSING + 1 → new bug **166**. `make test`
  on main PASS. Accepted interpretations: a move into a deleted directory
  answers `refused` (not `not-found`, which would delete the disk copy, cf.
  152); a parked item whose rename never comes goes into that same commit.
- **New bug 165** (found by group B, pre-existing): commit after a rebase
  onto another client's snapshot fails "object not found" (upload handle not
  refreshed for a whole-kTLD domain). Fix on group B's branch (30abb45d).
- **New bug 166** (found by group C): a content edit racing BuildOverlay's
  freeze puts an error entry in that snapshot. Backlog; not in a group yet.
- **Group B (155, 157 + 12, 165)** merged **dcdda992** (branch 0f3efbc1,
  85a1bd53, 3777c289, 30abb45d, 426b920b). Conflict in
  `enumerate_property_test.go` (C's parking vs B's uncommitted moves):
  resolved; the merged property test passes with `KFP_PROP_SEEDS=300`.
  Guest: vm-test-swift ext 190/1/0, app 91/0; vm-e2e PASS; move+rebase
  exercise lands commit 2593236f with both moves and both external adds;
  actionaudit 0 unexplained, 3 MISSING (new-dir descendants), 1 MISMATCH
  from the test's own `rsync` rewriting mtimes (rebase counts metadata-only
  updates, the diff doesn't). Decision 12 needed no behaviour change (pinned
  by tests). `make test` PASS.
- **Group E (152)** merged **67fafc3e** (branch bbed65f7, 9b5b075d). Conflict
  in `store.go`: C moved `Rename` into `store/rename.go`; E's "closed is not
  missing" lookup ported into `checkMoveLocked` for the item and the new
  parent. `make test` PASS. Guest: vm-test-swift ext 192/1/0, app 91/0;
  vm-e2e PASS; actionaudit 0/0/0. 152 left at `review`: its live check needs
  the user. New bugs **167** (bad-handle → .notAuthenticated, stale handle)
  and **168** (adopt races `repo.closeDomain`).
- **Group D (159)** merged (branch 6e093588, 087cd083), Swift only. Guest:
  vm-test-swift ext 200/1/0 (11 failures before the fix), app 91/0; fp120
  `tagged.txt` agrees, 1 MISMATCH left (xattr.txt, decision 22);
  `kopia restore` + `mdls` shows the tag. Old snapshots keep the archived
  form (can't be rewritten; 159 Findings).
- **Group G (161, decision 2)** merged **d4756c7d** (branch 9f48452c,
  b8b0cd93). Base-build experiment: a recursive delete of 20,100 files sent
  one reply of -20100 (101 calls of 200, one finish) and the Provider aborted
  in `__FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__` (limit 20,000 per finish);
  the removals were lost (W3). Paged build: 20,101 creates in 101 pages, the
  delete in 101 pages, no crash, backlog 0. Guest: vm-test-swift ext 200/1/0,
  app 91/0; package-roundtrip, vm-e2e PASS; **vm-ui-smoke not run (guest
  screen locked)**. Open point for the user: each page runs `rebaseToLatest`
  first (~0.6 s/page on the guest; minutes on a cloud repo for 100 pages).
- **Group J1 (decisions 14, 16, 17, 20, 21)** merged **f4ad6675** (branch
  db478a51, 10aa8284, e94f90e9, 315fda3f, d413f760). Conflict in
  `snapshots.go` with G's paged drain: kept G's drain and J1's held-back
  symlink items. Guest: vm-test-swift ext 204/1/0 (16's failing-before run:
  4 failures), app 91/0; vm-e2e PASS; actionaudit 0/0, 3 MISSING
  (new-dir descendants).
  - 14: a short repository read in `prefetch.growTo` is an error, not zeros.
  - 16: directory pages are `kfp-after:<last name>`; an unknown page restarts
    (may repeat, never skips).
  - 17: `dir.enumerateChanges` "no changes" pinned by a Swift test.
  - 20: the `.metadata_never_index` sentinel answers only under a live,
    non-package `.git` directory.
  - 21: an unreadable symlink target answers `op-failed`; the working-set
    feed holds that item back and re-marks it (accepted interpretation).
  - Watch in the final gate: one ext test took 1,116 s right after a fixture
    rebuild (3.5 s alone).
- **Group F (154 + decisions 5–8)** merged (branch 53c12706, 32e2845e,
  4c9f7f0d). 154 and 143 at `review` (a real reimport wasn't reproducible
  on the guest). Guest: vm-test-swift red run 9 failures, then ext 204/1/0,
  app 91/0; vm-e2e PASS; `touch -t` sends one `fields=192` modify, not
  repeated, and the date lands in the commit; 0 date-only modifies on
  directories in the window; actionaudit 0/0, 2 MISSING (new-dir
  descendant; an mtime-only change, which SnapshotDiff can't see).
  - 5: date-only modify stored as local metadata (`MetaModTime`);
    stillPendingFields always empty.
  - 6: reimport matching (parent/name/type, then size+mtime vs a Clean
    record; dirs on name/type); no match and no contents → nil item (154).
    Accepted interpretations: only Clean records match; symlinks and
    packages never match; only registered records are searched.
  - 7: no change needed; pinned by a test.
  - 8: a stale `baseVersion` delete of a clean plain file answers `refused`
    → `.deletionRejected` with the current item.
- **Group I (163; decisions 9, 10, 11, 15)** merged (branch 824ea932,
  2d9af11b, 32c659f9, 858b7cef), Swift only. Guest: red run 7 failures, then
  ext 203/1/0, app 91/0.
  - 9: `.strictVersioning` honoured in `fetchPartialContents`.
  - 10: already true; pinned.
  - 11: `.knownSparseRanges` exactly for `[0, size)`.
  - 15 (research): no public API; a private `_NSFileProviderVersionListing`
    exists. On the mount, nonlocal versions answer "feature not supported".
    Recommendation: don't use the private API; if wanted, a "Show Versions"
    custom action backed by a `version.list` op (not filed; the user's call).
    Leftover guest binary `~/Deploy/versionprobe` can be deleted.
- **Main fix ef867ac8**: F's reimport path called `itemFromRecordLive` the
  old way (J1 made it return an error); the session package didn't build
  until this. `go vet ./...` and `make test` PASS after.
- **Group J2 (decisions 18, 22)** merged (branch 8769c6ad). Guest: fp120
  `322 agree, 8 known-limit, 0 MISMATCH`, nothing pending, fpaudit exit 0.
  - 18: starting list stays empty; `workingSet.enumerateItems called` at
    `.error`. Forced re-enumeration (2,723 empty answers): dump counts
    25/25/25 before and after, no stream reset, fpstate four-way all 0.
  - 22: fileproviderd never syncs SYNCABLE+NO_EXPORT names
    (`kMDItemWhereFroms`, `kMDItemFinderComment`, flags 0x9), set before or
    after the first upload; `#S` (0x8) and `com.apple.TextEncoding` (0xa)
    do sync. Documented in design.md Q5; xattr.txt `limits` set.
  - **19: not shipped (user, 2026-11-11).** Throwing NSFeatureUnsupportedError
    for the trash container works (red/green Swift test, ext 205/1/0) and
    changes nothing user-visible, but fileproviderd then keeps the trash
    container in its pending set for good (throttled, Cocoa 3328), which
    breaks fpaudit's quiescence check. Kept on local branch
    `j2-decision-19-trash` (1b636f6a code; 3c357569 with docs). Untried:
    `supportsSyncingTrash = false` on the domain.
  - New bug **169**: NO_EXPORT xattrs are erased from the store on the next
    modify with `.extendedAttributes`.
  - Watch in the final gate: one fp120 run had 15 `materialized`
    MISMATCHes (all files dataless, nothing pending); an immediate rerun was
    clean.
- **Group H (162, decision 4)** merged (branch eaad8218, 3fdea79d, 25b3efa7,
  3d2c84c7, 10e9c3b0). W2/W3 detectors (`.error` lines, kept by Release),
  `cmd/feedloss`, `make vm-feedloss-check` (guest-only; the forced-death
  fault is Debug-only). Guest: the detectors fired on forced deaths (2 W2,
  2 W3, 1 crash loss) and gave 0 hits on quiet/paged runs and over vm-e2e.
  162 at `review`: **the host day is ready but not started** (it needs a
  host Release deploy of main; the user's go-ahead). Procedure in 162.
- **Main fix 40281093** (found by the final gate): reimport mtime match is
  "less than a second apart", not "same truncated second"; the Swift
  reimport test failed when the fixture README's mtime fraction was ≥ .75.
- **Final gate (runbook §10), main 40281093, 2026-11-11:**
  - `make test`: all 16 packages PASS; `go vet ./...` clean.
  - vm-deploy, vm-health: healthy, guest revision 40281093.
  - `vm-test-swift ARGS=--fixture`: ext 213 tests, 1 skipped, 0 failures;
    app 91, 0 failures (the first run, on 258aa162, failed the reimport
    test above).
  - vm-ui-smoke PASS; vm-package-roundtrip PASS; vm-e2e PASS (accept,
    write-accept); vm-fixture done, health healthy.
  - fp120 (`fp120-20261111T070728Z`): **325 agree, 5 known-limit,
    0 MISMATCH**, nothing pending, fpaudit exit 0. The 158 and 159
    MISMATCHes are gone, and decision 22's xattr limit is recorded.
  - actionaudit over that window: 0 UNEXPLAINED, 0 MISMATCH, 19 MISSING,
    all understood: 16 descendants of the new scenario directory (SnapshotDiff
    doesn't recurse into added subtrees) and 3 date-only directory changes
    (i8 twice, i9). fileproviderd sends a date-only modify for a directory
    each time a child changes (about ten for the scenario directory here);
    since group F they are stored, and fold into the same commits (4
    uploads, as before F). actionaudit compares ObjectIDs only, so a
    metadata-only change shows as MISSING.
- **Open for the user:** the 162 host day; 152, 154, 143, 162 at `review`;
  bugs 166, 167, 168, 169 in the backlog; G's per-page rebase cost; I's
  "Show Versions" idea (163). Nothing pushed. The agent worktrees under
  `.claude/worktrees/` are merged and can be removed.

## Notes

- Built 2026-11-10 from the Findings of 146–151 and the user's comments in
  147 and 149. Rewritten the same day with the user's answers and the
  explanations they asked for (3, 6, 7, 8, 23); all decisions were answered
by the end of the day. The full proposals are in
  those issues. This is the index.
- Header text quoted from MacOSX 27.2 SDK `NSFileProviderReplicatedExtension.h`
  (`NSFileProviderCreateItemMayAlreadyExist`, `deleteItem` error cases,
  `modifyItem` filename collision).

## Update 2026-11-12

- Status → done. All 26 decisions are carried out or closed (19 reversed by
  the user, 13 no, 26 is the user's own task); every group merged; final
  §10 gate passed on main (see Progress). 166 and 169 merged c707c79f.
- Issue states (frontmatter): 153, 155–161, 163, 143, 165, 166, 169 done;
  152, 154 review (live check); 162 review (host day running); 167, 168
  backlog.
- Loose ends not filed as issues (user's calls, recorded here and in the
  issues named): G's per-page `rebaseToLatest` cost (161 Findings); the
  "Show Versions" action (163 recommendation); `supportsSyncingTrash =
  false` untried, branch `j2-decision-19-trash` kept; decision 26 cleanup
  in `/a` (not checked whether done); guest `~/Deploy/versionprobe`.
- `.claude/worktrees/` is empty.
