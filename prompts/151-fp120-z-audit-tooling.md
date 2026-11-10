---
id: 151
title: "120 sub-prompt Z tooling: fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only"
status: in-progress
priority: high
type: feature
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, audit, fpaudit, fpstate, vm, 120]
---

## Goal

Fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompt Z,
  invariant I9, and its restart notes (fpdb/fpstate already exist).
- [[145-fpstate-reconciliation-backlog-tool]] (`gokopiafp/fpdb`,
  `cmd/fpstate`, `consistency.go`), [[122-kvdump-against-live-store-empirical-check]]
  (`cp -c` clone, `Options.Timeout`).
- prompts/113, 116, 117 (live checklists are the model).
- `design.md` §5 Q5 "Limits"; `runbook.md` §0, §2 ("System FileProvider
  machinery", "Hard links"), §3 (KopiaTest), §4, §9, §10;
  `tools/vm/README.md`; the `kopiabrowser-deployment` skill.
- Code: `gokopiafp/cmd/fpstate`, `gokopiafp/fpdb`, `gokopiafp/fswalk`,
  `cmd/linkaudit`, `app/Provider/Info.plist` (actions), `Extension.swift`
  `performAction`.

## Task

1. `tools/fp120-scenario.sh`: Z step 1. The mount root is a parameter;
   default to a guest KopiaTest mount. Never default to debugexercise.
2. The expected-state table, written into this issue before any run.
3. The "Audit Subtree" action plus a read-only `debug.subtree` FFI op,
   writing `$CONTAINER/logs/audit-<ts>.json` with `makeItem` output and the
   materialized/pending enumerators (Z steps 2, 3a).
4. `gokopiafp/cmd/fpaudit`: built on `fpdb` and fpstate's `consistency.go`
   (no parallel joiner), adding the expected-state and `kopia ls` legs (Z
   step 5).
5. **Dry run on a guest KopiaTest domain only**, under the VM token. Record
   the fpaudit output and explain or list every MISMATCH.
6. **Stop.** The host debugexercise run needs a separate go-ahead from the
   user. Never `--add-test-domain` on the host.

## Acceptance criteria

- The scenario script, expected table, action/op and fpaudit, with Go unit
  tests for fpaudit's joins.
- One guest KopiaTest dry run recorded; MISMATCHes listed.
- `runbook.md` documents Audit Subtree and fpaudit; `design.md` Q5 updated
  if limits change.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### Findings

_(confirmed: test + commit; refuted: evidence; decision: proposal awaiting the user)_

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_
