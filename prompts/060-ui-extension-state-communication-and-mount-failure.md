---
id: 060
title: "Document UI<->extension state communication; root-cause why the freshly-added \"kopiaindexer\" domain never produced a working mount"
status: done
priority: high
type: bug
created: 2026-08-27
updated: 2026-08-31
tags: [fileproviderd, domain-model, reconciliation, picker, process-hygiene]
---

## Goal

1. Document, in one place, exactly how the app UI and the `Provider.appex`
   extension communicate domain state today — there is no doc that says
   this plainly, and it matters for reasoning about every "I toggled
   something in the picker and nothing happened" report.
2. Root-cause the concrete failure the user hit live on 2026-08-26/27:
   toggling the picker's r/o "Restore from…" switch for the
   `rjkroege@ween:/home/rjkroege/tools/kopiaindexer/bin/kopiaindexer` source
   registered a domain (`kopiaindexer @ Jul 19, 2023 at 10:06`,
   `D6F055FD-4830-4094-9A70-353F656ADE40`) that never became a working
   mount.
3. Separately: flag a process-identity confusion found while diagnosing (2),
   unrelated to the mount failure's actual root cause but a real live risk
   in its own right.

## Context

Read `prompts/design.md` §4 (domain/data model) and §8 (repository access,
config, secrets) first — this issue is about the mechanism those sections
already describe, made explicit and checked against live evidence. Also
`prompts/runbook.md` §0's "picking up a code change in the running
extension" section — directly relevant to finding 2 below.

This grew out of `prompts/054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree.md`'s
implementation session (2026-08-26): that work added `DomainModel.listSources()`
(new Go op `repo.sources`) so the picker discovers *every* source in the
repository, not just ones already turned into domains. That discovery is
what surfaced `kopiaindexer` as mountable in the first place — before 054,
a user could only add a domain by typing a source string by hand, and
nobody had typed that one.

## How the UI and extension communicate domain state today

There is **no IPC channel and no push notification** from the app process
to the extension process for domain state. The two sides communicate
entirely through two pieces of shared, on-disk state in the App Group
container, each read independently and on its own schedule:

1. **`DomainConfig` list, in `UserDefaults`** (`Shared.defaults`, suite
   `L3UL39T9CD.org.liqui.kopiabrowser`, key `"domains"` — see
   `app/Shared/SharedConstants.swift`). `DomainModel` (app process) is the
   only writer: `addDomain`/`removeDomain`/`addRestoreDomain` construct or
   remove a `DomainConfig` and call `DomainConfig.saveAll(self.domains)`.
   The extension process (`DomainSession.open`, `app/KopiaExtension/DomainSession.swift:67`)
   is a **reader only**, and reads **fresh from disk every time a session
   opens** — `DomainConfig.find(id:)` calls `loadAll()`, no caching. There
   is no mechanism for a *running* `Extension`/`DomainSession` instance to
   learn that its own config changed after it opened (readOnly flip,
   pinnedManifestID, displayName) — it would need to be re-opened.
   (Re-verified 2026-08-31: `app/KopiaExtension/DomainSession.swift:70`,
   line drifted by 3 from the original `:67` citation but same call.)
2. **The kopia config + cache + credentials, also in the App Group
   container** (`Shared.kopiaConfigPath`, `kopia/cache/`,
   `credentials/<account>` — runbook §1). Same pattern: the app writes
   (`repo.connect`/token or config import), the extension reads at
   `repo.open` time.

**What actually makes a newly-added domain start working, with no restart
needed:** `NSFileProviderManager.add(domain:)` (called from
`DomainModel.addDomain`) registers the domain with **fileproviderd**, a
separate system daemon — not with our extension process directly.
fileproviderd owns deciding when to instantiate an `Extension` for a given
domain: per Apple's `NSFileProviderReplicatedExtension` contract, one
`Provider.appex` process can and does host **multiple concurrent
`Extension` instances**, one per domain, created lazily
(`Extension.init(domain:)`) the first time fileproviderd needs one — e.g.
the first Finder enumeration. Adding a domain is therefore *not* expected
to require restarting the extension process, and — see Finding 1 below —
it did not fail to connect for that reason. **The "restart the extension"
mental model in this issue's title (from the reporting conversation) turned
out not to be the actual mechanism; correcting that belief in code/docs is
part of this issue's value even though it wasn't the mount failure's cause.**

