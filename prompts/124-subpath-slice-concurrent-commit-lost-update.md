---
id: 124
title: "Two r/w subdomains of one kTLD that commit at overlapping times can lose one subdomain's edits: read-latest → splice → save is not atomic across Provider processes"
status: done
priority: high
type: bug
created: 2026-11-05
updated: 2026-11-07
tags: [subdomain, subpath, lineage, snapshot, concurrency, data-loss, one-writer]
---

Terms as in design.md §0: repo, kTLD, snapshot, mutable top, commit,
mount, subdomain (the subtree one Provider.appex process provides),
r/w and r/o subdomain.

## Restart notes (2026-11-06, third pass: the writer is built)

- The user said "build the writer as you propose" (2026-11-06). Built and
  deployed to the VM; see "B2: the build". This is the fix.
- **The fix in one line:** every r/w subdomain's session now lives in
  KopiaWriter, and `gokopiafp.CreateSnapshot` holds a per-kTLD lock
  (`lockSourceCommit`) from reading the latest snapshot through the save.
- A1 now passes and has no gate. It also checks that A's commit can't
  complete while B is parked; without the lock it fails as before.
- The B1 prototype is gone (`tools/proto124` deleted, the Debug
  WriterProbe removed).

## Restart notes (2026-11-06, second pass)

- **Action A is done:** the bug is reproduced both ways. A1
  (`gokopiafp/subpath_race_test.go`) fails on (a) and (b) as predicted;
  A2 on the VM lost 15 of 20 subdomain-rounds from the latest snapshot and
  every one of the 4 mounts reverted rounds it had written. Results under
  A1 and A2 below. Nothing is fixed yet.
- A1 is gated: it skips unless `KFP_TEST_124=1`, because it fails until
  the fix lands. Drop the gate in the fix's commit.
