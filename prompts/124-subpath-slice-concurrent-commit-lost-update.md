---
id: 124
title: "Two r/w subdomains of one kTLD that commit at overlapping times can lose one subdomain's edits: read-latest → splice → save is not atomic across Provider processes"
status: backlog
priority: high
type: bug
created: 2026-11-05
updated: 2026-11-06
tags: [subdomain, subpath, lineage, snapshot, concurrency, data-loss, one-writer]
blocked_by: [127]
---

Terms as in design.md §0: repo, kTLD, snapshot, mutable top, commit,
mount, subdomain (the subtree one Provider.appex process provides),
r/w and r/o subdomain.

## Restart notes (2026-11-06)

- Nothing is implemented. Branch `124-subpath-slice-concurrent-commit-lost-update`,
  rebased onto `main` at `ae55d1de` (075 merged).
- The user reviewed the 2026-11-05 draft. Their decisions, all folded in
  below:
  - Commits from other repo clients are a rebase problem, out of scope:
    filed as [[126-rebase-before-commit-simplify-rebase]].
  - The live test runs against a local storage server with configurable
    slowness: filed as [[127-slow-storage-test-server]], which blocks
    action A2.
  - The one writer process gets prototyped after the tests (action A)
    are done.
  - Without the writer, everything mounts r/o.
- The user's comments, verbatim, and the earlier draft are in git
  history (`fa7c0c83`). Each comment is
  answered in place below.
- Work is split into three actions: **A** testing, **B** one-writer
  prototype, **C** cross-subdomain copies without materializing, which
  updates 064.
- 075's changes to the commit path that A1 must work around:
  - `session/debounce.go` `doSnapshot` and `session/ops.go`
    `opSnapshotCreate` call `Session.createSnapshotChecked`
    (`session/backing.go`), not `repo.CreateSnapshot`. That wrapper blocks
    commits once a deleted kTLD's contents are collected (075 E2), and
    retries `CreateSnapshot` once after an index refresh on a missing pack
    blob.
  - `session/fakerepo_test.go` gained `createCalls`, `readErr`,
    `refreshes` and `onRefresh`.
- Host: the user unmounted every host subdomain on 2026-11-05, so the
  live risk is paused until they re-add them.

## Goal

When several disjoint r/w subdomains of one kTLD are mounted on one Mac,
a commit from one of them must never drop another's committed edits
from the kTLD's latest snapshot, however their commits overlap in time.

Out of scope: other repo clients (another Mac, the kopia CLI) committing
the same kTLD. That's [[126-rebase-before-commit-simplify-rebase]].

## Context