## Live evidence, 2026-08-27 (both domains dumped via `fileproviderctl dump`,
`prompts/skills-reconciliation-monitoring.md`'s wrapped-timeout pattern)

### Finding 1: `kopiaindexer` domain — root cause found, not a communication gap

The new domain's dump (`D6F055FD-4830-4094-9A70-353F656ADE40`) shows an
**active, alive extension connection** attempting to fetch the domain root
and retrying under throttling — i.e. the extension *did* get instantiated
and *did* receive the request; this was never a "the extension never heard
about the new domain" problem:

```
i:.root fetch-children-metadata: 🛑 last:'...' next:'... (11min30s)' count:16
  error:'NSError: FP -1004 "op-failed: reading base directory:
  ReadDir on non-directory entry "kopiaindexer" (type "f")" '
  domain:serverUnreachable
```

Root cause, confirmed against the Go source: the picked source,
`rjkroege@ween:/home/rjkroege/tools/kopiaindexer/bin/kopiaindexer`, is a
kopia snapshot of a **single file** (kopia supports this — snapshotting an
individual path, not just a directory), so its manifest root DirEntry has
`type: "f"`. `gokopiafp.readDirWith` (`gokopiafp/kopiafp.go:226-234`)
unconditionally rejects a non-directory root:
```go
if de.Type != snapshot.EntryTypeDirectory {
    return nil, errors.Errorf("ReadDir on non-directory entry %q (type %q)", de.Name, de.Type)
}
```
`opDirEnumerate` (`gokopiafp/session/ops.go`) calls this for the domain
root on every enumeration attempt, so the domain can never enumerate its
root and fileproviderd throttles-and-retries forever — count was already
16 retries, `next` climbing, classic permanent-backoff shape (see
`prompts/054`'s own prior "Known permanent floor" pattern for `.snapshots`,
same mechanism, different cause).

This is **not new breakage from 054's session-side changes** (the pinned
manifest hydrated correctly — `baseManifest` in the dump matches
`pinnedManifestID`; the failure is in ordinary root enumeration, which a
non-pinned domain pointed at a file-only source would hit identically).
It's a **pre-existing architectural gap made reachable for the first time**
by 054's `repo.sources` discovery: before that, nobody could add a domain
for a source without first knowing to type its exact source string by hand,
so a file-rooted source was never actually tried.

**Open product question, not resolved by this issue:** should
`DomainModel.listSources()`/the picker filter out sources whose latest (or
in-range) snapshot root isn't a directory, since KopiaBrowser's domain
model assumes a directory root throughout (design.md §4)? Or should
`opDirEnumerate`/`repo.open` special-case a file root into some minimal
one-item pseudo-directory so it's still browsable? Either is a real design
decision, not a one-line fix — scope it as its own follow-up once decided.

### Finding 2 (separate, process-hygiene): the live `Archive` domain is currently served by an orphaned test-build `Provider.appex`, not the intended dev build

