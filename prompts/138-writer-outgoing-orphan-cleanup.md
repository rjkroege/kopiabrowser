---
id: 138
title: "Nothing cleans up writer-outgoing (and writer-incoming): a crash between the writer's write and the Provider's move leaves files in the App Group"
status: done
priority: low
type: bug
created: 2026-11-08
updated: 2026-11-13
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

## Update 2026-11-13: done

`WriterClient.sweepStaging` (`WriterClient.swift`) removes entries in
`writer-incoming` and `writer-outgoing` older than 10 min and logs each.
Age comes from ctime: a clone keeps its source's mtime and birth time, so
those would make a just-staged file look old. KopiaWriter runs the sweep at
start and hourly (`Writer/main.swift`), since it outlives the Providers
whose leftovers it cleans. Four tests in `WriterStagingSweepTests`
(`SharedConstantsTests.swift`).

VM: a file (mtime backdated to 2020) and a package directory planted at
08:29:53. Writer starts at 08:34 and 08:35 kept both (under 10 min). Restart
at 08:40:32 removed both ("638 s old") and logged "staging sweep removed
2 entries". Gate (§10) on 1198faaf: make test; vm-build, deploy, health;
vm-test-swift: ext 221 and app 91, 0 failures; vm-e2e;
vm-package-roundtrip; vm-fixture; vm-ui-smoke. All pass. Not deployed to
the host.
