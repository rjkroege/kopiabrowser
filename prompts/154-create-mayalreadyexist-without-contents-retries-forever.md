---
id: 154
title: "createItem with .mayAlreadyExist and no contents for a file opens \"\", answers op-failed and is retried forever"
status: backlog
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, createItem, mayAlreadyExist, error-mapping, 120]
---

## Goal

A reimport (`.mayAlreadyExist`) of a file with no contents must get a
header-conformant answer, never a retry-forever `.serverUnreachable`.

## Context

- Found by [[148-fp120-mutation-answers-create-modify-delete]] (120
  sub-prompt H). Reachable only on a reimport.
- `NSFileProviderReplicatedExtension.h`, `createItemBasedOnTemplate`, the
  `.mayAlreadyExist` paragraph. When there is no match and no contents, the
  header asks for a nil item.
- 148's decision proposal 2 (`.mayAlreadyExist` matching: same parent,
  name and type, then size and mtime against a clean record) is still
  waiting on the user. This bug is the narrow fix that doesn't depend on
  that decision.
- Code: `app/KopiaExtension/Extension.swift` `createItem`, the Go create
  path (`os.Open("")`).

- **User decision (2026-11-10, [[164-fp120-decisions-and-followup-fixes]] #6):** yes to .mayAlreadyExist matching, cheapest first: same parent, name and type; for a file, also size and mtime (to the second) against a clean record; a directory by name and type. No match and no contents: return a nil item. No content hashing.

## Task

1. Write a failing test: a file template with `.mayAlreadyExist` and a nil
   contents URL.
2. Answer per the header: a nil item with no error when there is no match.
   Don't open an empty path.

## Acceptance criteria

- The test fails before the fix and passes after (Swift, via
  `make vm-test-swift ARGS=--fixture`).

## Notes

- Design the full matching under 148's proposal 2 once the user decides.
