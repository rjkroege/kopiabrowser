---
id: 124
title: "Two subpath slices of one source that commit at overlapping times can lose one slice's edits: the read-latest → splice → save sequence is not atomic across Provider processes"
status: backlog
priority: high
type: bug
created: 2026-11-05
updated: 2026-11-05
tags: [subpath, lineage, snapshot, concurrency, data-loss]
---

## Resumption notes (2026-11-05)

Nothing is implemented yet. This branch holds only this doc, rebased
onto `main` at `ae55d1de` (075 merged) on 2026-11-05. The user's review
comments are inline as quoted **User** blocks with responses; the
open decisions are at the end of "Alternative: one writer process".
Settle those before Task 2. Task 1 can start now.

`main` has moved on since this branch was cut: 123 (VM test tooling), 098
(Dark Mode) and 075 (backing content gone) are merged, all on 2026-11-05.
075 changed the commit path this issue will lock:
- `session/debounce.go` `doSnapshot` and `session/ops.go`
  `opSnapshotCreate` now call `Session.createSnapshotChecked`
  (`session/backing.go`) instead of `repo.CreateSnapshot`. That wrapper
  blocks commits once a deleted source's contents are collected (075 case
  E2), and retries once after an index refresh on a missing pack blob.
- `session/fakerepo_test.go` gained `createCalls`, `readErr`, `refreshes`
  and `onRefresh`.
- Where the lock goes: the race is between `LatestSnapshot` and
  `SaveSnapshot`, both inside `gokopiafp.Repo.CreateSnapshot`'s
  `subpath != ""` branch (`createsnapshot.go`). So a per-source lock
  (Task 2) belongs there, or wraps the `repo.CreateSnapshot` call inside
  `createSnapshotChecked`. It must not sit around the 075 block check and
  listing.
  - One case to handle: 075's retry after a missing blob calls
    `CreateSnapshot` a second time. A lock taken inside `CreateSnapshot`
    is taken twice, which is fine; a lock taken outside must not deadlock
    on the retry.

**Test seams for Task 1:**
- `fakeRepo` (`session/fakerepo_test.go`) has no subpath support:
  - its `CreateSnapshot` doesn't splice;
  - it holds `f.mu` for the whole call, so it can't model two
    overlapping commits.
- Write the reproduction at the `gokopiafp` level against the real P0
  fixture, like `TestSubpathSlicesShareOneLineage`
  (`subpath_splice_test.go`, helpers `openTestRepo` and the slice-store
  builder above it). The fixture is `tools/mkrepo.sh`, at
  `/tmp/kopiabrowser-testrepo`.
- Open **two** repos (`openTestRepo` twice), one per slice. Each Provider
  process has its own handles and index cache. One shared `r` would hide
  the stale-latest read.
- `afterOverlayHook` (`createsnapshot.go:32`) runs after the overlay is
  built. That's before the splice's `LatestSnapshot` read, not between
  the splice and `SaveSnapshot`. It's also a package global, shared by
  both slices in one test process.
  - The interleaving needed is: A reads X, B reads X, A saves, B saves.
    That needs a hook after `LatestSnapshot` (or after `buildSpliceRoot`)
    and before `repo.WriteSession`.
  - Add a second test-only hook there, keyed so it parks only slice B,
    for example by subpath.
- Part (b), A's mount reverting its own edit after a rebase, needs a
  session-level check: `session.rebaseToLatest` onto the final latest.
  It's simplest to drive it from the same test, through
  `gokopiafp.Rebase` on A's store.

**Live check (in the VM only, never on the host; runbook §10):**
- `make vm-start`, then `make vm-deploy`, then `make vm-fixture`.
- Mount two disjoint slices of the fixture source (`source`, for example
  `docs` and `code`) from the Subpath picker in the guest's app. There's
  no scripting hook for subpath domains; `--add-test-domain` mounts the
  whole source only. Either click it on the guest's screen, or drive the
  picker over ssh. `~/Deploy/bin/rowclick.applescript` on the guest lists
  picker rows and clicks a row's button or switch. The guest's screen
  locks after a few hours idle, which hides every window from scripting.
