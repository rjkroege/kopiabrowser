---
id: 190
title: "The writer's staging sweep deletes a package download that is still running, and the download can't be cancelled: hours of wasted transfer into an unlinked file"
status: open
priority: high
type: bug
created: 2026-11-29
updated: 2026-11-29
tags: [writer, staging, package, materialize, fetchContents, cancel, 138, 139, 074]
related: [138, 139, 074, 156, 188]
---

## Restart notes (2026-11-29)

**State.** Nothing started, no branch. main is at 965d8fb1 (188 merged),
not pushed. The host runs Release 7c5abc77 (build 3742). That build doesn't
have 188, so the Go log is off and the writer logs no events. On
2026-11-29 the host's writer was stopped with SIGTERM. It exited in under
1 s and launchd restarted it as PID 46522.

**Read first:** this whole file; 138 (staging dirs and the sweep); 139
(package materialize through the writer); 074 (packages are fetched
whole); 156 (sessions outlive their Provider).

**Decide before coding:** the fix options below are still to decide. Ask
the user.

## Seen (host, 2026-11-29)

fileproviderd was busy because of a `dust` run from an rc shell over all of
`~/Library/CloudStorage`. After `dust` ended, KopiaWriter (PID 29374) still
used 20–40 % CPU and downloaded up to about 38 MB/s.

- **The stacks** (`sample`) showed kopia `objectReader.Read`, AES-GCM
  decryption and `iocopy.Copy`: copying object contents out to a file.
- **The open file** (`lsof -a +L1 -p 29374`) was fd 25, NLINK 0: a
  deleted file, 56 308 973 568 bytes:
  `writer-outgoing/7895DA99-…/Data/BAC34BDC-….img`.
  `Data/<UUID>.img` is the layout of a UTM VM bundle, so this was a
  `package.materialize` of a `.utm`. `dust` had a `…2.utm` open on
  one of the mounts.
- **The deletion** is in the unified log, at 13:33:43:
  `KopiaWriter: staging sweep: removed writer-outgoing/7895DA99-…, 5041 s old`.
  5041 s before that is 12:09:42, the time a set of Providers started.
  So the download began around 12:09. The sweep removed it after 84
  minutes, and the writer kept downloading into the unlinked file for
  about 4½ more hours, until it was stopped at 18:05.
- **No Provider logged** a `fetchContents done` or `failed` line for it:
  the call never returned. The Providers restarted several times in
  that window (fileproviderd invalidates idle ones).

If it had finished, `writeForProvider`'s `moveItem` would have failed,
because the source path was gone. All of that transfer was wasted.

## Mechanism

1. **The sweep assumes an old entry is abandoned.**
   `WriterClient.sweepStaging` (`app/KopiaExtension/WriterClient.swift`)
   removes `writer-incoming` / `writer-outgoing` entries whose ctime is
   older than `stagingMaxAge` (10 min). The writer runs it at start and
   then every hour (`app/Writer/main.swift`, the `sweep` timer). The
   comment says an entry in use "lives for one call (seconds; a large
   upload's clone for as long as the writer takes to read it)".
   A `package.materialize` (or a `content.ensure` of a large file) of
   tens of GB over B2 takes much longer than 10 minutes.
2. **The download can't be cancelled.**
   - `Extension.fetchContents` → `DomainSession.materializePackage` /
     `ensureMaterialized` → `writeForProvider` calls `KopiaFFI.call`
     without a `requestID`, so Go's `request.cancel`
     (`session.go`, `m.requests`) can't reach it.
   - fetchContents also sets no `progress.cancellationHandler`.
   - When the Provider that asked dies, the writer's `Peers.remove`
     detaches its sessions, but in-flight calls keep running.
   So the work outlives any caller who could use it.
3. **Packages are fetched whole (074),** so a tool that only lists or
   stats inside a dataless package starts a full download of it. In
   this case that was a VM disk image.

## Fix options (to decide)

1. **The sweep skips entries in use.** The writer tracks the staging
   paths of calls in flight (it sees `destPath` in the request) and the
   sweep leaves those alone. Alternatively, the Provider tracks them,
   but the writer is the one running the sweep. Small change. It fixes
   the deletion, not the waste when nobody is waiting.
2. **Cancel with the caller.**
   - fetchContents passes a requestID and sets
     `progress.cancellationHandler` to send `request.cancel`.
   - The writer cancels a peer's in-flight requests when the peer goes
     (`Peers.remove`).
   - `package.materialize` and `content.ensure` must honour `ctx`
     between objects and chunks.
   This stops downloads nobody will receive.
3. **Both.** Option 1 protects a slow call that still has a caller;
   option 2 ends one that doesn't.
4. *(Separate, maybe not wanted:)* a size cap or a confirmation before
   materializing a huge package. 074 chose "whole package"; this was
   triggered by a disk walk, not a user opening the VM.

Recommendation: 3.

## Verify

- **Swift test:** `sweepStaging` leaves an in-use entry alone, whatever
  its age.
- **Go test:** `package.materialize` with a cancelled ctx stops, and
  leaves nothing at `destPath` (or the caller removes it).
- **Guest:** mount a source holding a large package. Start a fetch of it
  (`cat` a file inside it), then `pkill -KILL -x Provider`. The writer
  should stop downloading within seconds: CPU near 0, `nettop` bytes_in
  flat. A fetch that runs past one sweep with its caller still alive
  should finish and move into place. To test that, set the sweep's age
  or interval short.
- Full runbook §10 list before merging.

## Workaround until fixed

If KopiaWriter is busy with no Provider activity, look for an unlinked
file in staging:

```sh
lsof -a -n +L1 -p $(pgrep -x KopiaWriter) | grep writer-
```

If there is one, stop the writer with `kill -TERM <pid>`. It closes its
sessions, flushing pending edits, and launchd starts it again on the next
connection.
