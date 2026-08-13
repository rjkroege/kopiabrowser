---
id: 020
title: "Finder Remove Download (de-reify materialized files)"
status: done
priority: medium
type: feature
created: 2026-07-13
updated: 2026-08-12
tags: [finder-ux, fileprovider, eviction]
---

## Goal

A right-click entry in Finder, inside a KopiaBrowser domain, that evicts
selected materialized items — turning them back into dataless placeholders
and reclaiming local disk, while leaving the repository untouched.

## Context

Part of the P0–P4 Finder-UX follow-up phase, layered on the shipped P0–P8
build (`design.md`). See that phase's shared preamble: read `design.md`
first; `ugrep` for code search; `GOMODCACHE=/Users/rjkroege/.go-mod` for Go
commands.

## Task

**RESOLUTION (shipped).** Two routes existed — a custom
`NSExtensionFileProviderActions` entry calling `evictItem`, vs. Finder's
built-in native "Remove Download". The system-native route won: the real
blocker was that materialized files were non-evictable (no content policy);
fixing that (`Item.contentPolicy = .downloadLazily`, plus
`isUploaded=false` on dirty items so un-snapshotted edits are never purged)
makes Finder's built-in action appear with its native icon and recursive
behavior. The custom action was then removed (Info.plist actions can't
carry an icon, so the native item is strictly better).

**Folders — decided: recurse.** Remove Download on a folder evicts every
materialized descendant (the store is walked to find them; `evictItem` on a
directory does not implicitly evict children).

## Acceptance criteria

- Materialize a fixture file (open it), confirm on disk it holds bytes.
- Right-click → Remove Download; confirm it reverts to a dataless
  placeholder (`fileproviderctl dump` shows it non-materialized, `du`
  drops) and the repository is unchanged.
- Re-opening re-fetches it.
- Pinned by `eviction_test.go` / `EvictionSafetyTests.swift`.

## Notes

The custom-action mechanism discussion is retained in git history for
context but is no longer the shipped design — see the RESOLUTION note
above.