- To overlap the commits:
  - Write into both mounts within one debounce window (30 s quiet,
    5 min cap).
  - Make one slice's upload slow with a large file, for example `mkfile
    200m`, so the other slice saves during it.
  - Then: `make vm-kopia ARGS='snapshot list
    test@kopiabrowser:/tmp/kopiabrowser-testrepo/source'`, and
    `make vm-kopia ARGS='ls -l <manifest>'` on each subpath. To read a
    file's contents, `vm-kopia ARGS='show <object-id>'`; a
    `<manifest>/<path>` argument doesn't work.
- `cmd/actionaudit` is mandatory for this write-path change (runbook §9).
  Run it against a copy of the guest store, never the live
  `store.bbolt`.
- Swift tests: `make vm-test-swift ARGS=--fixture`. Don't run
  `make test-swift*` on the host.

**Host state:** the "several subpath slices mounted on the host" note
under Notes is stale. The user unmounted every host domain on 2026-11-05
as a precaution during 123/075, so the live risk is paused until they're
re-added.

**Related:**
- [[125-restore-domain-refused-beside-live-mount]] (on main with 075).
  091's `canMountSubpath` wrongly refuses pinned domains beside
  a live mount of the same source. It touches the same subpath rules, but
  not the commit path. If 124 changes which domains of a source can
  coexist, keep 125's rule in mind: only domains that commit share the
  lineage.

## Goal

When several disjoint subpath domains of one source are mounted (the live
setup today), a snapshot committed by one slice must never drop another
slice's committed edits from the source's latest tree, however their
commits overlap in time.

## Context

- Subpath slices share one snapshot lineage per source
  ([[091-subpath-domain-mounts-disjoint-slices-shallow-placeholder]],
  memory `project_091_subpath_mounts_shared_lineage`); 091's "Why
  disjointness matters more sharply now" and its Task 4 writeup describe
  the carry-forward splice. 092 added the refresh before the splice and
  the `CheckSliceRootNotWholeSource` guard
  ([[092-improve-subpath-mounting-ui]]).
