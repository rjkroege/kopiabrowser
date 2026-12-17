---
id: 170
title: "A file with no read permission (chmod 200) is reported to fileproviderd as readable"
status: done
priority: low
type: bug
created: 2026-11-12
updated: 2026-11-16
tags: [fileprovider, metadata, permissions, 148]
related: [148, 111, 120]
---

## Goal

Either report a no-read file as unreadable, or record the deviation as a
known limit in design.md Q5.

## Context

Found in 148's I6 field table (`fileSystemFlags` row), loose end from the
2026-11-12 triage of 120. `fileSystemFlags` for a file always sets
`.userReadable`; only w/x come from the mode. So `chmod 200` is stored but
answered readable. Same row: directories are always rwx, `chmod 000` keeps
the old mode, `.hidden`/`.pathExtensionHidden` are never stored. None of
these is in design.md Q5 "Limits".

## Task

1. Check what fileproviderd/Finder do with a file answered not-readable
   (can it still be materialized? evicted?) on the guest.
2. Fix if harmless; otherwise add the four deviations to design.md Q5 and
   to tools/fp120-expected.tsv `limits` if fp120 covers them.

## Done 2026-11-16

**Task 1, guest (macOS 27.2, branch build 3a5e0e07, KopiaTest fixture).** Test file `t170.txt`:
- After `chmod 200` and a commit, the item is answered without `.userReadable`.
- Evict (`evictUbiquitousItem` via JXA) → `compressed,dataless`.
- `cat` → "Permission denied", which is right for a write-only file. The file stays dataless.
- `echo more >> f` on the dataless `-w-` file → rc 0. fileproviderd materialized it first: 17 bytes, both lines.
- `chmod 600`, then `cat` → the content is intact.
- Commit in the guest repo: `--w-------  17  t170.txt`, content `hello170\nmore170`.
- No extension or fileproviderd errors after the fixture's own attach.

So the fix is harmless and stays.

**Fix.** `Item.fileSystemFlags` sets `.userReadable` only for 0o400, as for w and x. Directories stay rwx. The tests are `testFileSystemFlagsFromMode` (0o200 → `[.userWritable]`, 0o100) and the I6 chmod loop in `testModifyItemAnswersTheRequest`, which now includes 0o200.

**Task 2.** design.md Q5 Limits now records:
- the r bit is followed;
- directories are always rwx;
- `chmod 000` keeps the old mode;
- `.hidden`/`.pathExtensionHidden` aren't stored.

fp120's expected table has no write-only file, so `tools/fp120-expected.tsv` is unchanged.

**Gate (branch fix-170):**
- `make test` PASS;
- vm-test-swift: ext 224 tests, 1 skipped, 0 failures; app 94, 0 failures;
- vm-ui-smoke, vm-package-roundtrip and vm-e2e PASS;
- vm-fixture.

Merged to main, not pushed. The host is not redeployed.
