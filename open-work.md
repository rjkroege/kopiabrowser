# Open work

Tracking doc for issues surfaced while implementing and verifying the
graceful extension restart path (2026-07-31). Read `design.md` first if
you're new to this project; the reading list below is scoped to just what
each issue below needs.

## Reading list

Read in this order before touching anything below:

1. **`design.md` §4, §5.1, §8** — domain/data model, the metadata store, and
   repository access/config/secrets. Establishes why there is deliberately
   **one** shared kopia config for every domain ("one repository at a
   time"), which is the root of issue 1.
2. **`runbook.md` §0** (build/enable, including the new restart procedure),
   **§1** (App Group container layout — `kopia/config`, `credentials/`,
   `domains/<id>/`), **§8** (pointing the tool at your own repository,
   including how to get a reconnection token via `kopia repository status
   -s -t`). §8 is exactly the recovery procedure used twice this session.
3. **`graceful-restart-path.md`** — the graceful restart mechanism itself
   (done and verified working), and in particular its **"Verification"**
   section, which is the incident writeup issue 1 below summarizes.
4. Project memory `kopia-backed-indexing-todo` (auto-memory, this project) —
   the fullest chronological history, including the original
   `enumerator(for:)`-storm incident that motivated the restart path in the
   first place, and the exact recovery commands used both times the shared
   config got clobbered.

## Remaining issues

### 1. RESOLVED — the test suite clobbered the shared production kopia config

`app/KopiaBrowserTests/DomainModelTests.swift`'s
`testConnectAgainstFixtureRepoSucceeds` calls `model.connect(...)` against
the P0 test repo. `DomainModel.connect` wrote directly to the **one**
shared `kopia/config` (+ credential) every domain in this project uses
(`runbook.md` §1). Running `make test-swift-app` (or `tools/e2e.sh`, which
calls it) on a machine with a real domain configured silently overwrote
that domain's connection info with the test fixture's — no data loss (the
repository itself was untouched, only the local "how to connect" pointer),
but the domain could no longer open a session until manually reconnected.
Reproduced twice, back to back, during the 2026-07-31 verification session;
recovered both times using the procedure in `runbook.md` §8.

**Fix (2026-07-31):** `Shared` (`app/Shared/SharedConstants.swift`) now
detects `XCTest` at runtime (`Shared.isRunningTests`, via
`NSClassFromString("XCTestCase")`, true whenever the app/extension code is
loaded into a test host, false in the shipped app) and transparently
redirects `kopiaConfigPath`, `logDir`, `stateDir(for:)`, and `defaults` to an
isolated scratch container (`<tmp>/kopiabrowser-test-container`) and a
dedicated `UserDefaults` suite instead of the real App Group container/suite.
No test file needed to opt in — every current and future test automatically
gets isolation. Verified: ran `make test-swift` (102 tests) and
`make test-swift-app` (21 tests, including
`testConnectAgainstFixtureRepoSucceeds`) back to back; the real
`~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/kopia/config`
mtime was unchanged before and after, and the app-target test log showed
`repo.connect` writing to
`.../Data/tmp/kopiabrowser-test-container/kopia/config` instead. Regression
guard added: `SharedConstantsTests.testKopiaConfigPathIsIsolatedFromTheRealAppGroupContainer`.
`make test-swift-app` and `tools/e2e.sh` are safe to run on this machine
again.

### 2. Unresolved — `DomainConfig.loadAll()` desync, root cause unknown

Found empty (`defaults read ... domains` → `[]`) even *before* this
session's test runs touched anything — a separate, pre-existing issue from
#1. The real domain was still working at the time only because
`Extension.session()` caches its `DomainSession` for the lifetime of a
process (`Extension.swift`), so a long-lived process never re-checks
`DomainConfig.find(id:)`. Whatever cleared the persisted `domains` key was
never identified. Worth checking whether it shares a cause with #1 the next
time either comes up — `DomainConfig.saveAll` is called from exactly three
places (`DomainModel.swift` `addDomain`/`removeDomain`/`removeDomains`, and
the `--reset-domains` scripting hook in `KopiaBrowserApp.swift`), and none
of them were obviously exercised by this session's test runs, so the
mechanism is still genuinely unknown.

### 3. New, not cleaned up — a stray `KopiaBrowser-Ghost` domain

A `KopiaBrowser-Ghost` entry exists in `~/Library/CloudStorage`, inaccessible
(`ls` fails with `fts_read: Operation not permitted`). Looks like fallout
from the "ghost domain" unit tests
(`testRefreshOnNeverRegisteredDomainEventuallySetsStatusMessage` and the
`reloadExtension` equivalent added this session) — both tests' safety
rationale (see the header comment in `DomainModelTests.swift`) assumes
calling `NSFileProviderManager` methods against a never-`.add()`-ed domain
ID is inert. Empirically it isn't: unified-log evidence showed real
`Extension.init()` calls with fresh PIDs firing for the ghost domain ID
during test runs, i.e. `fileproviderd` appears willing to speculatively spin
up a real (if permanently broken, since no `DomainConfig` backs it) domain
registration for an ID that merely looks like it belongs to this provider.
That safety assumption needs re-examining, and the stray `KopiaBrowser-Ghost`
registration should be removed (`NSFileProviderManager.remove`) — neither
done yet.

### 4. Still queued — kopia-repository-backed indexing

The original motivating idea, still pending: when a full reconciliation
*does* happen — not just from a bad restart (now avoided by the graceful
path), but plausibly also from the periodic external-change poll (design.md
Q4) or any other future stream-continuity break — it shouldn't have to
re-drive a live `enumerator(for:)` call through the kopia repo for every one
of 100k+ items. The observed cost (~11 hours over ~100k items,
106,252 → 66,818 settled entries) is now a concrete number to design
against rather than a hypothesis. Not started.
