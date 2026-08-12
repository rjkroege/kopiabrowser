# Graceful extension restart path

**Status (2026-07-31): implemented and verified working.** Written after a
restart-induced full reconciliation cost roughly 11 hours of wall clock to
settle (106,252 → 66,818 tracked items, `fileproviderctl dump`), during
which the mount appeared disconnected. Root-cause and incident details:
queued project memory `kopia-backed-indexing-todo` (this is item 1 of the
two things queued there).

## Observation

The dev loop for picking up a code change in `Extension.swift` /
`KopiaExtension.framework` has been: rebuild (`make test-swift` or
`make app`), then `kill <pid>` the running `Provider.appex` process directly
and let `fileproviderd` relaunch it lazily on next access.

Killing the process this way gives `fileproviderd` no advance notice that
the extension is going away on purpose. Its recovery path is to schedule a
`stream reset` (`fileproviderctl dump`: `+ stream reset: yes`, a
`com.apple.fileproviderd.stream-reset` scheduler entry), which forces a full
reconciliation of the entire domain — every item gets a real
`enumerator(for:)` round trip through the extension into the kopia repo,
observed as `+ reconciliation (106276 entries)` grinding for ~11 hours
before settling. The extension is `alive` throughout and Finder holds live
enumerators against it — it isn't actually down, it's buried under a
self-inflicted backlog.

**The API this is missing:** `NSFileProviderManager` (confirmed against the
actual SDK on this machine —
`.../MacOSX26.5.sdk/System/Library/Frameworks/FileProvider.framework/Versions/A/Headers/NSFileProviderManager.h:535-549`):

```objc
typedef NS_OPTIONS(NSUInteger, NSFileProviderManagerDisconnectionOptions) {
    /*
     A temporary disconnection would be used during e.g. an update; a non-temporary
     disconnection would be used in preparation of a log-out.
     */
    NSFileProviderManagerDisconnectionOptionsTemporary = 1 << 0,
};

- (void)disconnectWithReason:(NSString *)localizedReason
                     options:(NSFileProviderManagerDisconnectionOptions)options
           completionHandler:(void(^)(NSError * _Nullable error))completionHandler
    NS_SWIFT_NAME(disconnect(reason:options:completionHandler:));

- (void)reconnectWithCompletionHandler:(void(^)(NSError * _Nullable error))completionHandler;
```

The doc comment names our exact scenario ("during e.g. an update"). Paired
with `NSFileProviderDomain.isDisconnected`
(`NSFileProviderDomain.h:181`, readonly `BOOL`), this is the sanctioned way
to tell `fileproviderd` "this extension is going away on purpose, don't
treat it as a failure" — which should avoid the stream-reset fallback
entirely, rather than requiring the extension to survive one gracefully.

**What fruitbasket-example does with it:** not our workflow. It wires
`disconnect`/`reconnect` to a manual "Disconnect"/"Reconnect" menu item per
domain (`FruitBasket/AppDelegate.swift:332-354`, `toggleDomainConnection`),
purely as a general domain-state toggle for UI/testing purposes (e.g.
simulating sign-out) — reason string is literally `"Disconnected in UI"`.
There's no dev-restart tooling, script, or workflow built around it there;
we'd be the first to use it for this purpose.

Our own extension's teardown path is already built for this: `invalidate()`
(`Extension.swift`) cancels the poll timer and calls `session.close()`,
which flushes any pending debounced snapshot within `snapshotCloseGrace`
(design.md §7, "Bounded teardown"). A `.temporary` disconnect should drive
exactly this path. The missing piece is entirely on the app side: nothing
today calls `disconnect`/`reconnect`, and there's no scripted restart
workflow.

## Proposal