- design.md §7 (write path, asynchronous upload), §8 (two repository
  handles per domain), Q8 (LWW), and the 047 single-writer actor
  ([[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]).
- **How a slice commits today** (`gokopiafp/createsnapshot.go`,
  `CreateSnapshot`, the `subpath != ""` branch):
  1. refresh both handles, `current := LatestSnapshot(source)` → X;
  2. `buildSpliceRoot` (`overlay.go:827`) rebuilds only the chain of
     directories from X's root down to the subpath and inserts this
     slice's overlay there; every sibling subtree is X's, untouched;
  3. upload, `SaveSnapshot` of the whole source tree, lineage-parent tag =
     this store's `baseManifest`.
- Sequential commits are correct (`TestSubpathSlicesShareOneLineage`,
  `subpath_splice_test.go`): the second slice's step 1 sees the first
  slice's snapshot.
- **The gap (found by reading the code, 2026-11-05; not reproduced).**
  Each mounted domain runs in its own `Provider.appex` process. The 047
  actor orders commits only within one session, so nothing orders slice
  A's commit against slice B's. The step 1 → step 3 window includes the
  whole upload, which can take minutes.
  - A and B both read X; A saves X+A; B saves X+B.
  - The latest is X+B, whose copy of A's subpath is X's old version. A's
    edit survives only in snapshot X+A, until retention expires it.
  - Probably worse: A's store base is now X+A. On A's next working-set
    rebase (`session.rebaseToLatest` → `gokopiafp.Rebase`), X+B is newer
    by StartTime, so it looks like an external change; A's clean records
    under the slice would move to X's old content. A's own mount would
    then show the edit undone. (Inferred from `rebase.go`; to be
    confirmed by the test in Task 1.)
  - Nothing detects it: the 047 lineage check covers deleted names, and
    nothing after `SaveSnapshot` compares the new latest against X.
- The same race applies across Macs: two Macs mounting different slices of
  one source each run their own commits, and an in-container lock can't
  reach the other Mac.

## Task

1. **Reproduce first, before any fix.** A fake-repo test (fake-repo
   harness in `session/fakerepo_test.go`, or the real fixture as in
   `subpath_splice_test.go`) with two slice sessions of one source, each
   with a dirty edit, where both read the same latest X before either

you are being imprecise. clarify. my opinion:

- one kopia repo created on the vm
- this vm needs one domain
- this domain needs (to start) 1 snapshot
- the domain contains multiple directories
- each directory is mounted in kopiabrowser as a separate sub-domain
- mutate each sub-domain independently. this mutation pattern will be known (deterministically) from the code comprising the mutator.
- analyze (programatically) each resulting snapshot added to the domain
- perhaps we are saying similar things.

   saves (a hook between the splice and `SaveSnapshot`, like the existing
   `afterOverlayHook`). Assert: (a) the latest manifest contains both
   edits; (b) after A rebases onto the latest, A's mount still shows A's
   edit. Expect both to fail today; record the actual result here.

what is the hook and splice?

   > **User (2026-11-05):** create a real backing repo on the vm. run
   > multiple trials against it until the race manifests?

   **Response:** yes, as a second, live reproduction; it doesn't replace the
   hook-based test.
   - The hook test runs in `go test -race`, gives the same interleaving on
     every run, and is the only one that can show "failed before, passes
     after" (acceptance criterion 1). A race found by repeated trials can
     still pass by luck after a fix.
   - The VM trial shows the loss end to end: Finder, fileproviderd, two
     real Provider processes, the 30 s debounce. That's also what checks
     part (b): whether A's own mount reverts.
   - The window is the whole upload of the slower slice, so trials don't
     need luck. Write a large file in slice A (`mkfile 200m`), then a small
     edit in slice B while A is still uploading. That should lose on the
     first trial. A loop just measures how reliable it is.
   - "Real backing repo": `make vm-fixture` already builds a real kopia
     repository on filesystem storage (`/tmp/kopiabrowser-testrepo`), which
     uploads fast. To get minute-long uploads like production, either use a
     bigger file, or point the guest at a disposable cloud bucket (B2/S3),
     never the production repository. **Decide:** is the filesystem
     fixture with a big file enough, or do you want a disposable remote
     bucket?
   - Shape: `tools/vm/race124.sh N` runs N trials over ssh. Each trial:
     reset the fixture, mount the `docs` and `code` slices, write A (big)
     and B (small) at once, wait until both are quiet, run `kopia snapshot
     list` and `ls` on both subpaths in the latest, record lost / kept.
     Mounting slices still needs the picker (`rowclick.applescript`), so
     the script mounts once and reuses the mounts across trials.

2. **Per-source lock on one Mac.** A lock file per source in the App Group
   container (every Provider process shares it), held from "read latest"
   through `SaveSnapshot`. Decide: blocking with a timeout vs. try-lock and
   re-arm the debounce; behaviour when a holder dies (flock releases on
   process exit); the interaction with `snapshotCloseGrace` and the
   close-time flush. Cost: slices of one source commit one at a time.

   > **User (2026-11-05):** idea: one process owns the write queue for
   > everybody and all writes go through the single write queue. (Questions
   > below, answered in "Alternative: one writer process" after the task
   > list.)

3. **Check and re-splice before saving.** After the upload, re-read the
   latest; if it is no longer X, splice onto the new latest and repeat
   (bounded). Re-uploading is cheap: the slice's tree is already in the
   repository and only the ancestor chain is rebuilt. kopia has no
   compare-and-swap on manifests, so this narrows the window but cannot
   close it alone.

   > **User (2026-11-05):** single writer solves much of the below.

   **Response:** on one Mac, yes. With one writer, Task 3 isn't needed
   there: nothing else on the Mac can save between the read and the save.
   Tasks 4 and 5 are about another Mac, and one writer per Mac doesn't
   cover that. Two Macs are two writers again. So 4/5 still depend on the
   multi-Mac decision. If multi-Mac is in scope, Task 3's re-check is the
   cheap first half of Task 4 and is worth keeping either way.

4. **Repair after saving (multi-Mac).** After `SaveSnapshot`, list the
   source's snapshots; if one landed after X that ours didn't include,
   write a follow-up snapshot splicing our slice onto it. Converges
   rather than prevents. Decide with the user whether multi-Mac slices of
   one source are in scope; if not, document that they aren't supported.
5. Check whether a full-source domain's commit path needs the same
   treatment against an external writer (another Mac's slice). 091 forbids
   full-source + subpath coexistence on one Mac only.
6. Update design.md (§7 or Q8: the shared-lineage commit protocol) and the
   runbook (any new log line, lock file location).

Recommendation (2026-11-05, first draft): 2 + 3 together for one Mac; add
4 if multi-Mac slices are in scope. Revised below, after the
one-writer-process discussion.

## Alternative: one writer process (user idea, 2026-11-05)

prototype this one after the test completion

The idea: one process owns the write queue for every domain, and every
Provider.appex sends its writes to it. Answers to each question below.
Statements marked *unverified* come from what I know of Apple's platform
rules and haven't been tried in this project. Check them with a small
throwaway prototype before anything is built on them.

**Can the appex processes talk to one helper process?** Yes, if the
helper is a separate long-running process that every appex can reach. Not
every kind of helper works:
- An **XPC service bundled in the appex** (`Contents/XPCServices`) doesn't
  work. launchd starts one instance per client process, so each slice
  would get its own "single" writer.
- A **login item** (`SMAppService.loginItem`, bundled in
  `Contents/Library/LoginItems`) or a **launch agent**
  (`SMAppService.agent`, plist in `Contents/Library/LaunchAgents`) gives
  one instance per user session. Both register from the app with
  `SMAppService`. The agent form can declare a `MachServices` name, so
  launchd starts it when the first appex connects. A login item runs
  from login on.
- Both need the user's approval. They appear in System Settings → Login
  Items, the user can turn them off, and `SMAppService.status` can come
  back `.requiresApproval`. The app needs a UI for "the writer is
  disabled". With the writer off, either nothing mounts r/w or the
  appex falls back to the lock from Task 2.

without the writer, everything mounts r/o. this will also (conveniently) address
complaints from alpha tester that he wants a way to make sure that there are
never any writes.

**What are the sandboxing constraints on the helper?**
- For a Mac App Store build the helper must be sandboxed. Developer ID
  (today's release, see design.md §8 / 118's sbpl exception) doesn't
  strictly require it, but staying sandboxed keeps the App Store
  option open.
- The helper has its own entitlements, not the appex's. It can carry the
  same App Group (`L3UL39T9CD.org.liqui.kopiabrowser`), `network.client`
  and `keychain-access-groups`. With the same team ID it can read the
  repository credential from iCloud Keychain itself (095), so the
  connection secret never travels over the socket.
- **The write path is the catch.** Today Swift passes Go the *path* of
  the temporary file that FileProvider handed to `createItem` /
  `modifyItem` (design.md Q2). That file is readable inside the appex's
  sandbox, not the helper's. The appex has to send an open file
  descriptor instead: `SCM_RIGHTS` over a unix socket
  (`syscall.UnixRights` in Go), or a `FileHandle` over XPC. Copying into
  the App Group container also works but doubles the disk I/O for
  large files.

confirm please:
- the appex opens the file that needs to be included in the snapshot
- the appex sends the fd for that file to the helper
- the writer provides the fd to kopia
- the snapshot builder will discover some set of virtual shallow records and
open fd
- the problem is how many fd macos permits to be open?
- it requires modifying the kopia api surface?

- `kfp_read` (content fetch) becomes a socket read into the appex's
  buffer, one extra copy per chunk. Likely fine. Check the throughput
  against a large `fetchContents`.

explain why is there an extra copy?

why not have the appex clone(2) the files into a directory that the sandbox-ed 
helper can read from? and the helper can simply remove the clone(2) files when
they are in the snapshotted

**Can the writer put a unix domain socket in the App Group container?**
Probably yes (*unverified*). Every process with the group entitlement can
create and connect to files in the group container, and binding a
`AF_UNIX` socket there is a common pattern for sandboxed app/extension
pairs.
- Gotcha: `sun_path` is limited to 104 bytes. The container path
  `~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/` is about
  75 bytes with a short home directory, so keep the socket name short
  (`w.sock`) and check the length at startup.

- The other option is a Mach service named with the App Group prefix.
  Sandboxed processes in the same group may look up Mach names that
  start with the group ID. That gives `NSXPCConnection` and
  launch-on-connect, but it needs Swift (or cgo XPC) on the helper side.
  A unix socket keeps the helper pure Go. launchd can also start an agent
  when someone connects to a socket (`Sockets` key in the plist). Whether
  `SMAppService.agent` accepts a `Sockets` key pointing into the group
  container is *unverified*.

if there is a compelling advantage to using Mach XPC, cgo would be acceptable.

why is sun_path limited to 104 bytes? why is this not the standard unix maximum path value?

**A pure-Go helper, with the FFI replaced by the socket?** This fits the
current ABI well:
- `kfp_call` is already JSON in, JSON out (`gokopiafp/ffi/ffi.go`), so
  one framed JSON message per call works as is.
- The event callback (`kfp_set_event_callback`) becomes messages the
  helper pushes down each appex's connection.
- `kfp_read` becomes a request with a byte reply.
- `session.Manager` could run unchanged behind a socket listener in a
  `cmd/kopiafpd`. That's a small amount of new Go.
- The bigger change is in Swift. `CKopiaFP` would become a socket client
  with the same Swift-facing API, so the provider code barely changes.
- Benefits: no cgo, and no Go runtime inside a memory-limited appex. Each
  source gets one repository connection and one index cache instead of
  two handles per domain (design.md §8). An upload no longer dies when
  fileproviderd kills or suspends the appex.
- Cost: the helper becomes a single point of failure for every domain.
  If it crashes, all mounts stall until launchd restarts it, and every
  appex needs reconnect logic and a timeout. The 047 actor moves into
  the helper, which now orders commits across domains, per source.

yes. these are all good benefits.

**Does the helper have different sandboxing constraints?**
- Sandboxed, it has the same kinds of entitlements as the appex. It
  isn't bound by the extension lifecycle and memory limits, and that's
  the real gain: long uploads, background maintenance, and staying alive
  between fileproviderd's calls.
- Unsandboxed (Developer ID only) it could reach files outside its
  containers. Nothing in kopiabrowser needs that today. Note it as an
  option, not a reason to do it.
- One thing it might *lose* (*unverified*): whether a non-extension
  process can call `NSFileProviderManager(for:)`
  `signalEnumerator`/`reimportItems` for a domain. The main app can. If
  the helper can't, it has to ask the owning appex, or the app, to
  signal. That matters for the next point.

**Does it let Put Back cross slice boundaries without materializing?**

I think you are using "slice" to mean "subdomain".  If you are, don't. rewrite
this document to use subdomain when you mean "a subtree of the global filetree
provided by a single appex"

Mostly yes:
- One process holds every slice's store for a source. A Put Back from a
  snapshot that lands in another slice can then be a `Store.Graft` into
  that slice's store (069), followed by one commit, with no content
  copied through Finder.
- It still has to make the target domain's fileproviderd re-enumerate
  (the signal question above).

confirm: there is 1 fileprovidered per kopia repo?
so helper can forward requests from finder extension to the target appex process
make a note to 064 which already captures the need for this and presupposes the
implementation of a central broker. the helper process can do this.

- 061's file-rooted Put Back rules still apply.

don't understand.

**macOS and iOS diverge.**
- iOS has no login items or launch agents. A third-party extension
  can't run or reach a shared long-running helper, so iOS keeps the
  in-process c-archive.
- Your proposal, *a future iOS build supports only one r/w subpath
  domain per source at a time*, removes the race there, because there's
  only one writer per device.
- Keep the Go session layer behind one interface with two transports:
  in-process (cgo, iOS) and socket (macOS helper). The JSON protocol is
  the same in both, so the provider code is shared.

**What this means for 124.**
- One writer is a big architecture change: a new target, `SMAppService`
  registration and approval UI, an fd-passing write path, reconnect
  logic, and an update to design.md Q1, which chose (a) c-archive over
  (b) helper and called the helper "awkward under appex
  sandbox/lifecycle rules".
- It fixes the one-Mac race by construction. It doesn't fix multi-Mac.

why do you bring up multiple clients when rebase already has to do this? argument:

- client 1 writes a snapshot to the domain. this takes the domain's topmost snapshot from s1 to s2.
- client 2 has a r/w top against s1 with deltas
- client 2 needs to ask repo if domain's topmost snapshot has changed before writing its s2' against s1?

isn't this 034? confirm this.

also create another issue to simplify rebase. our implementation can better
leverage the write-once property of kopia to simplify how we address multiple
clients.

- Suggested split:
  - **124 keeps Task 1** (the hook test plus the VM trial), which is
    needed either way.
  - Then pick one:
    - **(i)** Ship Tasks 2+3 now (lock plus re-check; small, can be
      thrown away later).
    - **(ii)** Treat the risk as paused, since every host domain is
      unmounted, and go straight to one writer.
  - **New issue** for the one-writer process: verify the four
    *unverified* points with a throwaway prototype first (group-container
    socket, `SMAppService.agent` launch-on-connect, fd passing of a
    FileProvider temp file, `signalEnumerator` from the helper), then
    the design.md Q1 revision.
- **Decide:** (i) or (ii); whether to file the one-writer issue; whether
  multi-Mac slices of one source are in scope (Task 4/5).

## Acceptance criteria

- The Task 1 test exists, failed before the fix, and passes after it,
  under `go test -race`.
- Two slices committing with overlapping windows produce a latest manifest
  containing both slices' edits, and neither mount reverts its own edit on
  the next rebase.
- No regression in `TestSubpathSlicesShareOneLineage` or the 047/092
  tests; `cmd/actionaudit` clean on a live two-slice run (runbook §9 makes
  it mandatory for write-path / snapshot changes).
- design.md and runbook updated.

## Notes

- Live state, 2026-11-05 (stale: the user unmounted every host domain later that day): several subpath slices were mounted on the host.
  Until this is fixed, overlapping commits in two slices of one source
  (e.g. a build touching both within one debounce window) can lose edits
  from the current tree. They stay recoverable from the earlier snapshot
  until retention removes it.
- Before trusting that a live loss already happened, check with
  `cmd/actionaudit` and `kopia snapshot list` (read-only); never touch the
  production repo to reproduce this. The live check belongs in the VM
  ([[123-vm-test-tooling]]).
- Related but separate: [[075-ui-mount-state-stale-when-backing-snapshot-removed]]
  item 3 (a slice whose subpath was deleted in the latest snapshot).


Rewrite this to adjust for:

1. standardize nomenclature for domains, subdomains etc. update design.md based on nomenclature section below
2. let me review the updated design.md
3. update the language in this document to use the agreed upon words
4. divide this into actions:
	- testing
	- one writer prototype
	- on writer leveraging for cross (sub)domain non-materializing copies. (i.e. update 064)

And create issue for simplifying rebase

# Nomenclature

- There is a single kopia repository aka repo
- Inside the repo, there are many kopia top level domains. abbreviated this *kTLD*
- Example from `kopia snapshot list`: `rjkroege@adaskin:/a` and `rjkroege@adaskin:/Users/rjkroege/wrks/bahhumbug' are both kTLD
- in each kTLD, there can be many r/o snapshots
- each kTLD has a *mutable top* which becomes a snapshot when a commit happens
- each KopiaBrowser UI mount action creates either mount of the whole kTLD or many kTLD/subpaths.
- the mutable mounted kTLD and kTLD/subpaths must be disjoint. 
- when a kTLD/subpath is mounted, this receives its own appex process and is a *subdomain*
- there can be any number of r/o mounts. there is no need to enforce the disjoint property on r/o mounts.
