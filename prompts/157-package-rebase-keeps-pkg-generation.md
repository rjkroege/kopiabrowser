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

## Findings

2026-11-10, group B of prompts/164, with decision 12.

- **Confirmed.** Un-skipped `TestPackageRebaseChangesVersionWhenTreeChanges`
  (real fixture repository); before the fix:
  ```
  --- FAIL: TestPackageRebaseChangesVersionWhenTreeChanges
      package_fidelity_test.go:171: CONFIRMED: package version "pkg:1" is unchanged although its tree changed in the rebase
  ```
  The test now goes through the working-set feed (`workingSetChanges`)
  and also asserts that the package is on it with the new version
  (acceptance criterion). Green after the fix; red again with the bump
  disabled.
- **Fix** (`store/store.go` `advanceBaseLocked`, used by `AdvanceBase` and
  155's `AdvanceMovedBase`): when a rebase replaces a package root's Base
  with one of a different ObjectID, `Generation` is bumped, so the item
  reports `pkg:<gen+1>`. Any change inside a package changes the package's
  own directory ObjectID (content-addressed), so the root alone covers
  descendants; rebaseDir already puts the root in `Updated`, which feeds it.
  A commit doesn't go through `AdvanceBase`, so a local edit's version
  survives its commit (no 050-style refetch).
- **Seeding from the Base ObjectID: not done.** `pkg:0` for every package
  faulted in from a snapshot is per item ID: one item never holds two trees
  at one generation now (a local edit or a rebase bumps it; a package that
  changed kind or vanished is forgotten and re-registered under a new ID).
  Two domains share no item namespace. Putting the ObjectID in the version
  would change it on every commit and refetch locally edited packages.
- **Decision 12 (`dir-version` info only, except packages): already true
  in the code**, so no behaviour change was needed: `fpcheck.Consistency`
  sends only `it.Type == "d" && it.PackageType == ""` to `dir-version`
  (info); a package falls through to `content-version`/`structural-version`
  (real findings). fpaudit's built-in limit is keyed `d/version`, and a
  package's type is `pkg`, so its version difference is a MISMATCH. Pinned
  with `fpcheck.TestDirVersionInfoOnlyExceptPackages` and
  `fpaudit.TestPackageVersionIsCompared` (both green on first run, since
  the behaviour existed). The `dir-version` description, runbook §4
  (fpaudit) and design.md §5.2 (packages) now say so.
