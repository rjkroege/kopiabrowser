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

### 3. RESOLVED — a stray `KopiaBrowser-Ghost` domain

A `KopiaBrowser-Ghost` entry existed in `~/Library/CloudStorage`,
inaccessible (`ls` failed with `fts_read: Operation not permitted`). Fallout
from the "ghost domain" unit tests
(`testRefreshOnNeverRegisteredDomainEventuallySetsStatusMessage` and the
`reloadExtension` equivalent added the same session) — both tests' original
safety rationale (see the header comment in `DomainModelTests.swift`) assumed
calling `NSFileProviderManager` methods against a never-`.add()`-ed domain ID
is inert. Empirically it isn't: unified-log evidence showed real
`Extension.init()` calls with fresh PIDs firing for the ghost domain ID
during test runs, i.e. `fileproviderd` speculatively spun up a real (if
permanently broken, since no `DomainConfig` backs it) domain registration for
an ID that merely looked like it belonged to this provider.

**Root cause confirmed (2026-07-31):** `fileproviderctl dump` showed the
domain persisted at the system level (`org.liqui.kopiabrowser.provider`
section, identifier `swifttest-reload-B4ED2064-13EA-4BC0-89BB-A5EFD5A03778`,
displayName `Ghost`, `Creation reason: domainCreation`, permanently erroring
`FP -1000 "You need to authenticate before accessing this item."`), created
by `testReloadExtensionOnNeverRegisteredDomainEventuallySetsStatusMessage`'s
call to `manager.disconnect(reason:options:)`/`.reconnect()` — a heavier
`NSFileProviderManager` call than plain `.signalEnumerator` (used by the
`refresh` test, which did not leave a persistent registration behind).

**Fix:**
- `DomainModelTests.swift`'s two ghost tests now use a unique `displayName`
  per run (not the literal `"Ghost"`) and clean up in a `defer` via
  `NSFileProviderManager.remove` — verified over two full `make
  test-swift-app` runs with the fix in place: no new stray
  `~/Library/CloudStorage` entry either time.
- Removed the existing stray registration via a new scripting hook,
  `--remove-domain-id <identifier>` (`KopiaBrowserApp.swift`), which
  constructs the domain client-side and calls `NSFileProviderManager.remove`
  directly by identifier — necessary because `getDomainsWithCompletionHandler`
  did not list this domain (it was never added through the normal path), so
  the blanket `--reset-domains` hook's list-then-remove approach couldn't
  reach it either. Verified: `~/Library/CloudStorage/KopiaBrowser-Ghost` is
  gone and `fileproviderctl dump` no longer lists the domain, while
  `KopiaBrowser-verify` (the real domain) was untouched throughout.
- `runbook.md` §6 documented the removal via `fileproviderctl domain remove
  <domain-id>` — that subcommand does not exist on this machine's macOS 26
  (`fileproviderctl help` lists no `domain` subcommand), which is plausibly
  *why* this stray registration was never cleaned up in the first place.
  §6 now points at `--remove-domain-id` instead, with a note on finding the
  real (unobfuscated) identifier via `log show` when `fileproviderctl dump`
  only gives an obfuscated one.

### 4. IMPLEMENTED (2026-08-06) — kopia-repository-backed indexing; live storm verification still pending

The original motivating idea: when a full reconciliation *does* happen —
not just from a bad restart (now avoided by the graceful path), but
plausibly also from the periodic external-change poll (design.md Q4) or any
other future stream-continuity break — it shouldn't have to re-drive a live
`enumerator(for:)` call through the kopia repo for every one of 100k+ items.
The observed cost (~11 hours over ~100k items, 106,252 → 66,818 settled
entries) is now a concrete number to design against rather than a
hypothesis.

**Second incident, second data point (2026-08-05).** Another ungraceful
Provider kill (cause still unidentified) triggered another full
reconciliation on `KopiaBrowser-verify` — this time **1,790,468+ entries**
(grew to 1,797,510 mid-storm, non-monotonic, unlike the first incident),
running **16+ hours** without settling before being resolved by removing
and re-adding the domain (no unsnapshotted edits lost — confirmed via the
delta directory being empty and unchanged since before the incident
started). Full incident writeup, timeline, and open questions (including
why the original kill happened — still unresolved): `fileproviderd-runs-forever.md`
(repo root). Two new concrete facts for whoever builds this:

- **Confirmed mechanism, not just theory:** `fileproviderctl dump`'s queue
  entries show `⧗throttling` markers — `fileproviderd` deliberately paces
  its own request rate to the extension. Measured rate during a later
  domain re-add's initial burst: **~7 items/sec** (458 items in 65s). This
  is the same external-gate shape already found and fixed for content reads
  in `fetchPartialContents.md` — the constraint is round-trip *count*, not
  our per-call latency, which is exactly what a local index would fix
  (fewer round trips, not faster ones).