- The r/w subdomains of one kTLD share one mutable top and one snapshot
  lineage ([[091-subpath-domain-mounts-disjoint-slices-shallow-placeholder]],
  memory `project_091_subpath_mounts_shared_lineage`). 092 added the
  refresh before the splice and the `CheckSliceRootNotWholeSource` guard
  ([[092-improve-subpath-mounting-ui]]). See design.md §0, §4, §7, §8, Q8,
  and the 047 actor
  ([[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]).
- **The splice.** A subdomain's store holds only its own subtree, but a
  commit has to save a snapshot of the whole kTLD. `CreateSnapshot`
  (`gokopiafp/createsnapshot.go`, the `subpath != ""` branch) does this:
  1. Refresh both repo handles, then read the kTLD's current latest
     snapshot, X (`LatestSnapshot`).
  2. **Splice:** `buildSpliceRoot` (`overlay.go:827`) builds a new tree
     that is X's tree except along one path. It rebuilds each directory
     from X's root down to the subdomain's subpath and puts this
     subdomain's overlay (its subtree with local edits) at the subpath.
     Every other subtree is X's, referenced by ObjectID, not copied.
  3. Upload that tree and `SaveSnapshot` it as the kTLD's next snapshot,
     with lineage-parent tag = this store's `baseManifest`.
- **The hook.** `afterOverlayHook` (`createsnapshot.go:32`) is a
  package-level `func()` variable, nil in production. When a test sets
  it, `CreateSnapshot` calls it at one fixed point, so the test can pause
  or interfere there (today: inject an edit after the overlay is frozen).
  It runs after the splice, just before the upload. A1 needs a second
  hook of this kind; see A1.
- Sequential commits are correct (`TestSubpathSlicesShareOneLineage`,
  `subpath_splice_test.go`): the second subdomain's step 1 sees the first
  one's snapshot.
- **The gap (found by reading the code, 2026-11-05; not reproduced).**
  Each subdomain runs in its own Provider.appex process. The 047 actor
  orders commits only within one process, so nothing orders subdomain
  A's commit against subdomain B's. The window from step 1 to step 3
  includes the whole upload, which can take minutes.
  - A and B both read X; A saves X+A; then B saves X+B.
  - The latest is X+B. Its copy of A's subpath is X's old one. A's edit
    survives only in snapshot X+A, until retention expires it.
  - Probably worse: A's store base is now X+A. On A's next poll-time
    rebase (`session.rebaseToLatest` → `gokopiafp.Rebase`), X+B is newer,
    so it looks like an external change. A's clean records under its
    subpath would move to X's old content, and A's own mount would show
    the edit undone. (Inferred from `rebase.go`; A1 confirms or refutes
    it.)
  - Nothing detects it: the 047 lineage check covers deleted names, and
    nothing after `SaveSnapshot` compares the new latest against X.

## Action A: testing (first)

### A1. Deterministic Go test

The goal is to force the bad interleaving (A reads X, B reads X, A saves,
B saves) on every run, so the test shows "fails before the fix, passes
after".
- Real P0 fixture (`tools/mkrepo.sh`, `/tmp/kopiabrowser-testrepo`), at the
  `gokopiafp` level, like `TestSubpathSlicesShareOneLineage`.
  `fakeRepo` can't do it: it doesn't splice, and it holds `f.mu` across
  the whole `CreateSnapshot`, so two commits can't overlap.
- **Two** repo handles (`openTestRepo` twice), one per subdomain. Each
  Provider process has its own handles and index cache, and one shared
  handle would hide the stale read.
- A store per subdomain on two disjoint subpaths of the fixture kTLD
  (`docs`, `code`), each with a known edit.
- A second test hook, `afterLatestHook`, called right after step 1's
  `LatestSnapshot` and before the splice. Unlike `afterOverlayHook`, it
  takes the subpath as an argument, so the test parks only subdomain B:
  1. Start B's commit. It reads X and blocks in the hook.
  2. Run A's commit to completion (X+A).
  3. Release B. It splices onto its stale X and saves X+B.
- Assert: (a) the kTLD's latest contains both edits; (b) after
  `gokopiafp.Rebase` of A's store onto the latest, A's store still has
  A's edit. Expect both to fail today; record the actual result here.
- Run under `go test -race`.

### A2. Live test in the VM (blocked by 127)

> **User (2026-11-06):** you are being imprecise. clarify. my opinion:
> one kopia repo created on the vm; this vm needs one domain; this domain
> needs (to start) 1 snapshot; the domain contains multiple directories;
> each directory is mounted in kopiabrowser as a separate sub-domain;
> mutate each sub-domain independently. this mutation pattern will be
> known (deterministically) from the code comprising the mutator.
> analyze (programatically) each resulting snapshot added to the domain.
> perhaps we are saying similar things.

Yes, the same plan, restated precisely in the agreed terms. The
difference from A1: here the code fixes *what* is mutated, but *when*
commits overlap comes from real timing, slowed down by the 127 server.
A1 fixes both.

1. **Repo:** one kopia repo on the guest, stored on the 127 slow storage
   server (`make vm-fixture` with 127's option).
2. **kTLD:** one kTLD with exactly one snapshot to start. The fixture
   kTLD already has several top-level directories: `docs`, `code`,
   `media`, `meta`.
3. **Mounts:** each directory mounted r/w as its own subdomain from the
   Subpath picker. That gives N subdomains, N Provider processes, and N
   independent commit pipelines. There's no scripting hook for subpath
   mounts (`--add-test-domain` mounts the whole kTLD only). Click them,
   or drive the picker over ssh with `~/Deploy/bin/rowclick.applescript`.
   The guest's screen locks after a few hours idle, which hides every
   window from scripting.
4. **Mutator:** a program (`tools/vm/mutate124`) that writes into each
   mount through the file system, as Finder would. Its pattern is a
   deterministic function of (subdomain, round): e.g. round r in
   subdomain d creates `d/m124/r.txt` containing "d r" and modifies one
   fixed file. Each round writes into all subdomains at once, so their
   debounce windows (30 s quiet, 5 min cap) end together.
5. **Slowness:** 127's knobs set so one commit takes minutes, longer than
   the gap between subdomains' debounce timers. Overlap is then the
   normal case, not luck.
6. **Analyzer:** a program (`tools/vm/analyze124`, Go, read-only on the
   repo) that lists every snapshot of the kTLD added since the start.
   For each, it computes the set of mutator rounds visible in each
   subdomain's subtree and compares that against what the mutator's log
   says was written before that snapshot's start time. It reports:
   - **lost in latest:** a round present in an earlier snapshot but
     missing from a later one, in the same subdomain. That's the bug.
   - **reverted in mount:** after the run settles, each mount's files
     differ from the latest snapshot's. That's part (b).
7. Repeat for M rounds and report counts. Before the fix, expect losses.
   After it, zero losses over M rounds.

Afterwards, `cmd/actionaudit` against a copy of each guest store, never a
live `store.bbolt` (runbook §9). Swift tests: `make vm-test-swift
ARGS=--fixture`, never `make test-swift*` on the host.

## Action B: one writer process (prototype after A)

> **User (2026-11-05):** idea: one process owns the write queue for
> everybody and all writes go through the single write queue.
> **(2026-11-06):** prototype this one after the test completion.

The design: one long-running helper process (the **writer**) owns every
r/w subdomain's store and does every commit. Provider.appex processes
send it their mutations and reads. Commits of one kTLD are ordered
inside one process, so on one Mac the race above can't happen. The old
lock and re-check tasks are dropped: with one writer, nothing else on
this Mac can save between a commit's read and its save.

**Without the writer, everything mounts r/o.** (User, 2026-11-06.) If
the writer isn't running or approved, every subdomain advertises r/o
capabilities. That also answers an alpha tester's request for a way to
be sure nothing is ever written: turn the writer off.

### What kind of helper

- An XPC service bundled in the appex (`Contents/XPCServices`) doesn't
  work. launchd starts one instance per client process, so every
  subdomain would get its own "single" writer.
- **A launch agent registered with `SMAppService.agent`** (plist in
  `Contents/Library/LaunchAgents`) gives one instance per user session.
  With a `MachServices` entry, launchd starts it when the first appex
  connects. A login item (`SMAppService.loginItem`) also works, but runs
  from login on, whether or not anything is mounted.
- Both appear in System Settings → Login Items. The user can turn them
  off, and `SMAppService.status` can be `.requiresApproval`. The app shows
  "writer off: all mounts r/o" in that state.

### Is there one fileproviderd per kopia repo?

> **User:** confirm: there is 1 fileprovidered per kopia repo? so helper
> can forward requests from finder extension to the target appex process.

No. fileproviderd is one system daemon per user session. It serves
every FileProvider domain of every app, and it knows nothing about kopia
repos. On our side, each subdomain gets its own Provider.appex process
(064's finding). So today no single process of ours sees all our
subdomains. The writer would be the first, which is what makes it
usable as the central broker 064 assumed (action C).

### Sandboxing

- For a Mac App Store build the writer must be sandboxed. The Developer
  ID build doesn't strictly require it (118's `sbpl` exception is already
  Developer ID only), but staying sandboxed keeps the store open.
- It has its own entitlements: the App Group
  (`L3UL39T9CD.org.liqui.kopiabrowser`), `network.client`, and
  `keychain-access-groups`. With the same team ID it reads the repo
  credential from iCloud Keychain itself (095), so the secret never
  crosses the IPC channel.
- It isn't bound by the extension lifecycle or extension memory limits.
  Uploads, maintenance and the 047 actor can outlive any one appex.
- Unsandboxed (Developer ID only) it could reach files outside its
  containers. Nothing needs that today.

### The write path: correcting the 2026-11-05 draft

> **User:** confirm please: the appex opens the file that needs to be
> included in the snapshot; the appex sends the fd for that file to the
> helper; the writer provides the fd to kopia; the snapshot builder will
> discover some set of virtual shallow records and open fd; the problem
> is how many fd macos permits to be open?; it requires modifying the
> kopia api surface?

The draft was wrong to propose fd passing. It missed how the write path
already works:
- **Today, at write time, not at commit time:** on `createItem` /
  `modifyItem`, Swift passes Go the path of FileProvider's temporary file.
  Go copies it into the subdomain's delta area,
  `<group container>/domains/<id>/store/delta/<item>.<gen>`
  (`store.writeContent`, `io.Copy` + fsync), before acknowledging. The
  temp file isn't needed after that.
- **At commit:** `BuildOverlay` hard-links each dirty item's delta file
  into a staging dir (`overlay.freezeContent`). The overlay presents the
  tree to kopia through kopia's own `fs.Entry` / `fs.Directory`
  interfaces. Clean items are "virtual shallow" entries: a DirEntry with
  an ObjectID that kopia reuses without opening anything
  (`HasDirEntryOrNil`, design.md §2). kopia's uploader opens dirty files
  by path, lazily, a few at a time (its upload parallelism), and closes
  each after hashing.

So, point by point:
1. The appex doesn't hold the file open. It copies the file into the
   group container right away.
2. With a writer: the appex places the content in the group container
   (see clonefile below) and sends the writer a path. No fd passing.
3. kopia gets paths through the overlay, as now.
4. Clean records open nothing. Only dirty files are opened, during
   upload, a few at a time.
5. fd limits aren't a problem in this design. They would be if we held
   one fd per dirty file across a debounce window: the default soft limit
   for a launchd-started process is 256, raisable with `setrlimit` up to
   `kern.maxfilesperproc`.
6. No change to kopia's API. The overlay already implements kopia's
   interfaces.

### clonefile instead of copying

> **User:** why not have the appex clone(2) the files into a directory
> that the sandbox-ed helper can read from? and the helper can simply
> remove the clone(2) files when they are in the snapshotted

Yes, that's better. On macOS the call is `clonefile(2)` (`clone(2)` is
the Linux process call). It makes a copy-on-write clone in O(1) on APFS,
so a later change to FileProvider's temp file can't affect it.
- The appex clones the temp file into the delta area. The writer reads
  it at commit, and deletes it after the commit, as
  `store.CommitSnapshot` already does for delta content today.
- It needs source and destination on the same APFS volume. Check where
  fileproviderd puts the temp file, and fall back to a copy when the
  clone fails (`EXDEV`, `ENOTSUP`).
- It's worth doing even without the writer: today's `io.Copy` in
  `writeContent` could be a clone with copy fallback. That would be a
  separate small issue; it isn't filed.

### Reads (fetchContents) and the "extra copy"

> **User:** explain why is there an extra copy?

Today Go runs inside the appex, so `kfp_read` decrypts straight into the
Swift buffer: one copy, kopia → buffer. Swift then writes the buffer to
the file it returns to fileproviderd (`DomainSession.read`, 4 MB chunks).
Over a socket, each chunk goes writer → kernel socket buffer → appex,
which is one more copy and a pair of syscalls per chunk. That's the
extra copy.

It can be avoided entirely. fetchContents has to produce a file anyway,
so the writer writes the content straight into a file in the group
container (the prefetch cache's sparse file already lives there,
prompts/018). The appex clones or hands over that file. No bulk bytes
cross the socket, and the IPC only carries "file X range Y is ready".

### Transport: unix socket or Mach XPC

> **User:** why is sun_path limited to 104 bytes? why is this not the
> standard unix maximum path value?

`bind(2)` and `connect(2)` take the socket address as a fixed-size
`struct sockaddr`, copied into the kernel by value, not as a path string
the kernel looks up the way `open(2)` does. BSD's `sockaddr_un` is
`sun_len` (1 byte) + `sun_family` (1 byte) + `sun_path[104]` = 106 bytes,
a size dating from 4.2BSD, when a socket address had to fit in a small
kernel buffer (an mbuf). Linux uses 108. `PATH_MAX` (1024) applies to
path lookup, not to this struct. The usual workaround is to bind a short
*relative* path after `chdir` into the directory. Go's `net.Listen("unix",
"w.sock")` does that relative to the working directory.

> **User:** if there is a compelling advantage to using Mach XPC, cgo
> would be acceptable.

There is, so the recommendation is Mach XPC through libxpc's C API from
cgo, with the same JSON messages:
- **Launch on demand.** An `SMAppService.agent` with `MachServices` is
  started by launchd on the first connection and can exit when idle. A
  socket in the group container needs the writer already running, or a
  launchd `Sockets` entry whose use from `SMAppService` isn't verified.
- **Peer identity.** `xpc_connection_set_peer_code_signing_requirement`
  makes the kernel and launchd check that the peer is signed by our team.
  A socket file in the group container can be opened by any unsandboxed
  process of the user, so the writer would have to check the peer itself
  (`LOCAL_PEERTOKEN` + `SecCode`, also cgo).
- **Lifecycle.** XPC reports peer death and interruption, and can pass
  fds and file handles when needed.
- **Naming.** Sandboxed processes may look up Mach names that start with
  their App Group ID, e.g. `L3UL39T9CD.org.liqui.kopiabrowser.writer`.
  *Unverified for an appex talking to an agent; the prototype checks it.*

The unix socket stays the fallback. It's pure Go, and 064 verified
cross-process unix sockets with mangos (unsandboxed).

### Pure-Go writer

The FFI maps onto messages directly: `kfp_call` is already JSON in and
out (`gokopiafp/ffi/ffi.go`), the event callback becomes messages the
writer pushes, and `kfp_read` becomes "fill file X range Y" (above).
`session.Manager` runs unchanged behind a listener in a `cmd/kopiafpd`.
The bigger change is Swift: `CKopiaFP` becomes an XPC client behind the
same Swift API, so the provider code barely changes.

> **User:** yes. these are all good benefits.

The benefits: no Go runtime inside a memory-limited appex. One repo
connection and index cache per kTLD instead of two handles per
subdomain (design.md §8). Uploads survive appex termination. The 047
actor orders commits across subdomains.

The costs: the writer is a single point of failure for all r/w mounts.
If it dies, they stall (or drop to r/o) until launchd restarts it, so
every appex needs reconnect and timeout logic. design.md Q1 also has to
be revisited: it chose the in-process c-archive over a helper and called
the helper "awkward under appex sandbox/lifecycle rules".

### macOS and iOS diverge

iOS has no launch agents or login items, and a third-party extension
can't reach a shared helper, so iOS keeps the in-process c-archive. The
proposal stands: a future iOS build supports only one r/w subdomain per
kTLD at a time, so it has one writer per device by construction. Keep
the Go session layer behind one interface with two transports,
in-process (cgo, iOS) and XPC (macOS writer), sharing the JSON protocol.

### B tasks

1. Throwaway prototype, outside the product targets, checking:
   - an `SMAppService.agent` with a `MachServices` name in the App Group
     prefix, launched on demand by a sandboxed Provider.appex connecting
     to it;
   - the peer code-signing requirement accepting our appex and refusing
     an unsigned process;
   - `clonefile` from a FileProvider temp file into the group container
     (same volume? `EXDEV`?);
   - `NSFileProviderManager(for:)` `signalEnumerator` called from the
     writer (needed by C);
   - a cgo libxpc listener in a Go binary with JSON round trips;
   - fallback: a unix socket in the group container from both sandboxes.
2. Record the results here, then decide with the user whether to build
   it. Building it is its own issue, with a design.md Q1 revision.
3. Re-run A1 and A2 against it.

## Action C: cross-subdomain copies without materializing (updates 064)

> **User:** I think you are using "slice" to mean "subdomain"... the
> helper can forward requests from finder extension to the target appex
> process. make a note to 064 which already captures the need for this
> and presupposes the implementation of a central broker.

- **Today** ([[064-cross-domain-putback-separate-processes-per-domain]],
  done): Put Back from a r/o pinned subdomain into a r/w subdomain grafts
  by reference, with no re-upload. The pinned subdomain's appex reaches
  the r/w subdomain's appex extension-to-extension through
  `NSFileProviderManager.getService(named:for:)` (`NSFileProviderServicing`,
  064 direction 7) and the app-owned mount table (`DomainConfig`).
- **With the writer:** the writer holds every r/w subdomain's store, so a
  graft from any snapshot into any r/w subdomain is a `Store.Graft`
  ([[069-putback-graft-bypasses-modified-tracking]]) inside one process,
  followed by one commit. It works across kTLDs too: they share one repo,
  and objects are content-addressed. The writer then signals the target
  FP domain (`signalEnumerator`, prototype item B1) so fileproviderd
  re-enumerates it.
- **What it doesn't change:** a plain Finder drag between two subdomains
  still goes through fileproviderd as a read from one and a `createItem`
  in the other, so it materializes. A non-materializing copy needs an
  explicit action (Put Back, or a new "Copy into…" Finder action) routed
  to the writer.
- 064 gets a note: its direction 7 works today; the writer would replace
  it with an in-process graft and become the central broker 064's other
  directions (5 and 6) had to build.

> **User:** (on "061's file-rooted Put Back rules still apply") don't
> understand.

That line was noise, so it's dropped. It referred to
[[061-single-file-source-put-back-workaround]]: a kTLD whose root is a
single file has no directory to graft into, so Put Back there takes a
different path. That's a detail of C's implementation, not a design
constraint.

### C tasks

1. Done in this pass: the note in 064.
2. After B is decided: an issue for writer-brokered grafts and a "Copy
   into…" action, which replaces 064 direction 7.

## Acceptance criteria

- **A:** the A1 test exists, fails before the fix and passes after, under
  `go test -race`. A2 runs M rounds on the 127 server: losses before the
  fix, zero after, and no mount reverts its own edit.
  `TestSubpathSlicesShareOneLineage` and the 047/092 tests still pass.
  `cmd/actionaudit` clean on the live A2 run.
- **B:** prototype results recorded in B, and a build/no-build decision
  with the user.
- **C:** 064 note written; a follow-up issue filed once B is decided.
- design.md and the runbook updated for whatever fix lands.

## Notes

- Live state: no host subdomains are mounted (unmounted by the user
  2026-11-05). When they're re-added, overlapping commits in two r/w
  subdomains of one kTLD can lose edits from the latest snapshot. Those
  edits stay recoverable from the earlier snapshot until retention
  removes it.
- Before trusting that a live loss already happened, check with
  `cmd/actionaudit` and `kopia snapshot list` (read-only). Never touch the
  production repo to reproduce this; live checks belong in the VM
  ([[123-vm-test-tooling]]).
- Open question from the 2026-11-05 draft, not yet answered by the user:
  ship the small lock (old Task 2) as an interim fix before the writer?
  Recommendation: no. The risk is paused while the host has no
  subdomains, and the lock would be thrown away once the writer lands.
- [[125-restore-domain-refused-beside-live-mount]]: 091's
  `canMountSubpath` wrongly refuses r/o pinned subdomains beside a live
  mount of the same kTLD. Only r/w subdomains share the mutable top and
  need disjointness (design.md §0).
- Related: [[075-ui-mount-state-stale-when-backing-snapshot-removed]] item 3
  (a subdomain whose subpath was deleted in the latest snapshot).
