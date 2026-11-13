---
id: 133
title: "003's DomainConfig saveAll guard logs a fault when the user unmounts the last domain"
status: done
priority: low
type: bug
created: 2026-11-07
updated: 2026-11-13
tags: [domainconfig, logging, app]
related: [003]
---

## What happened

2026-11-07 05:41:36, host: the user unmounted every domain and quit the
app before a deploy (their usual precaution). The app logged:

```
F KopiaBrowser [domainconfig] saveAll: clearing a non-empty domains key without intentionalClear:
```

with a stack trace. That guard (`DomainConfig.saveAll`,
`app/Shared/SharedConstants.swift:223`) exists to catch 003's unexplained
emptying of the domains key. Here the emptying was intended, so the fault
is a false alarm, and it made the next session suspect 003 had returned.

## Cause

Removing the last domain saves the now-empty list through
`DomainModel` (`DomainModel.swift:558/611/746` call
`DomainConfig.saveAll(self.domains)`), without `intentionalClear`. Only
`--reset-domains` (`KopiaBrowserApp.swift:55`) passes it.

## Fix

Pass `intentionalClear: true` from the user-initiated remove/unmount path
when it removes the last domain, so the guard keeps firing only for
clears nobody asked for. Check each of the three DomainModel call sites
for which ones are user actions.

## Acceptance

Unmount every domain in the app: no fault. A unit test that removing the
last domain doesn't log the fault and an unattended empty save still does.

## Update 2026-11-13: done

New `DomainConfig.saveAfterRemoving(_ removedIDs:, remaining:)`
(`SharedConstants.swift`): it passes `intentionalClear` only when every
stored domain is one being removed. `DomainModel.removeDomain`,
`removeDomains` and the `--remove-domain-id` hook use it. Removing the
last domain no longer logs the fault. A save from a stale list, one that
would drop domains nobody removed, still does. The append path is
unchanged. Three new tests in `SharedConstantsTests`, and the call-site
audit test now also matches `saveAfterRemoving(`.

Gate (§10) on fix-133 (7f66883d): make test; vm-build, deploy, health;
vm-test-swift: ext 217 tests and app 91, 0 failures; vm-e2e;
vm-package-roundtrip; vm-fixture; vm-ui-smoke. All pass. Not deployed to
the host; it ships with the next deploy.
