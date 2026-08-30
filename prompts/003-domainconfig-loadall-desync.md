---
id: 003
title: "DomainConfig.loadAll() desync, root cause unknown"
status: backlog
priority: medium
type: bug
created: 2026-07-31
updated: 2026-08-30
tags: [domainconfig, filesystem-persistence]
---

## Goal

Find and fix whatever clears the persisted `domains` key so
`DomainConfig.loadAll()` stops returning an empty list unexpectedly.

## Context

Found empty (`defaults read ... domains` → `[]`) even *before* the
2026-07-31 session's test runs touched anything — a separate, pre-existing
issue from [[002-test-suite-clobbered-shared-kopia-config]]. The real domain
kept working at the time only because `Extension.session()` caches its
`DomainSession` for the lifetime of a process (`Extension.swift`), so a
long-lived process never re-checks `DomainConfig.find(id:)`.

## Task

- Audit the three call sites of `DomainConfig.saveAll`
  (`DomainModel.swift`'s `addDomain`/`removeDomain`/`removeDomains`, and the
  `--reset-domains` scripting hook in `KopiaBrowserApp.swift`) — none were
  obviously exercised by the session that found this, so the mechanism is
  still genuinely unknown. Note while auditing: there's a **fourth**
  domain-removal path, `--remove-domain-id`, that calls
  `NSFileProviderManager.remove` directly and never touches
  `DomainConfig.saveAll` at all — found 2026-08-30, filed separately as
  [[070-remove-domain-id-leaves-stale-domainconfig]] since its symptom
  (stale entries left behind) is the opposite of this issue's (the whole
  key going empty), but it's the same file/call-site family this audit
  needs to cover.
- Check whether it shares a cause with
  [[002-test-suite-clobbered-shared-kopia-config]] the next time either
  comes up.
- Instrument `saveAll`/the `domains` `UserDefaults` key (or add a guard/log)
  so a future occurrence is caught with a stack trace instead of just
  discovered empty.

## Acceptance criteria

- Root cause identified, or a logging change lands that will catch the next
  occurrence with enough context to diagnose it.
- No regression to `DomainConfig.saveAll`'s three legitimate call sites.

## Notes

Unresolved as of 2026-08-12. No repro steps beyond "found empty, unclear
why" — treat any future sighting as a chance to gather the missing evidence
(what ran immediately before, unified log around the `saveAll`/plist-write
time).
