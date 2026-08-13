---
id: 012
title: "make release target: optimized build, graceful switch"
status: done
priority: medium
type: feature
created: 2026-08-07
updated: 2026-08-12
tags: [build, release, makefile]
---

## Goal

A `make release` target that builds an optimized, stripped release, and a
graceful way to switch a running Debug instance over to it.

## Task

Added `make release` (`Makefile`): forces a fresh `build/libkopiafp.a` built
with `KFPTAGS=release` (cloud-SDK storage backends,
`gokopiafp/backends_release.go`) plus `-trimpath -ldflags "-s -w"`, then
builds the Xcode `KopiaBrowser` target with `-configuration Release`
(Swift `-O`, vs `-Onone` for Debug). Needed a new `GOEXTRA` make variable
threaded into the existing `$(BUILD)/libkopiafp.a` recipe because Debug and
Release Xcode configs both link the *same* `build/libkopiafp.a` path, so
`make release` always forces a rebuild rather than relying on the
file-mtime rule.

## Acceptance criteria

- `make release` → `** BUILD SUCCEEDED **`, produces
  `app/build/Release/KopiaBrowser.app` (and its `.appex`/`.framework`).
- Measured effect: archive size ~40 MB (release, stripped, more backends
  compiled in) vs. ~64 MB (dev, symbols intact, fewer backends); `strings
  build/libkopiafp.a` shows S3/Azure/Storj markers only in the release
  build.
- **Graceful switch:** Debug and Release configurations produce identical
  bundle IDs and share the same App Group container (verified with
  `PlistBuddy` on both `Info.plist`s), so switching a running Debug instance
  is mechanically identical to the existing "pick up a rebuild" procedure:
  quit the Debug app normally (never `kill -9`), then `open
  app/build/Release/KopiaBrowser.app --args --reload-domains`.
- Documented in `runbook.md` §0 under "Release build (`make release`)".

## Notes

Prerequisite for [[031-bundle-kopia-paths-into-release-app]] (bundling the
`kopia-paths` CLI into this same release build) and
[[013-release-target-keychain-icloud-auth]] (gating a Keychain-backed
`CredentialStore` to this target specifically, not Debug).