1. **`DomainModel.reloadExtension(_ config: DomainConfig)`**
   (`app/KopiaBrowser/DomainModel.swift`), same shape as the existing
   `refresh(_:)`/`addDomain`/`removeDomain` (construct the
   `NSFileProviderDomain` from `config.id`, get `NSFileProviderManager(for:)`,
   drive an async completion-handler API, update `statusMessage`):
   - `disconnect(reason: "dev reload", options: .temporary)`.
   - Poll briefly for the `Provider` process to actually exit (confirms the
     old binary's process is gone before we call it done — see open
     questions below).
   - `reconnect()`.
   - Iterate all `DomainConfig.loadAll()` (one `Provider.appex` process
     serves every domain, so a rebuild invalidates all of them at once —
     restart them together, same as `--poll-now`'s "every domain" scope).

2. **Wire it to a UI action**, not only a scripting hook. `KopiaBrowserApp`
   already runs as a single long-lived process across a dev session (it was
   observed running continuously since before this incident) — a
   `--reload-domains` scripting hook fired via `open ... --args` only takes
   effect through `applyScriptingHooks` in `init()`, which runs once per
   *process launch*. If the app is already running, `open` may just
   reactivate the existing instance without a fresh `init()`, silently
   no-opping the hook. A button (next to the existing Refresh / Snapshot Now
   actions) guarantees it runs in the actual live process regardless of
   that ambiguity.

3. **Also add the scripting hook** (`--reload-domains` in
   `KopiaBrowserApp.applyScriptingHooks`, `KopiaBrowserApp.swift`) for
   `tools/e2e.sh`-style automation, following the existing `--reset-domains`
   / `--poll-now` pattern — useful when the app isn't already running (e.g.
   CI, a fresh dev machine), with the same caveat as (2) documented inline.

4. **Document the new workflow in `runbook.md` §0** (build/enable section):
   replace the implicit "`kill` the pid and wait" habit with "rebuild, then
   click Reload (or `--reload-domains`)" as the supported restart path.
   Required by this project's own convention (design.md §11 preamble: any
   change touching a workflow/tool updates `runbook.md` in the same change).

## Verification (2026-07-31)

All three open questions above were resolved by testing directly against the
live production domain (`E4DA4112-...`, the same one from the original
incident), rebuilding `Provider.appex`/`KopiaExtension.framework` with a
temporary marker log line to prove code-freshness unambiguously:

- **`disconnect(.temporary)` does suppress the stream-reset fallback.**
  `+ reconciliation` stayed flat at 66,818 — the settled steady-state count,
  not a jump back toward 106k+ — and `+ stream reset:`'s scheduler entry
  kept the exact same timestamp as the original incident (no fresh one
  scheduled). Confirmed.
- **The `Provider` process does exit**, cleanly, ~6-8s after the new one
  takes over. Observed one brief overlap (old + new PID both alive
  momentarily) then the old PID disappeared on its own — no lingering
  duplicate, no explicit kill/grace-period logic needed.
- **Ordering**: rebuild-then-disconnect works fine as tested; no evidence
  the other ordering is needed.
- **End-to-end**: confirmed actual content reification through the
  restarted extension (`fetchPartialContents done ... bytes=4017`,
  real Storj-backed read), not just that a session opens.

**One real bug found in the process, unrelated to this mechanism**: verifying
this required bypassing `DomainConfig.loadAll()`, which turned out to be
empty even though the domain was live and working — an app/`fileproviderd`
bookkeeping desync of unknown origin (not caused by this work, and its exact
trigger wasn't pinned down). Separately, and **caused by this verification
session**: `app/KopiaBrowserTests/DomainModelTests.swift`'s
`testConnectAgainstFixtureRepoSucceeds` calls `model.connect(...)` against
the P0 test repo, which overwrites the **one shared** kopia config this
project deliberately uses for all domains (`runbook.md` §1's "one repository
at a time"). Running `make test-swift-app` on a machine with a real domain
configured silently destroys that domain's connection info (config +
credential) — confirmed twice, reproducibly, during this verification. No
data loss (the config just points at where the repo *lives*; the repository
itself is untouched), but the domain stops being able to open a session
until manually reconnected. **This needs a real fix** — the test should not
be able to clobber a real, shared, persistent config — before `make
test-swift-app` / `tools/e2e.sh` is safe to run again on a machine with a
real domain. Tracked as a new item in the `kopia-backed-indexing-todo`
project memory.

## Acceptance

- ✅ `disconnect`/`reconnect` round-trips a code change into the running
  extension without `fileproviderctl dump` showing a scheduled `stream
  reset` or a `+ reconciliation` pass larger than the ordinary working-set
  delta. Verified against the live domain, 2026-07-31.
- ✅ `runbook.md` §0 reflects the new restart procedure; the old
  `kill <pid>` habit is explicitly called out as the thing *not* to do
  during normal iteration.
- ⬜ Test-suite isolation for the shared kopia config (see above) — not yet
  fixed.