While diagnosing Finding 1, `Archive`'s dump (`7D1896F0-503C-4C5C-B731-4005D4780EC6`)
showed:
```
alive (76843) via ExtensionKit for:
    enumerator of s:org.liqui.kopiabrowser.provider/.../root, ... pid=1408 name=Finder
```
`ps -p 76843` resolves to:
```
/Users/rjkroege/Library/Developer/Xcode/DerivedData/KopiaBrowser-dltgbnsctorgjuhkxtwfhceiulro/
  Build/Products/Debug/KopiaBrowser.app/Contents/PlugIns/Provider.appex/Contents/MacOS/Provider
```
— **not** `app/build/Debug/Provider.appex`, the path every `make app`/`make
release`/runbook workflow assumes is "the" running extension. Timeline:
this PID started at 18:32:48, seven seconds before the intended
`app/build/Debug/KopiaBrowser.app` process (`open` at 18:32:55) even
launched, immediately after a `make test-swift-app` run (xcodebuild test,
`KopiaBrowserTests` scheme) had briefly launched a DerivedData-built
`KopiaBrowser.app` as its `TEST_HOST` a few minutes earlier. Debug and
DerivedData-test builds share identical bundle IDs
(`org.liqui.kopiabrowser[.provider]`, runbook §0's "Graceful switch from
Debug to Release" note documents the same sharing between Debug/Release) —
plausibly ExtensionKit resolved "the" extension for that bundle ID to
whichever host app most recently registered with LaunchServices, which was
the test run, not the subsequent `open`.

Consequence: `Archive`, a live, real, user-data domain, has been running
whatever code was in that DerivedData build for the ~11 hours since,
independent of any subsequent `make app` rebuild — exactly the
"reload-what-you-think-you-reloaded" problem `prompts/025-graceful-restart-path.md`
exists to solve, but from a different angle (build confusion, not a raw
kill). Also observed on `Archive`: 51,800 reconciliation entries, all
`⧗throttling` on `symlink`/`materializingParent` pairs, `stream reset: no`,
1 `itemNotFound`. Per the storm-vs-benign checklist in
`prompts/skills-reconciliation-monitoring.md`, `stream reset: no` and a flat
`itemNotFound` count argue against an active storm, but 51,800 is a large
number worth a longer watch (this issue's Task includes starting one) —
plausibly git-annex symlink churn on a real archive source, not yet
confirmed.

**Do not `kill -9` PID 76843 to "fix" this** — per runbook §0, an
unannounced extension death schedules a full reconciliation
(~11h observed once on a ~100k-item domain). If this needs correcting,
prefer quitting the *app* process gracefully first and using "Reload
Extension" from a definitively-intended build, or ask before doing anything
that touches the live domain.

## Task

- [ ] Decide and implement the product answer to Finding 1's open question
      (filter file-rooted sources out of discovery, or make them browsable
      some other way) — not attempted in this issue, which is diagnosis +
      tracking only. **Decided and deferred 2026-08-27→filed as
      `prompts/061-single-file-source-put-back-workaround.md`** (distinct
      picker icon + direct "Put Back" to a chosen destination); 061 is its
      own tracked issue, still `status: backlog` as of 2026-08-31 —
      implementation is out of scope for this issue.
- [x] Write a short section into `runbook.md` (or expand §0) warning that
      running any `xcodebuild test` scheme with a `TEST_HOST` (i.e.
      `test-swift-app`) while a real domain is live risks exactly Finding
      2's process-identity confusion, and how to check for it
      (`fileproviderctl dump <domain>`, look at the `alive (<pid>) via
      ExtensionKit` line's PID, `ps -p` it, confirm the path is
      `app/build/Debug` or `.../Release`, not `DerivedData`).
      Done via `prompts/062`'s 2026-08-27 session — see `runbook.md`
      lines 78-101 ("Gotcha: reload can silently keep serving a stale
      build...").
- [x] Once confirmed safe (user's call, live domain), correct Finding 2 via
      the graceful path (quit app, relaunch intended build, Reload
      Extension) and re-verify via `fileproviderctl dump` that the `alive`
      PID's path is the intended one. Self-resolved by ordinary
      subsequent rebuild/reload cycles (047's 2026-08-30 deploy, 065's
      2026-08-30 fix deploy) rather than a dedicated corrective step under
      this issue — re-verified live 2026-08-31, see Resolution below.
- [x] Long-run watch on `Archive`'s 51,800-entry reconciliation state —
      superseded: that reading was from the stray DerivedData binary
      (Finding 2). The domain (renamed "a" since) has been through
      multiple full rebuild/redeploy/offline-backup cycles since
      (047 on 2026-08-30, a full offline/backup cycle on 2026-08-31 for
      046's live two-writer replication test) and reads a flat, healthy
      15-entry reconciliation on the intended binary as of 2026-08-31 (see
      Resolution) — no multi-hour watch re-run under this issue; the
      "clean baseline read on the intended build" this task wanted is now
      in hand.

## Acceptance criteria

- [x] This file's "How the UI and extension communicate domain state today"
      section is accurate against current code (re-verify file:line
      citations before relying on them elsewhere — written same-day).
      Re-verified 2026-08-31: one citation had drifted
      (`DomainSession.swift:67`→`:70`, corrected above), the
      `gokopiafp/kopiafp.go:226-234` citation still exact. The Notes
      section's picker-drift claim needed a correction, added above,
      pointing at `prompts/071`.
- [x] The file-rooted-source product decision (Finding 1) is made and
      either implemented or explicitly deferred with a reason, not left
      silently broken the way it is today (a permanent throttle-retry loop
      with no user-visible explanation). Deferred to `prompts/061`, which
      exists and is tracked (still unimplemented).
- [x] `fileproviderctl dump` on `Archive` shows the `alive (<pid>)` line's
      PID resolving to `app/build/Debug/Provider.appex` or
      `app/build/Release/Provider.appex`, not a `DerivedData` path.
      Confirmed 2026-08-31, see Resolution.

## Resolution (2026-08-31)

Closed out the three remaining Task items via live re-verification, no code
change needed for Findings 2/docs; Finding 1's fix is intentionally
deferred to `prompts/061`.

- **Communication doc (acceptance criterion 1)**: re-checked every
  file:line citation against current code. Only
  `app/KopiaExtension/DomainSession.swift`'s `open` had drifted (line 67 →
  70, ordinary code churn, same call). `gokopiafp/kopiafp.go:226-234`
  still matches exactly — `readDirWith`'s non-directory-root rejection is
  unchanged, so Finding 1's root cause is still live in the code (expected;
  061 hasn't landed yet). Found and fixed one stale general claim in Notes
  (picker toggle drift — see correction above, `prompts/071`).
- **Finding 2 (process identity)**: current live domains, checked via
  `ps aux` and `fileproviderctl dump <uuid>` (wrapped-timeout pattern,
  `skills-reconciliation-monitoring.md`):
  - `"a"` (renamed from `Archive`, UUID `C700CB8C-8DF4-4D46-91CE-A8217A4C8445`):
    alive PID 69024 → `/Users/rjkroege/tools/kopiabrowser/app/build/Debug/
    KopiaBrowser.app/Contents/PlugIns/Provider.appex/Contents/MacOS/Provider`.
    `stream reset: no`, reconciliation flat at 15 entries.
  - `"Pictures"` (UUID `4B496FEF-E4A3-46C4-A718-EAAF80828F55`): alive PID
    74938 → same `app/build/Debug/Provider.appex` path. `stream reset: no`,
    reconciliation flat at 8 entries.
  Both resolve to the intended `app/build/Debug` binary, neither to
  DerivedData. The 2026-08-27 stray-binary state no longer exists — it was
  superseded by ordinary rebuild/reload activity across 047 and 065's
  sessions (2026-08-30), not a dedicated fix under this issue.
- **Finding 1 (file-rooted source)**: decision (distinct picker treatment +
  direct put-back, not a discovery filter or a pseudo-directory hack) was
  already made 2026-08-27 and filed as `prompts/061`. Implementation stays
  out of scope here; 061 remains backlog.

Remaining open work from this issue lives entirely in `prompts/061`
(Finding 1's fix). This file is closed.

## Notes

- The picker's own display-state correctness (whether it shows "mounted"
  accurately) was also asked about alongside this — checked and it's
  right: `readWriteBinding`/`readOnlyBinding` in
  `app/KopiaBrowser/SnapshotPickerView.swift` derive toggle state live from
  `model.domains` (itself `DomainConfig.loadAll()`, re-published on every
  add/remove), not from any separate cached flag, so the picker's toggle
  positions cannot drift from what's actually registered in the app's own
  `UserDefaults` — confirmed by cross-checking against the raw
  `Domains.plist`/`UserDefaults` dump during this investigation, both
  domains' toggle-relevant fields matched. The gap this issue is about is
  entirely on the *extension* side (Finding 1) and the *which-binary-runs*
  side (Finding 2), not the picker's own state rendering.
  **Correction (2026-08-31):** the "cannot drift" claim above was only
  true for the single-`DomainModel`-instance case checked at the time.
  `prompts/071-domainmodel-stale-toggle-state.md` (filed 2026-08-31) found
  a real drift path: `DomainModel.domains` is read once at
  `@Published var domains: [DomainConfig] = DomainConfig.loadAll()`
  construction and never re-synced, so a second writer (a CLI scripting
  hook's own throwaway `DomainModel()`, or in principle a second window)
  can change persisted `DomainConfig` state that an already-open window's
  toggle keeps rendering stale until relaunch — and flipping the stale
  toggle back "on" creates a duplicate domain. Not a contradiction of the
  single-instance check above, but the general claim needed this caveat.
- Related but distinct from `prompts/046`/`047` (delete-resurrection races)
  and `prompts/053` (EISDIR retry storm) — same *family* of symptom
  (permanent throttled retry loop from a classification the Go/Swift error
  mapping doesn't have a specific code for) but a different underlying
  cause each time. If a fix for Finding 1 lands, consider whether
  `ReadDir on non-directory entry` deserves its own error code the same way
  `store.ErrParentNotFound`/`store.ErrHasChildren` got theirs
  (runbook §2's "second cause found live" / "third cause found live"
  entries), rather than falling into the generic `op-failed` →
  `.serverUnreachable` default that both those incidents showed drives
  fileproviderd's own storm behavior.
