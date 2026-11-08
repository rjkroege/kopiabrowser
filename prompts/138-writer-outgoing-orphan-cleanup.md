---
id: 138
title: "Nothing cleans up writer-outgoing (and writer-incoming): a crash between the writer's write and the Provider's move leaves files in the App Group"
status: backlog
priority: low
type: bug
created: 2026-11-08
updated: 2026-11-08
tags: [writer, disk, app-group, cleanup]
related: [124, 132]
---

## Problem

Through the KopiaWriter, `DomainSession.ensureMaterialized` (132) has the
writer clone the cache region into
`<App Group>/writer-outgoing/<uuid>` (`WriterClient.outgoingPath`), then
the Provider moves it into FileProvider's temp dir. On an error the
Provider removes it. But if the Provider dies (crash, jetsam, fileproviderd
kill) between the Go call returning and the move, the clone stays there
forever. Clones are cheap on APFS until the cache entry is evicted; after
that they hold real blocks, up to a whole file each.

`writer-incoming` (`WriterClient.stageForWriter`, 124: uploads staged for
the writer) has the same shape: "the caller removes the returned path after
the call".

## Fix sketch

At Provider start (or writer start), delete entries in both dirs older
than some minutes; entries in use are seconds old. Or have the writer
sweep them on launch, since every live user of them goes through it.
Log what was removed.

## Acceptance

Unit test of the sweep (age threshold). VM: drop a file into each dir,
back-date it, restart the Provider/writer, see it removed.
