---
id: 007
title: "make test-swift/test-swift-app hangs indefinitely on this machine"
status: done
priority: high
type: bug
created: 2026-08-01
updated: 2026-08-12
tags: [testing, credentialstore, machine-state]
---

## Goal

Diagnose and document why the full Swift test suite hangs forever, since it
blocked validating any Swift-side change.

## Context

`CredentialStore.setPassword` (`app/KopiaExtension/CredentialStore.swift:44`)
writes the P5 dev credential file with
`Data.write(to:options:[.atomic, .completeFileProtection])`. Found
2026-08-01 while validating the [[018-prefetch-cache]] work. Blast radius is
the whole test target: `TestDomainHarness.makeDomain` — the shared setup
helper most Swift test classes use — calls `CredentialStore.setPassword`
internally, so `-skip-testing:KopiaExtensionTests/CredentialStoreTests` does
not avoid the hang. Confirmed unrelated to any code change via `git stash`
reproducing the identical hang on a clean checkout.

## Task

Diagnosed via `sample <pid> 2 -file /tmp/out.txt` against the stuck `xctest`
process, twice, in two different runs, both bottoming out in the identical
stack: `CredentialStore.setPassword → Data.write(to:options:) →
createProtectedTemporaryFile → _NSOpenFileDescriptor_Protected →
open_dprotected_np`.

**Root cause confirmed (2026-08-04): not signed in at the console.**
`.completeFileProtection`'s data-protection keybag class is only available
once the machine's console session is actually logged in — a Terminal/SSH/CLI
session alone doesn't unlock it. Signing in at the console resolved it
immediately: the identical test command that had hung 12+ hours completed in
~18–21s on rerun, with zero code changes.

## Acceptance criteria

- Root cause identified and documented (done).
- Recovery procedure documented: kill the whole `xcodebuild`/`xctest`
  process tree (`pkill -9 -f "xcodebuild test"`, `pkill -9 -f "Agents/xctest"`)
  if it recurs before console sign-in is confirmed.

## Notes

**How to apply:** if `make test-swift`/`test-swift-app` (or any
`.completeFileProtection` write) hangs again, check whether the console is
signed in before assuming a code regression. This is also recorded as
project memory `project_credentialstore_test_hang` — resolved, not a code
bug, machine/environment-state dependent.