- A2 tooling: `tools/vm/race124.sh` (setup / slow / mutate / analyze /
  status) and `gokopiafp/cmd/race124` (mutate + analyze). The app's
  `--import-descriptor` hook takes `"subpaths": [...]`, which mounts one
  r/w subdomain per subpath (Debug and Release; it's a scripting hook).
- The guest is left with the A2 run in place: 4 subdomains `R124-*`
  mounted from the gofakes3 repo, gofakes3 running shaped.
- **Action B1 (prototype) is done too:** every check passed except the
  expected one (the unix socket has no peer check). Results under
  "B1 results". Waiting on the user's build/no-build decision (B2).
- The prototype is throwaway: `tools/proto124/` (kbwriter agent, build
  script, ad-hoc test client), a Debug-only `--writer-register /
  --writer-unregister / --writer-status` app hook, and a Debug-only
  `WriterProbe` in `Extension.swift` that does nothing unless
  `/tmp/kopiabrowser-testrepo/writerprobe` exists. Remove all of it when
  the real writer is built, or if the decision is no.
- Guest state: kbwriter is registered (`SMAppService` status `enabled`);
  the probe flag is removed. Unregister with
  `open -n ~/Deploy/KopiaBrowser.app --args --writer-unregister`.

## Restart notes (2026-11-06, first pass)

- Nothing was implemented then. Branch `124-subpath-slice-concurrent-commit-lost-update`,
  rebased onto `main` at `3d0429b4` (075 merged).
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
  history (`3225438f`). Each comment is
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

**Result (2026-11-06): both fail, as predicted, with no data race.**
`TestSubpathConcurrentCommitsKeepBothEdits` in
`gokopiafp/subpath_race_test.go`, with the new `afterLatestHook(subpath)`
in `createsnapshot.go` (nil in production). Subdomain A = `docs`
(edits `notes/meeting-01.md`), B = `code` (edits `src/file01.go`):

```
(a) latest snapshot lost A's edit: docs/notes/meeting-01.md is
    "f a11dd116… 63", A committed "f 4861ff64… 22"
(b) A's store reverted A's own edit after rebase: docs/notes/meeting-01.md
    object a11dd116…, A committed "f 4861ff64… 22"
```

So the inference from `rebase.go` holds: A's next poll treats X+B as an
external change and moves A's clean record back to X's content. The
mount then shows A's edit undone. Run it with
`KFP_TEST_124=1 go test -race -run TestSubpathConcurrentCommitsKeepBothEdits .`
in `gokopiafp`; it skips otherwise until the fix lands.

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

**How to run it (built 2026-11-06):**

```sh
make vm-deploy && make vm-make-repo     # app + kopia CLI, fixture tree
tools/vm/race124.sh setup               # S3 repo on gofakes3, 1 snapshot, 4 r/w subdomains
tools/vm/race124.sh slow -latency 1s -latency.jitter 300ms \
    -bandwidth.up 256Kbit -bandwidth.down 4Mbit -bandwidth.shared
tools/vm/race124.sh mutate -rounds 5 -gap 90s
# wait a few minutes for the last round's debounce + commits
tools/vm/race124.sh analyze             # exit 1 on losses or reverts
```

- `setup` builds the repo with `kopia repository create s3 --disable-tls`
  against gofakes3 on `127.0.0.1:9000`, sets `--keep-latest=10000` so the
  analyzer sees every snapshot, takes one snapshot of the fixture tree,
  and attaches the guest app with `--import-descriptor` and
  `"subpaths": ["docs","code","media","meta"]`. The mounts are
  `~/Library/CloudStorage/KopiaBrowser-R124-<subpath>`.
- RepositoryPolicy accepts S3 with `doNotUseTLS`, and Provider.appex's
  `network.client` reaches `127.0.0.1`. Both confirmed by the run.
- gofakes3 has no runtime control endpoint, so `slow` restarts it; kopia
  rides that out with retries.
- 1 s per request is enough: every commit makes dozens of requests, so the
  four subdomains' commits, whose debounce windows end together, always
  overlap.

**Result before the fix (2026-11-06, 5 rounds, 90 s apart):** 21 snapshots
(1 seed + 4 per round, 0.05–0.5 s apart in start time).

```
   0 10:34:16.407 83a72796  docs={}  code={}      media={}    meta={}
   1 10:35:07.689 f65309a3  docs={}  code={}      media={1}   meta={}
   2 10:35:07.942 f20762cf  docs={}  code={}      media={}    meta={1}
   3 10:35:08.218 b0e2754b  docs={1} code={}      media={}    meta={}
   4 10:35:08.631 97e4d322  docs={}  code={1}     media={}    meta={}
   …
  17 10:41:08.480 eeffba0a  docs={5} code={1,2}   media={4}   meta={3}
  18 10:41:08.564 cc8b0a1f  docs={}  code={1,2}   media={4,5} meta={3}
  19 10:41:08.566 97a1838b  docs={}  code={1,2,5} media={4}   meta={3}
  20 10:41:08.795 7a793a85  docs={}  code={1,2}   media={4}   meta={3,5}
summary: lost=15 never-committed=0 reverted-in-mount=4 (subdomains)
REVERTED IN MOUNT: docs  rounds [1 2 3 4 5] written but no longer in the mount (mount={})
REVERTED IN MOUNT: code  rounds [3 4 5]     written but no longer in the mount (mount={1,2})
REVERTED IN MOUNT: media rounds [1 2 3 5]   written but no longer in the mount (mount={4})
REVERTED IN MOUNT: meta  rounds [1 2 4]     written but no longer in the mount (mount={3,5})
```

- Each snapshot carries only its own subdomain's newest round plus
  whatever survived from older ones: every commit in a round spliced onto
  the same stale X. Only a round that happened to commit last in its group
  survives (code 1 and 2, meta 3, media 4).
- The mounts don't diverge from the latest; they follow it. Each mount
  rebased onto a sibling's snapshot and dropped its own rounds, so the
  user sees their files vanish. docs lost its whole `m124` folder.
- The edits are still in the earlier snapshots (each round is in the
  snapshot its own subdomain saved), so nothing is gone from the repo
  until retention removes those snapshots.

Afterwards, `cmd/actionaudit` against a copy of each guest store, never a
live `store.bbolt` (runbook §9). Not run yet: the losses are already
explained by the snapshots themselves. Swift tests: `make vm-test-swift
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

> **User (2026-11-06):** confirm: this would require cgo for the code to
> read the keychain?

For a pure-Go writer, yes. Today Swift reads the record
(`KeychainBackend.swift`, `SecItemCopyMatching` with
`kSecUseDataProtectionKeychain`) and hands Go the config JSON; Go never
touches the keychain. A Go binary would have to call Security.framework
through cgo for the same query. The writer also has to be signed with the
`keychain-access-groups` entitlement either way; a plain `go build` binary
isn't, so it needs a codesign step with an entitlements file.

The way around it: make the writer a small **Swift** executable that links
the existing `libkopiafp.a` c-archive, exactly as Provider.appex does now.
Then the keychain read is the existing `RepositoryStore` code, the Mach XPC
listener is `NSXPCListener(machServiceName:)` or libxpc called from Swift,
and there is no new cgo at all: the cgo boundary stays where it is
(`gokopiafp/ffi`). This changes the recommendation in "Pure-Go writer"
below; B's prototype tries the Swift host first.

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

> **User (2026-11-06):** I think that FileProvider *requires* this.

Probably true in practice, not confirmed. fileproviderd stages the temp
file it passes to `createItem` / `modifyItem` on the volume that holds the
FP domain's folder (`~/Library/CloudStorage`, the Data volume), and the
App Group container is on the same volume, so `clonefile` should succeed.
Apple's documentation doesn't promise it. The B1 prototype checks
`st_dev` of both paths and the `clonefile` result on a real `modifyItem`,
and the copy fallback stays for the case where it fails.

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

> **User (2026-11-06):** what is mangos

mangos (`go.nanomsg.org/mangos/v3`) is a pure-Go implementation of the
nanomsg "scalability protocols": REQ/REP, PUB/SUB, BUS, PAIR and so on,
over transports including `ipc://` (unix domain sockets) and `tcp://`.
064 tried it (v3.4.2) as a PUB/SUB bus between per-domain appex processes
(064 direction 5) and verified the cross-process unix-socket part
unsandboxed. For the writer it would only be framing over a socket; a
plain `net.Listen("unix", …)` with length-prefixed JSON does the same
without the dependency.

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

### B1 results (2026-11-06, VM guest, macOS 27, Debug build)

**Setup.** `kbwriter` is a Swift command-line program
(`tools/proto124/kbwriter/main.swift`) compiled with `swiftc`, linked
with the existing `libkopiafp.a`, given an embedded Info.plist
(`org.liqui.kopiabrowser.writer`), and signed with the Apple Development
identity, hardened runtime, and its own entitlements: `app-sandbox`, the
App Group, `network.client`. `tools/proto124/build.sh` copies it to
`KopiaBrowser.app/Contents/MacOS/kbwriter` and its launchd plist to
`Contents/Library/LaunchAgents/org.liqui.kopiabrowser.writer.plist`
(`BundleProgram`, `MachServices` =
`L3UL39T9CD.org.liqui.kopiabrowser.writer`), then re-signs the app with
`--preserve-metadata`. Run after `make vm-build`, then
`NOBUILD=1 make vm-deploy`. The Provider side is `WriterProbe` in
`Extension.swift`.

| check | result |
|---|---|
| `SMAppService.agent(plistName:).register()` from the sandboxed app | ok, status `enabled` at once: no approval prompt on the guest. launchd lists it as `managed_by = com.apple.xpc.ServiceManagement`, `state = not running` until used. |
| launched on demand by a sandboxed Provider.appex's Mach lookup of a name in the App Group prefix | **yes.** The first `xpc_connection_create_mach_service` from a Provider started it. **One** kbwriter (pid 10892) served all four Provider processes (pids 10889, 10894, 10895, 10896), one per subdomain. This is the property 124 needs. |
| peer code-signing requirement, our appex | accepted. Requirement `anchor apple generic and certificate leaf[subject.OU] = "L3UL39T9CD"`, set on both ends with `xpc_connection_set_peer_code_signing_requirement` (rc 0). |
| peer code-signing requirement, an ad-hoc-signed client (`tools/proto124/badpeer.swift`) | **refused.** The writer logs `Peer Forbidden` and libxpc logs "Received message forbidden due to code signing requirement"; the client gets `Connection interrupted` and no reply. |
| Go c-archive in the writer | works. `kfp_call` from Swift in kbwriter returns `session.Manager`'s JSON (`unknown op "proto124.ping"`). So the writer can be Swift + the existing archive, with no cgo libxpc in Go; see the keychain answer above. |
| `clonefile` of FileProvider's temp file into the App Group container | works. On `createItem`, the temp file is `~/Library/Application Support/FileProvider/<uuid>/wharf/wharf/propagate/<n>`, same `st_dev` as the group container (both `/System/Volumes/Data`), `clonefile` rc 0. |
| writer reads and removes the appex's clone | ok (17 bytes read, file removed). |
| `NSFileProviderManager(for:).signalEnumerator(for: .workingSet)` from the writer | ok for all four FP domains (`getDomains` returned 4). This is what action C needs. |
| unix socket `w.sock` in the group container (fallback) | works from the sandboxed Provider and the sandboxed writer (bound and connected by relative name after `chdir`). As expected, also open to any unsandboxed process of the user: `nc -U w.sock` got a reply. A socket writer would need its own peer check (`LOCAL_PEERTOKEN` + `SecCode`). |

Noise in the logs: every probe call ends with `Connection invalid` on
both sides. That's the probe's own `xpc_connection_cancel` after each
call, not a failure.

Not covered by B1:
- **Keychain.** kbwriter has no `keychain-access-groups`: that
  entitlement is restricted and needs the writer's own App ID in the
  provisioning profile. Reading the repo credential from the writer is
  untested.
- Writer death and reconnect, idle exit, and memory under a real commit.
- **Release / Developer ID signing**, and whether a notarized build shows
  the "Background Items Added" notification or needs approval
  (`.requiresApproval`).
- B3 (re-running A1 and A2 through the writer) needs the writer to do the
  commits; that's the build step, not the prototype.

**Recommendation:** build it, as Swift kbwriter + `libkopiafp.a`, with
Mach XPC and the peer requirement. Drop the unix socket fallback, since
XPC worked everywhere it has to. First steps of the build issue:
1. A real Xcode target with its own App ID and profile (for
   `keychain-access-groups`).
2. Move `session.Manager` into the writer, and turn `CKopiaFP` in the
   appex into an XPC client with the same Swift API.
3. Re-run A1/A2 (B3).
4. Revise design.md Q1.
3. Re-run A1 and A2 against it.

### B2: the build (2026-11-06)

**Pieces:**
- **`app/Writer` → `KopiaWriter.app`**, an Xcode app target
  (`org.liqui.kopiabrowser.writer`, `LSBackgroundOnly`), embedded by the
  app at `Contents/Library/LoginItems/KopiaWriter.app`, with its launchd
  plist at `Contents/Library/LaunchAgents/org.liqui.kopiabrowser.writer.plist`
  (`BundleProgram`, `MachServices`, `ExitTimeOut` 120).
  - Its entitlements are a copy of the Provider's, generated by
    `tools/gen-entitlements.sh`: sandbox, App Group, `network.client`,
    `keychain-access-groups`, 118's quarantine exceptions (it now writes
    the cache files the Provider clones for fileproviderd), and the Debug
    `/tmp` exception.
  - Xcode's automatic signing gave it the team's wildcard profile, which
    grants `keychain-access-groups` = `L3UL39T9CD.*`. That settles the
    keychain item left open by B1.
  - It links `KopiaExtension.framework` (rpath
    `@executable_path/../../../../../Frameworks`), so it runs the same Go
    archive.
