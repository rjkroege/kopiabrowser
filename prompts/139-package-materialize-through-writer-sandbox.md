---
id: 139
title: "Check: package.materialize through the KopiaWriter writes straight into FileProvider's temp dir, which the writer's sandbox can't write (as 132 found for content.ensure)"
status: done
priority: medium
type: bug
created: 2026-11-08
updated: 2026-11-09
tags: [writer, packages, sandbox, fetch-contents]
related: [074, 124, 132]
---

## Status (2026-11-09): done

Confirmed and fixed; merged to main as b4ecf66a after the full merge gate.

## Problem (suspected, not verified)

132 found on the VM that the writer (sandboxed launch agent) can't create
files in FileProvider's temp dir (`NSFileProviderManager.temporaryDirectoryURL`):
every `content.ensure` with a `destPath` there failed. The fix
(`2ab4b0cc`) has the writer write into `<App Group>/writer-outgoing` and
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

## Results (2026-11-08, VM, branch 139-package-materialize-writer)

Confirmed. `tools/vm/package-roundtrip.sh` (`make vm-package-roundtrip`)
writes an `.rtfd` (nested folders, an executable, a 300 KB binary file, an
old mtime) into the r/w KopiaTest mount, waits for the snapshot, checks it
with `kopia restore`, unmounts and remounts (`attach.sh --reset`), copies the
package back out of the mount and compares paths, modes, sizes, mtimes and
content hashes.

- Build 9e58c4f3 (before the fix): the snapshot and `kopia restore` were
  correct; copying out of the remounted domain failed (`ditto: … Operation
  timed out`), with `package.materialize failed: … mkdir
  ~/Library/Containers/org.liqui.kopiabrowser.provider/Data/tmp/<uuid>:
  operation not permitted` in the Provider log and writer-stderr.log.
- Fix: `DomainSession.writeForProvider(at:_:)`, shared by
  `ensureMaterialized` and `materializePackage`. Through the writer, Go
  writes into `WriterClient.outgoingPath()` and the Provider moves the
  result into place, removing it on error.
- Fixed build: PASS, no fetchContents failures or writer denials in the
  log, `writer-outgoing` empty afterwards. `make vm-test-swift ARGS=ext`:
  173 tests, 0 failures. (That run included an XCTest stand-in for the
  writer sandbox, since dropped at the user's request in favour of the live
  script; `DomainSession.init` is back to private.)
- `package-roundtrip.sh` is now part of the merge gate (runbook §10).
