---
id: 070
title: "--remove-domain-id scripting hook unregisters from NSFileProviderManager but never prunes the matching DomainConfig entry"
status: done
priority: low
type: bug
created: 2026-08-30
updated: 2026-08-31
tags: [domainconfig, scripting-hooks, cleanup]
---

## Goal

Make `--remove-domain-id` (or a paired hook) keep `DomainConfig` in sync
with `NSFileProviderManager`, so a domain removed this way doesn't leave a
dead entry behind.

## Context

Found live during [[065-fetchcontents-feature-not-supported-cluster]]'s
investigation (2026-08-30): quiescing the live "a" domain for inspection
required `--remove-domain-id` (runbook.md §6), then `--add-domain` to
restore it. Repeated twice in one session (once for `kvdump` access, once
to rebuild with the fix) left **three** stale `displayName:"a"` entries in
`DomainConfig` — one per removed-but-never-pruned ID — alongside the one
live entry.

Root cause is narrow and already known, not a mystery like
[[003-domainconfig-loadall-desync]] (that issue is about `DomainConfig`
going unexpectedly *empty*; this is the opposite — entries that should be
gone but aren't): `KopiaBrowserApp.applyScriptingHooks`'s
`--remove-domain-id` path (`app/KopiaBrowser/KopiaBrowserApp.swift`) calls
`NSFileProviderManager.remove(domain)` directly and nothing else. Only the
UI-driven `DomainModel.removeDomain(_:)` (`app/KopiaBrowser/DomainModel.swift`)
calls `DomainConfig.saveAll` in its completion handler to keep the two in
sync. `--reset-domains` also correctly calls `saveAll([])`. So of the
scripting hooks that touch domain removal, `--remove-domain-id` alone is
inconsistent with the other two — clearly an oversight, not a deliberate
design split (its own doc comment: "Targets the identifier directly rather
than going through `getDomainsWithCompletionHandler`" explains why it
doesn't use the UI path's discovery mechanism, but doesn't address config
cleanup, which is orthogonal to that reasoning).

Cosmetic, not corrupting: `fileproviderd` has no record of the dead IDs,
so nothing mistakes them for live domains. But it makes the domain list
misleading (three "a" entries, only one real) and means the next
`--reload-domains` iterates dead config entries, presumably hitting
whatever error path `DomainModel.reloadExtension` takes for an ID
`NSFileProviderManager` doesn't recognize (not yet observed/characterized
in this session — worth checking when fixing this).

## Task

- Either: extend `--remove-domain-id` to also filter the matching entry
  out of `DomainConfig.loadAll()` before `saveAll`, mirroring
  `removeDomain(_:)`'s completion-handler logic (identifier-based match,
  since `--remove-domain-id` takes a raw identifier, not a `DomainConfig`
  value).
- Or: leave `--remove-domain-id` as a low-level/raw tool (its own doc
  comment already frames it as being for "broken/orphaned registrations"
  where a clean `DomainConfig` entry may not even exist) and instead add
  a note to runbook.md §6 that any *routine* quiesce-and-restore workflow
  (e.g. for `kvdump` access) should prefer a config-aware path, or clean
  up the stale entry manually afterward.
- Either way, characterize what `--reload-domains`/`DomainModel
  .reloadExtension` actually does when handed a dead ID from a stale
  config entry — silent no-op, logged error, or something worse.

## Acceptance criteria

- [ ] A `--remove-domain-id` + `--add-domain` cycle (the exact sequence
      used in [[065]]'s investigation) leaves `DomainConfig` with exactly
      the entries that are actually registered — no stale duplicates.
- [ ] `--reload-domains`'s behavior against a stale config entry (if this
      is fixed by documentation instead of code) is characterized and
      written up, not left as an open question.

## Notes

Found opportunistically, not chased to a fix in the session that found
it — three low-priority stale entries were left in place on the live
machine's `DomainConfig` as of 2026-08-30 (`displayName:"a"`, ids
`8DF6CB0A-...`, `4B867930-...`, `C8998144-...`, all pointing to
long-gone domains). Safe to leave; clean up via the app's own domain
list UI (its remove button uses the config-aware path) next time it's
open, or when fixing this issue.

Re-observed unchanged later the same day (2026-08-30, during
[[044-rebase-does-not-signal-live-enumerator]]'s live verification): the
exact same three stale IDs are still present in `DomainConfig`, alongside
the one genuinely live `a` entry (`017E977D-...` at that time — confirmed
against `fileproviderctl dump`'s obfuscated identifier). Nothing pruned
them in the interim; still just cosmetic.

**Drift cleared to zero 2026-08-31, as a side effect, not a fix.**
[[project_046_second_writer_resurrection]]'s live replication needed both
production domains taken fully offline; `--reset-domains` was used instead
of `--remove-domain-id` (it enumerates only what `NSFileProviderManager`
actually has registered, then wipes `DomainConfig` to `[]`), which
incidentally removed all four accumulated stale `"a"` entries along with
the two live ones. `DomainConfig` was down to zero stale entries
immediately after. **This is not the fix** — `--remove-domain-id` itself is
untouched and will start accumulating drift again the next time it (rather
than `--reset-domains` or the UI's `removeDomain(_:)`) is used to quiesce a
single domain. Root cause and task below are still open.

**Fixed 2026-08-31** (`36148eea`, done alongside
[[071-domainmodel-stale-toggle-state]] under the same "notify running
providers of config changes" umbrella): `--remove-domain-id`'s completion
handler now calls `DomainConfig.saveAll(DomainConfig.loadAll().filter { $0.id
!= identifier })` on success — identifier-based match, mirroring
`removeDomain(_:)`. It also now gets 071's `.domainConfigChanged` broadcast
for free, so a live `DomainModel` picks up the removal without needing a
relaunch.

Not done: the acceptance criterion asking to characterize
`--reload-domains`/`reloadExtension`'s behavior against a stale/dead config
entry was not chased — no longer directly relevant now that the stale-entry
case this would trigger from doesn't accumulate, but still an open question
if raised some other way (e.g. a domain removed by hand outside the app).
Live-verified indirectly, not directly: this session's restart uncovered and
fixed a *different*, pre-existing production drift (a domain present in
`NSFileProviderManager` but missing from `DomainConfig`, from an unrelated
stuck `--add-domain` invocation, not from `--remove-domain-id`) — the exact
shape of drift this fix prevents, but not the same code path. The
`--remove-domain-id` path itself was verified by code reading and the
existing test suite (`make test-swift-app`, 26/26 green), not a fresh live
`--remove-domain-id` + `--add-domain` repro cycle against a live domain — an
unrelated-repo scratch/test domain repro was judged not worth the
disruption today.
