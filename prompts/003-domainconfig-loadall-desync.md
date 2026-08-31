---
id: 003
title: "DomainConfig.loadAll() desync, root cause unknown"
status: done
priority: medium
type: bug
created: 2026-07-31
updated: 2026-08-31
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

**Closed 2026-08-31** via the acceptance criteria's OR clause — instrumentation
landed, not a root-cause finding. Root cause of the original 2026-07-31 empty
finding is still genuinely unknown; nothing here explains that specific past
occurrence.

- `DomainConfig.saveAll` (`app/Shared/SharedConstants.swift`) gained an
  `intentionalClear: Bool = false` parameter. Any call that clears a
  previously non-empty `domains` key without it set now logs at `.fault`
  with a full `Thread.callStackSymbols` trace via a dedicated `Logger`
  (subsystem `org.liqui.kopiabrowser`, category `domainconfig`), plus fires a
  new `DomainConfig.onUnexpectedClear` closure (nil in production) so tests
  can observe the same event synchronously without `OSLogStore`. The next
  occurrence — whatever its actual mechanism — will leave a stack trace
  identifying which call site did it, rather than being silently discovered
  empty.
- The only call site that legitimately wipes everything —
  `KopiaBrowserApp.swift`'s `--reset-domains` scripting hook — now passes
  `intentionalClear: true` and is exempted from the log/hook. Every other
  call site (`DomainModel.addDomain`/`removeDomain`/`removeDomains`,
  `--remove-domain-id`) is left unmarked on purpose: a legitimate
  last-domain removal through those paths *will* still log, but the stack
  trace itself (naming `DomainModel.removeDomain`, say) is what lets a
  future reader tell "expected" from "mystery" — the point was evidence, not
  a perfect true/false classification.
- The call-site audit the original task asked for is now a standing
  regression test (`testEveryDomainConfigSaveAllCallSiteInProductionCodeIsAccountedFor`,
  `app/KopiaExtensionTests/SharedConstantsTests.swift`) instead of a one-time
  read: it scans `app/` for every `DomainConfig.saveAll(` call site outside
  `*Tests/` directories and fails if one appears outside the known
  allowlist (`DomainModel.swift`, `KopiaBrowserApp.swift`) — this is exactly
  how [[070-remove-domain-id-leaves-stale-domainconfig]] found the fourth,
  previously-unaudited path; a fifth won't go unnoticed the same way again.
- Two more tests (`testSaveAllLogsUnexpectedClearWhenNonEmptyStoreGoesEmptyWithoutIntentionalClear`,
  `testSaveAllIntentionalClearSuppressesTheUnexpectedClearHook`, same file)
  verify the guard actually fires/suppresses correctly.
- All three new tests pass; full suites green (`make test-swift` 110/110,
  `make test-swift-app` 26/26) — no regression to the three legitimate call
  sites, satisfying the second acceptance criterion.
- Still open, informally: whether this shares a cause with
  [[002-test-suite-clobbered-shared-kopia-config]]. No new evidence either
  way; re-open or file fresh if a future occurrence's stack trace suggests a
  link.
