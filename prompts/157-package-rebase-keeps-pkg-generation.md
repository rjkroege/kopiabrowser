---
id: 157
title: "A rebase that changes a package's tree keeps its pkg:<gen> contentVersion, so fileproviderd never refetches the new package contents"
status: backlog
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, packages, item-version, rebase, 120]
---

## Goal

A package's `contentVersion` changes whenever its tree's bytes change, from
a local edit or a rebase (invariant I4).

## Context

- Found by [[149-fp120-fetch-fidelity]] (120 sub-prompt F step 2). The test
  `TestPackageRebaseChangesVersionWhenTreeChanges`
  (`gokopiafp/session/package_fidelity_test.go`) is landed but skipped.
- [[120-sanity-check-extension-fileproviderd-communication]] I4;
  `design.md` §5.2 (packages, prompts/074); [[139-package-materialize-through-writer-sandbox]].
- Also: packages faulted in from a snapshot all start at `pkg:0`, so two
  different package trees can share one version across domains or reopens.

## Task

1. Un-skip the test, and confirm it fails.
2. Fix: bump the package root's generation when a rebase changes its Base,
   or anything registered under it. Consider seeding the generation from the
   Base ObjectID instead of 0.

## Acceptance criteria

- The test passes in `make test`. A rebase-changed package is reported with a
  new version on the working-set feed.

## Notes

- Also noted by 149, not filed: `prefetch.growTo` records the full region
  after a short repository read, which would leave silent zeros if a file's
  recorded size is larger than its object.