- **Writer process** (`app/Writer/main.swift`):
  - A Mach XPC listener with the team peer requirement.
  - Serves `call` with `KopiaFFI.callInProcess` and `read` with
    `KopiaFFI.readInProcess`, at most 8 MB per message.
  - Injects the Keychain connection into `repo.open`, so the Provider
    sends no secret.
  - Routes Go events to the peer that opened the session, by the new
    `handle` field on events.
  - On SIGTERM, `repo.close`s every session, which flushes pending edits.
- **Provider** (`KopiaExtension/WriterClient.swift`, `KopiaFFI.transport`):
  - Before opening a session it tries the writer, at most every 30 s and
    only while no in-process session is open.
  - Connected, every FFI call goes over XPC. `createItem` / `modifyItem`
    content is `clonefile`'d into `<group>/writer-incoming/`, with a copy
    as fallback, and removed after the call.
  - Not connected, the session opens in-process with `readOnly` forced
    (the user's rule). Unit tests are exempt.
  - If the writer dies, each Provider drops its session and re-signals
    the working set.
- **Go:**
  - `gokopiafp.lockSourceCommit`.
  - `session.Manager` adopts an open session when `repo.open` comes again
    for the same `stateDir` with the same configuration, so a restarted
    Provider doesn't open `store.bbolt` twice. A changed configuration
    closes the old session. Tested in `session/adopt_test.go`.
  - Events carry `handle`.
- **App** (`WriterAgent` in `KopiaBrowserApp.swift`):
  - Registers the agent on every launch. When that turns it on, reloads
    the r/w domains so their Providers reconnect.
  - Shows "Writer off: all mounts are read-only" when it isn't enabled.
  - Hooks: `--writer-status` and `--writer-unregister`.
- **Tooling:** `tools/quit-app.sh` and `tools/vm/deploy.sh` stop
  KopiaWriter (SIGTERM, wait) before replacing binaries. Runbook §0.1
  covers operations. design.md Q1 is revised.

**Live on the VM (2026-11-06):**
- First launch: `notRegistered → enabled`, with no approval prompt.
- The first `createItem` in R124-code started KopiaWriter on demand.
  The Provider logged `writer: connected`, then
  `session opened, handle 1 via KopiaWriter`. `repo.open` used the
  writer's own Keychain read, and the `createItem` content went through
  the clone.

**B3: A2 re-run through the writer (2026-11-06, same settings as before
the fix: 4 subdomains, 1 s latency, 5 rounds 90 s apart):**

```
   1 12:07:14.433 3f94be85  docs={}          code={}          media={}          meta={1}
   2 12:07:31.677 5c20a912  docs={1}         code={}          media={}          meta={1}
   3 12:07:50.182 375e2b0b  docs={1}         code={1}         media={}          meta={1}
   4 12:08:06.947 edec6432  docs={1}         code={1}         media={1}         meta={1}
   …
  19 12:13:50.074 291bd650  docs={1,2,3,4,5} code={1,2,3,4,5} media={1,2,3,4,5} meta={1,2,3,4,5}
summary: lost=0 never-committed=0 reverted-in-mount=0 (subdomains)
```

Before the fix: lost=15, all 4 mounts reverted. Now each round's four
commits land one after another, about 17 s apart (the lock), each on top
of the previous one, and every snapshot carries every earlier round.
`cmd/actionaudit` wasn't run: the snapshots themselves show no loss.

**Other live checks (VM):**
- Swift tests: `make vm-test-swift` passed, ext 158 (1 skipped) and
  app 81.
- `make vm-deploy` stops the old KopiaWriter. The next write started the
  new one and opened `via KopiaWriter`.
- **Writer off** (`--writer-unregister --reload-domains`): the Provider
  logged `KopiaWriter not available … read-only`, and Go refused
  `createItem` with `read-only: domain is read-only`, so nothing reached
  the repo. **Gap:** the shell `echo > file` still succeeded locally. The
  file stays in the mount and fileproviderd retries, because it still has
  the items' old r/w capabilities cached; the error maps to
  `.noSuchItem`. The same thing happens for any domain that turns r/o
  while mounted. A fix would make fileproviderd re-fetch the items'
  capabilities when a session opens r/o for a domain configured r/w (or
  map the error to something terminal). Not filed yet.
- Writer back on (app launch): `enabled`, and the next write went through
  KopiaWriter again.

### B4: Release, host install, writer priority (2026-11-06)

- **Notarized release works.** `make release` needed the new Program
  License Agreement accepted (the user did); Xcode then created the
  Developer ID profile for `org.liqui.kopiabrowser.writer` itself. App and
  nested `KopiaWriter.app` both `accepted, source=Notarized Developer ID`.
  Registration on the host went `notFound → enabled`: no approval prompt.
  The dmg signing still fails on the duplicate Developer ID identities in
  the login keychain (old problem); the installed app is unaffected.
- **Host install** (`dist/export`, `--reload-domains`): the debugexercise
  upload committed via KopiaWriter (`createItem`, then
  `snapshot.completed`), `writer-incoming/` empty after, `stream reset: no`.
- **User: downloads ~1/3 of before.** The writer ran at priority 20 vs the
  Providers' 31-37: the plist had no `ProcessType`, so launchd ran it as a
  `daemon` with "light resource limits" (throttled CPU and I/O). Fix:
  `ProcessType Interactive`, and the writer's work queue at
  `userInitiated`. **launchd keeps the plist from registration time**, so
  the app now stores the plist it registered and re-registers when the
  bundled one differs (`WriterAgent.ensureRegistered`). VM: writer at
  priority 37, `spawn type = interactive (4)`.
- **VM benchmark** (`tools/vm/readbench.sh cold N MB`, fresh random files,
  unshaped gofakes3, so CPU and disk bound):

  | parallel files | writer, before | writer, after | in-process (`WRITER=off`) |
  |---|---|---|---|
  | 1 x 512 MB | 58 MB/s | 56 | 54-56 |
  | 4 x 256 MB | 198 (aggregate) | 195 | 181 |
  | 8 x 128 MB | 206 | 202 | (disk full, discarded) |
  | 16 x 64 MB | | 202 | |

  The XPC read path costs nothing measurable, and separate downloads run
  side by side (16 at once: 27 writer threads, no crash). The idle VM
  can't show the priority throttling; the host re-test with the fixed
  release decides whether that was the user's slowdown.
- **Open:** launchd still sets `jetsam thread limit = 32` on the writer;
  not tested past ~27 threads (several domains downloading at once).
- **Found, not 124:** the prefetch cache is bounded by file count
  (`prefetch.DefaultMaxFiles = 64`), not bytes; benchmark files filled
  the guest disk (8.5 GB in one domain's `store/prefetch`). Not filed yet.
- **Scope bug, not fixed:** r/o domains also go through the writer
  whenever it's up (`connectWriterIfNeeded` runs for every session). The
  design only needs r/w subdomains there.

**Not done yet:**
- Host re-test of download speed with the priority fix.
- Reads still copy bytes over XPC. 124 "Reads" proposed having the writer
  fill a file instead; that's an optimization, not needed for correctness.
- iOS keeps in-process, unchanged.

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

## Closed (2026-11-07)

Fixed by KopiaWriter (8970163e, ea61ea23), live-verified on the VM and
installed on the host. The download-speed question (the host re-test with
the priority fix, and the XPC read path) moves to
[[128-download-now-much-slower-than-kopia-restore]], which carries any
performance fixes if they turn out to be needed. Follow-ups filed:
[[129-writer-only-remove-go-from-appex]] (all sessions through the writer,
including r/o; replaces the B4 "scope bug" note),
[[134-writer-jetsam-thread-limit]] and
[[135-rw-capabilities-cached-after-domain-turns-ro]].
