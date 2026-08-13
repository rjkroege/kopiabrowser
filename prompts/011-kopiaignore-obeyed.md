---
id: 011
title: "Are .kopiaignore files obeyed while snapshotting?"
status: done
priority: low
type: research
created: 2026-08-07
updated: 2026-08-12
tags: [snapshot, kopiaignore, testing]
---

## Goal

Confirm `.kopiaignore` files are honored during snapshot creation, with a
test proving it.

## Context

`Repo.CreateSnapshot` (`gokopiafp/createsnapshot.go`) calls kopia's own
`snapshotfs.Uploader.Upload(ctx, root, policyTree, si)` with the standard
`policy.TreeForSource` policy tree. `Uploader.Upload` unconditionally wraps
whatever root it's given in `ignorefs.New(...)` unless `DisableIgnoreRules`
is set (it isn't), and the default policy sets `DotIgnoreFiles:
[".kopiaignore"]`. KopiaBrowser's overlay tree (`gokopiafp/overlay.go`,
`BuildOverlay`) serves `.kopiaignore` like any other file, so `ignorefs` can
read and apply it with no special-casing needed on our side.

## Task

Test: `TestSnapshotObeysKopiaignore` (`gokopiafp/createsnapshot_test.go`)
creates a directory with a `.kopiaignore` listing `ignored.txt`, plus
`ignored.txt` and `kept.txt` siblings, snapshots it, and asserts the
uploaded tree contains `.kopiaignore` and `kept.txt` but not `ignored.txt`.

## Acceptance criteria

- `go test ./gokopiafp/... -run TestSnapshotObeysKopiaignore -v` passes.

## Notes

Operational side effect worth knowing: since the ignored file never appears
in the uploaded manifest, `commitSnapshotToStore` can't resolve it and
leaves its store record dirty forever — the file stays visible/editable
locally in Finder, it just never leaves the domain inside a snapshot
(`DirtyCount` stays 1 after commit). Not a bug, just a consequence of
ignoring a locally-modified file.
