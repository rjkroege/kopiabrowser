---
id: 109
title: "actionaudit cannot audit a release build: no Go log, no repository config"
status: superseded
priority: medium
type: bug
created: 2026-10-15
updated: 2026-11-12
tags: [actionaudit, logging, keychain, verification, tooling]
---

## Goal

`actionaudit` (runbook §9, mandatory before trusting a write-path change)
should be runnable against a domain served by a release build, so a deployed
fix can be audited live.

## Context

Found while verifying prompts/074 live on 2026-10-15 (release build
`b0487e47`, domain `making`). `actionaudit` could not run, for two separate
reasons.

1. **No Go log in release builds.** `extension-stderr.log` holds only the
   `[kfp] go archive revision …` line per Provider start. This is by design,
   not a broken sink: `Extension.init` calls `KopiaFFI.setLogPath` (which
   writes the revision banner) and then, in a non-DEBUG build,
   `KopiaFFI.setLoggingEnabled(false)`, which re-points the Go standard logger
   at `io.Discard` (`app/KopiaExtension/Extension.swift`, "Logging is
   optional (design §9.1)"; `gokopiafp/ffi/ffi.go` `setLogPath`).
   `actionaudit` works only from that log (`[snapshot] modified going into
   upload`, `commit skip`, `stats snapshot`/`rebase`/`poll`), so against a
   release build it finds nothing and would report a meaningless clean
   result.
2. **No repository config file.** Since prompts/095 the repository connection
   lives only in the iCloud Keychain; the App Group `kopia/` directory holds
   only `cache/`. `actionaudit` requires `-config <path>` to open the
   repository (it has `-password`, but no way to get the connection itself).

Until both are fixed, the only way to check a deployed write-path change is by
hand: dump records from a copy of `store.bbolt` with `kvdump` and compare with
the mount and the snapshot.

## Proposed approach

- **Logging:** give release builds a way to turn Go logging on without a
  rebuild — e.g. a setting in the App Group defaults read at
  `Extension.init`, off by default — or always log the small set of lines
  `actionaudit` needs. Decide whether the stats events alone are cheap enough
  to keep on. Mind the existing log's size (1.5 GB as of 2026-10-15) — add
  rotation if logging is on in normal use.
- **Repository:** let `actionaudit` open the repository the way the extension
  does (prompts/096, open from memory with the Keychain-held connection),
  e.g. a `-keychain` mode shared with whatever CLI prompts/097 produces,
  instead of requiring a config file.

## Acceptance criteria

1. With logging switched on and no rebuild, a release-build Provider writes
   the `actionaudit` input lines to `extension-stderr.log`.
2. `actionaudit` runs against a Keychain-only repository with no config file.
3. Re-run the 074 live check (clone into `making`) and `actionaudit` reports
   a stable, understood set of findings.

## References

- prompts/074 — the live verification that hit this.
- prompts/095, prompts/096 — Keychain-only repository, open from memory.
- prompts/097 — CLI for what is mounted where.
- runbook.md §9 — actionaudit mandatory-use policy.
- `gokopiafp/cmd/actionaudit`.

## Update 2026-11-12

- Since 124 (`8970163e`) r/w sessions run in KopiaWriter, whose Go log is `writer-stderr.log` (`Shared.writerLogPath`) and is also silenced in release (`app/Writer/main.swift`, `setLoggingEnabled(false)`). Item 1 now covers both processes, and `actionaudit -log` must read the writer log for r/w domains.
- Item 2 unchanged: `actionaudit` still requires `-config` (`cmd/actionaudit/main.go`). Partial log-free alternatives exist for release builds: `fpstate` (145), `fpaudit` (151).
- Resolution (2026-11-12, user): superseded. The end-to-end VM tests (`make vm-e2e`, 141, in the §10 gate) cover the goal: write-path changes are checked against real snapshots on a Debug build before merge, so a Release-build audit is not needed. Log-free checks of a deployed build: `fpstate` (145), `fpaudit` (151).
