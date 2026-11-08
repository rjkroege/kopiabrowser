---
id: 139
title: "Check: package.materialize through the KopiaWriter writes straight into FileProvider's temp dir, which the writer's sandbox can't write (as 132 found for content.ensure)"
status: backlog
priority: medium
type: bug
created: 2026-11-08
updated: 2026-11-08
tags: [writer, packages, sandbox, fetch-contents]
related: [074, 124, 132]
---

## Problem (suspected, not verified)

132 found on the VM that the writer (sandboxed launch agent) can't create
files in FileProvider's temp dir (`NSFileProviderManager.temporaryDirectoryURL`):
every `content.ensure` with a `destPath` there failed. The fix
(`28035bed`) has the writer write into `<App Group>/writer-outgoing` and
the Provider move the file into place.

`DomainSession.materializePackage` (`app/KopiaExtension/DomainSession.swift`,
~line 496) still passes a `destPath` in the FP temp dir to
`package.materialize`, through the session's transport. When the session
runs in the writer (every r/w session since 124), the writer would write the
package tree there and should hit the same sandbox denial. So fetching a
package's contents (074) on a r/w mount may fail.

Not checked: whether this already fails live, or whether some sandbox
extension makes the dir writable for packages.

## Check

VM: a r/w domain with a package (the fixture has none; add a `.app` or
`.rtfd` to the source, snapshot, mount). Evict it, open it (`ls` inside
or `open`). Look for `fetchContents failed` and sandbox denials
(`/usr/bin/log show --predicate 'process == "kernel" AND eventMessage CONTAINS "KopiaWriter"'`).

## Fix (if confirmed)

As for `ensureMaterialized`: through the writer, materialize into
`WriterClient.outgoingPath()` and move the directory into the FP temp dir;
remove it on error. Shares the 138 cleanup.