- **Cost projection at that rate:** a repeat of this incident's scale
  (~1.79M entries) would take **~71 hours (~3 days)** if it doesn't speed up
  once past the cold-start burst — worse than the original ~11-hour/106K-entry
  incident, consistent with the ~17x larger entry count. This is the second
  incident now; this item should probably move up in priority.
- Diagnostic tooling note: `fileproviderctl dump org.liqui.kopiabrowser.provider`
  (scoped to just our provider) is dramatically cheaper than a bare `dump`
  (0.14s / 185KB vs 3+ min / ~1.2GB) when the domain's tracked state is
  small — use the scoped form first, only fall back to the full dump if you
  need cross-provider context.

**Fix (2026-08-06):** `opDirEnumerate` (`gokopiafp/session/ops.go`) no
longer redrives a live kopia `ReadDir` for a directory it has already fully
listed. Reusing the same content-addressing guarantee `Rebase` already
depends on ("unchanged ObjectID prunes the subtree"), a new
`store.Record.EnumeratedObjectID` field records the Base ObjectID a
directory's children were last fully registered at; a later `dir.enumerate`
whose Base ObjectID still matches skips the repo round trip entirely and
serves straight from the store. `Rebase` marks directories it just
reconciled the same way, so a storm landing right after a poll-triggered
rebase doesn't re-pay for content the rebase already walked. New
`stats.OpEvent` (`item.get` vs `dir.enumerate` call volume, and
`dir.enumerate`'s cache-vs-repo split) plus a `tools/statsview.sh opcalls`
query make the effect observable in the stats log instead of assumed. Full
design, implementation steps, and file list: `kopia-repo-backed-index.md`
(repo root). `go test ./...` green, including a 2000-directory replay scale
test that asserts a full second walk of an unchanged tree costs zero
additional repo round trips.

**Live-verified safe, but not yet live-verified against a real storm.**
Rebuilt and gracefully reloaded the running extension against the live
`KopiaBrowser-verify` domain twice (once via `fileproviderd`'s own
initiative — see the bonus finding below — once via our own
`disconnect`/`reconnect`); neither triggered a stream reset or a
reconciliation jump (1067 → 1352 entries over ~3.5 hours, ordinary growth,
not a storm). Confirmed the new code is genuinely running and its stats
logging works end-to-end against the live extension. But **no storm
occurred during that window**, so the fix's actual storm-mitigation benefit
remains confirmed in unit/scale tests only, not live — next time a real
reconciliation storm happens (on this domain or another), check
`tools/statsview.sh <extension-stderr.log> opcalls` for a `dir.enumerate`
`cache`-vs-`repo` split before assuming the fix is or isn't working.

**Bonus finding, partially resolves `fileproviderd-runs-forever.md` open
question 4** ("does a rebuild alone silently relaunch a live production
`Provider.appex`, outside the graceful restart path?"): confirmed yes — a
plain `xcodebuild build` (no test run) caused `fileproviderd` to relaunch
`Provider` on its own initiative, unprompted, shortly after the build's
`RegisterWithLaunchServices` step. This one instance was graceful (no
stream reset), but it's a single data point on an otherwise-idle domain, not
a general clearance — see that doc for the full caveat and the still-open
diagnostic step (deliberately reproducing this on a healthy domain multiple
times).

**Also noticed along the way, unrelated and not fixed:** a persistent
`.snapshots` item on `KopiaBrowser-verify` stuck retrying `update-item` with
`FP -1005 "The file doesn't exist"`, throttled ~every 30 min and `count:16`
and climbing, present before any of this session's rebuilds/reloads. Worth
its own investigation sometime.

### 5. RESOLVED — `make test-swift`/`test-swift-app` hangs indefinitely on this machine

Found 2026-08-01 while running the full Swift test suite to validate the
`fetchPartialContents.md` prefetch-cache work. `CredentialStore.setPassword`
(`app/KopiaExtension/CredentialStore.swift:44`) writes the P5 dev credential
file with `Data.write(to:options:[.atomic, .completeFileProtection])`. On
this machine, right now, that call **blocks forever** in the kernel
(`open_dprotected_np`/`__open_dprotected_np`) instead of succeeding or
failing — confirmed via `sample` against the stuck `xctest` process, twice,
in two different test runs, both bottoming out in the identical stack:
`CredentialStore.setPassword → Data.write(to:options:) →
createProtectedTemporaryFile → _NSOpenFileDescriptor_Protected →
open_dprotected_np`. `.completeFileProtection` requires the OS's
data-protection keybag to be unlocked/available for that protection class;
something about this machine's current state (session type, FileVault
state, or similar) is preventing that, and unlike most syscalls this one
doesn't appear to time out or error — it just hangs.

**Blast radius is the whole test target, not one flaky test.**
`TestDomainHarness.makeDomain` — the shared setup helper most Swift test
classes use to stand up a domain — calls `CredentialStore.setPassword`
internally. `-skip-testing:KopiaExtensionTests/CredentialStoreTests` does
**not** avoid the hang: the very next suite (`DomainSessionTests`) hit the
identical stack via `TestDomainHarness.makeDomain`, confirmed via a second
`sample`. Only test classes that never call `makeDomain` (e.g.
`ConnectionTests`, 3 tests) can currently complete.

**Recovered by:** killing the whole `xcodebuild`/`xctest` process tree
(`pkill -9 -f "xcodebuild test"`, `pkill -9 -f "Agents/xctest"`) — normal
`Ctrl-C`/timeout was never tested since the hang was only caught after the
fact via a stalled background job. Each hung run had to be diagnosed with
`sample <pid> 2 -file /tmp/out.txt` since `ps` alone just shows 0.0% CPU
with no indication of *where* it's stuck.

**Not caused by the prefetch-cache work**: `CredentialStore.swift` and
`CredentialStoreTests.swift` have zero diff in that branch; confirmed via
`git stash` that the identical hang reproduces on a clean checkout too. This
is an existing, unrelated, machine/environment-state problem that happens to
block validating *any* Swift-side change on this machine right now, not
specific to this feature.

**Root cause confirmed (2026-08-04): not signed in at the console.**
`.completeFileProtection`'s data-protection keybag class is only available
once the machine's console session is actually logged in — a Terminal/SSH/CLI
session alone doesn't unlock it, which is exactly why the hang appeared
*machine-state*-dependent rather than code-dependent and why `git stash`
still reproduced it. Signing in at the console resolved it immediately: the
identical test command that had hung for 12+ hours completed in ~18–21s on
rerun, with zero changes to `CredentialStore.swift`. **How to apply:** if
`make test-swift`/`test-swift-app` (or any `.completeFileProtection` write)
hangs again, check whether the console is signed in before assuming a code
regression.

### 6. Unresolved — unscoped `kopia-paths ls`/`report` runs away on a large real domain

Found 2026-08-10 while verifying the `kopia-paths ls` mount-inference fix
(`documents/cli-paths.md` §7/§8/§10, `resolveCache`'s new
single-cache-file default) against the real, already-indexed
`KopiaBrowser-verify` domain. Reproduction: `cd` into the live mount root
(so `--source`/`--prefix` infer to the whole source, no `--prefix`) and run
bare `kopia-paths ls` against the real cache — **not** a synthetic or
constructed-large fixture.

**Observed:** the process ran for 20+ minutes, RSS climbed past **9GB** and
was still climbing, and it printed **zero lines of output** the entire
time — had to be force-killed (`kill -9`) rather than completing or erroring.
The cache's own sqlite file also grew to **4.2GB** during/because of the
run (size beforehand wasn't captured). Confirmed this isn't just "the mount
is generally slow": the same binary, run from a small subdirectory
(`music/`) with the same inferred cache, returned correctly in well under a
second.

**How this relates to the already-documented scaling gap:** `cli-paths.md`
§11 already flags an unscoped `report duplicates`/`report coverage` as an
acknowledged "minutes, not seconds" cost at real scale, with a named fix
(precomputed `dup_groups`/`coverage` summary tables) explicitly marked "Not
implemented." This observation looks worse than that acknowledged gap,
though — minutes-not-seconds would still produce output; this produced
none in 20+ minutes and grew memory without bound — so it's plausibly a
distinct bug on top of the known scaling gap, not just that gap being felt
for the first time against real data.

**Unconfirmed hypothesis, not yet diagnosed:** `pathsindex.Ls`
(`pathsindex/ls.go`) calls `resolvePath` and `membersOfObject` once per
matched row, and `membersOfObject` is invoked unscoped (`sourceID: nil,
subtreeRoot: nil`) even when the outer `ls` call itself is scoped to one
source — i.e. an N+1 pattern of extra round-trip queries per file, which
could multiply badly across a domain with millions of rows. Separately,
`cmdLs` (`cmd/kopia-paths/cmd_ls.go`) collects the entire `[]LsEntry` result
in memory before printing anything, which alone would explain zero
incremental output but not by itself explain multi-gigabyte-and-climbing
RSS for what should be a bounded row set. Neither has been profiled or
confirmed — this is a report of the symptom, not a diagnosis.

**Next steps for whoever picks this up:** reproduce with `pprof`/a memory
profile attached rather than `kill -9`; check whether `entries_object_id`
is actually being used by the `membersOfObject` query plan (`EXPLAIN QUERY
PLAN`) at this row count; and check whether the cache sqlite file's growth
is a real data increase or bloat from an unbounded in-DB temp structure
(e.g. SQLite spilling a big sort/group-by onto the main db file rather than
a separate temp file).
