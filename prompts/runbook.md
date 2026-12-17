# KopiaBrowser runbook

Operational and debugging reference for KopiaBrowser (design in `design.md`).
This is a **living document**: every implementation prompt that adds a log,
store, stat, or tool updates the matching section here (stipulated in
`design.md` §11 preamble). Entries marked **[planned Pn]** land with that
prompt; everything else works today.

Conventions used below:

```
GROUP=L3UL39T9CD.org.liqui.kopiabrowser       # App Group id (team-prefixed:
                                              # no provisioning profile needed on macOS)
CONTAINER=~/Library/Group\ Containers/$GROUP
TESTREPO=/tmp/kopiabrowser-testrepo
export GOMODCACHE=/Users/rjkroege/.go-mod     # all Go commands
```

## 0. Building & enabling the app

```sh
make app          # builds build/libkopiafp.a, then the Xcode project
open app/build/Debug/KopiaBrowser.app                      # normal launch
open app/build/Debug/KopiaBrowser.app --args --add-test-domain
                  # scripting hook: registers a "KopiaTest" domain for the
                  # P0 test repo without UI interaction (used by e2e).
                  # In the VM only (make vm-attach, §10): on the host it
                  # replaces the iCloud-synced production repository record.
```

**First install on a machine: the extension starts user-disabled.** macOS 26
shows no approval dialog; domains stay dead (`ls` of the CloudStorage dir
hangs, `fileproviderctl dump` shows `user-disabled` / `FP -2011 "Sync is not
enabled"`). Fix: **System Settings → General → Login Items & Extensions →
Extensions → File Providers (ⓘ) → enable KopiaBrowser.** Takes effect
immediately, no relaunch needed.

Targets: macOS 26+, arm64 only, dev-signed (team L3UL39T9CD, automatic
signing). Bundle IDs: `org.liqui.kopiabrowser` (app), `.provider` (appex),
`.extension` (framework), `.writer` (KopiaWriter launch agent).

### 0.1 KopiaWriter: r/w mounts need it (prompts/124)

Every r/w session runs in **one** process, KopiaWriter
(`Contents/Library/LoginItems/KopiaWriter.app`, launchd label
`org.liqui.kopiabrowser.writer`, Mach service
`L3UL39T9CD.org.liqui.kopiabrowser.writer`). The app registers it with
`SMAppService.agent` on every launch, and launchd starts it when a Provider
first connects. **If it isn't running or isn't allowed, every mount is
read-only**, and the app window says "Writer off". It shows in System
Settings → General → Login Items & Extensions; turning it off there makes
every mount r/o after the next domain reload.

```sh
launchctl print gui/$(id -u)/org.liqui.kopiabrowser.writer | head -20   # state, pid
pgrep -lf KopiaWriter
open KopiaBrowser.app --args --writer-status      # logs the SMAppService status
open KopiaBrowser.app --args --writer-unregister  # turn it off (mounts drop to r/o)
log show --last 10m --info --predicate 'subsystem == "org.liqui.kopiabrowser" AND category == "writer"'
```

- Its Go log is `<group container>/logs/writer-stderr.log` (the Providers'
  is still `extension-stderr.log`, for in-process r/o sessions).
- A Provider logs `session opened, handle N via KopiaWriter` or
  `via in-process (read-only)`.
- A r/w domain's session open waits up to about 30 s for the writer
  (prompts/135): `writer: not available (…)` per failed hello, then either
  `KopiaWriter answered on attempt N` or `KopiaWriter not available after
  N attempt(s)`. So the first request on a mount with the writer off takes
  ~30 s. A r/o fallback logs `… via in-process (read-only); retrying the
  writer every 30 s`; when the writer answers, `KopiaWriter answered:
  moving N read-only in-process session(s) to it`, then `KopiaWriter is
  back: closed the read-only session for <domain>; reopening through the
  writer`, then `session opened … via KopiaWriter` and `capabilities
  changed … now read-write`. No reload needed.
- `open KopiaBrowser.app --args --writer-register` turns the writer back on
  without reloading domains, and signals each r/w domain's working set
  (`writer: signalling the working set of <name>`). A plain launch
  registers and reloads the r/w domains. The signal is needed because
  fileproviderd invalidates an idle Provider about 5 s after its last
  request and the process exits, taking its 30 s retry with it. Turning
  the writer back on in System Settings sends no signal: the mount stays
  r/o until something next calls the Provider.
- When a mount's mode changes (writer off or back), the Provider logs
  `capabilities changed for <domain>: now read-only; re-reporting items`,
  and the next `workingSet.changes` lines report every item, one
  `batch N` (the observer's `suggestedBatchSize`) per line, `(more)` until
  the last (prompts/135).
- Every `workingSet.changes` reply is paged the same way (prompts/161): at
  most `batch N` IDs (added plus removed plus any re-report), `(more)`
  while changes stay pending, and fileproviderd asks again at once. A large
  commit or rebase therefore shows a run of `+N -0 (more) batch N` lines,
  and the Go log says `workingset.changes: page of U updated, R removed
  (batch N); more pending` for each page but the last. IDs between pages
  stay in the pending sets, so a close persists them like any other.
  A write refused while r/o shows as a sync error on the item
  (`.cannotSynchronize`); it uploads once the mount is r/w again.
- Lost working-set changes are counted (prompts/162). A non-empty reply
  logs, at `.error`, `workingSet.changes: +U -R [(more)] batch N anchor=A
  from=F fromRebase=K rebaseMarked=M` when it arrives and
  `workingSet.finished anchor=A` after `finishEnumeratingChanges` (empty
  replies stay `.info`, in the old shape plus the anchors). A reply line with
  no finished line from the same pid: the Provider died between them.
  `FEED GAP W2 [W3] from=F built=B lost +U -R fromRebase=K`: fileproviderd
  asked from an anchor before a reply it never got (W3 when that reply
  carried rebase changes). `FEED LOST AT CRASH W3|pending +U -R
  fromRebase=K domain=…`: the session died without a close owing those.
  Go logs the same as `[session] feed reply …`, `FEED GAP (prompts/162 …)`,
  `FEED LOST AT CRASH (prompts/162 …)`. Count them with
  `go run ./cmd/feedloss -last 1d [-golog <writer-stderr.log>]` (from
  `gokopiafp`; read-only, runs `/usr/bin/log show` itself, exit 1 on a hit).
  Debug faults for a guest check (`$CONTAINER/faults.json`, one shot: the
  Provider drops the exit keys (keeps `feedBatchSize`) and `_exit`s after the next non-empty reply
  arrives): `{"exitAfterFeedReplyUntil": <epoch s>,
  "exitAfterRebaseFeedReplyOnly": true, "feedBatchSize": 2}`.
- Sessions outlive their Provider (prompts/156). `invalidate` detaches a
  writer session instead of closing it (Provider log `invalidate: detaching
  session N`; Go log `repo.detach: session N … stays open`; writer log
  `repo.detach handle N`, or `peer pid P gone: detached handle N` for a
  Provider that died). When the Provider comes back, it adopts the open
  session (`repo.open: adopting open session N … (pendingChanges=…)`). The
  writer closes a session only on domain removal (`repo.closeDomain: closing
  session N`, sent by the app before it deletes the state dir), a reconfigured
  open, SIGTERM, or `idle close: session N had no Provider for 30m… and
  nothing to commit`. If KopiaWriter dies, each Provider drops its session
  (`KopiaWriter went away`) and reopens it on the next request.
- A close waits up to 15 s for requests already running on the session
  (prompts/152). Go log `close: session N still has requests running after
  15s; closing anyway` means one didn't finish; it then answers `op-failed`
  (`lookup "<id>": store closed; answering op-failed, not not-found`), never
  `not-found`.
- Every close persists the working-set changes still owed to fileproviderd
  (Go log `close: persisting pending working-set changes: U updated, R
  removed`, store meta key `pendingWorkingSet`); the next open reloads them
  (`repo.open: reloaded pending working-set changes`) and the Provider logs
  `session has pending working-set changes …; signalling the working set`
  (prompts/160). A writer restart or domain reload inside the 30 s debounce
  therefore still clears the "waiting to upload" badge.
- **Rebuilding while it runs:** it's a process of the old build, like a
  Provider. After deploying a new build, kill it (`pkill -x KopiaWriter`;
  SIGTERM closes its sessions, which flushes pending edits and persists the
  pending working-set changes). launchd starts
  the new binary on the next connection. Kill it *after* the new files are
  in place: a connected Provider gets it relaunched at once, and a writer
  started before the copy keeps the old build (prompts/130). Each start
  writes a `go archive revision` line to its log, which names the build (`dev` from `make app`).

**Picking up a code change in the running extension: do not `kill` the
`Provider` process.** `fileproviderd` treats an unannounced process death as
a failure and schedules a `stream reset`, which forces a full reconciliation
of the entire domain — every item gets re-enumerated through the extension
into the kopia repo. Observed cost on a domain with ~100k items: **~11 hours**
before it settled, during which the mount looked disconnected even though
the extension was alive the whole time (see `fileproviderctl dump`,
`+ reconciliation (N entries)` / `+ stream reset:`). Full incident and root
cause: `prompts/025-graceful-restart-path.md`.

If a storm happens again, `tools/statsview.sh <extension.log> opcalls` is the
diagnostic for whether `dir.enumerate`'s repo-read cache
(`prompts/005-dir-enumerate-cache.md`) is doing its job: expect `dir.enumerate`/`cache`
to dominate over `dir.enumerate`/`repo` once the storm re-walks directories it
already fully listed before. If `item.get` calls dominate instead, the cache
doesn't touch the bottleneck — see that doc's Step 0.

Instead, after rebuilding (`make app` / `make test-swift`):

```sh
# with the app already running: click "Reload Extension" next to a domain

# or, non-interactively (only takes effect on a fresh process launch —
# if KopiaBrowser.app is already running this may just reactivate the
# existing instance without re-running the hook; prefer the button above
# when the app is already open):
open app/build/Debug/KopiaBrowser.app --args --reload-domains
```

This calls `NSFileProviderManager.disconnect(reason:options:.temporary)` then
`.reconnect()` (`DomainModel.reloadExtension(_:)`) — tells `fileproviderd`
the extension is going away on purpose instead of letting it infer a crash.
**Confirmed to avoid the stream-reset fallback** (`prompts/062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error.md`'s
2026-08-27 live-check session: `fileproviderctl dump` showed `stream reset:
no` and unchanged reconciliation counts across two consecutive reloads) —
see `prompts/025-graceful-restart-path.md`'s "Open questions" for the
original open item this closes.

> **2026-09-19:** the Makefile now passes `SYMROOT=app/build` to every
> `xcodebuild` (test schemes included), so `make test-swift*` no longer builds
> into DerivedData, and `make app`/`release`/`test-*` first run
> `tools/quit-app.sh` (graceful quit; hard stop if a `Provider.appex` is
> still running; `FORCE=1` overrides). The gotcha below therefore only
> applies to DerivedData copies built before this change.

**Gotcha: reload can silently keep serving a stale build if the domain was
ever registered against a *different* build output location.** `make
app`/`make release` build into `app/build/Debug` (or `Release`) —
`xcodebuild -showBuildSettings` for `-target KopiaBrowser` resolves
`BUILT_PRODUCTS_DIR` there. But `make test-swift`/`make test-swift-app` (the
`-scheme KopiaExtensionTests`/`KopiaBrowserTests` xcodebuild **test**
actions) resolve `BUILT_PRODUCTS_DIR` to the standard Xcode **DerivedData**
location instead (`~/Library/Developer/Xcode/DerivedData/KopiaBrowser-*/Build/Products/Debug`)
— a completely different copy of the same-bundle-ID app. If a domain was
ever registered while a DerivedData-built copy was the one running (e.g. a
prior `make test-swift-app`, which briefly launches the host app), a later
`make app` + reload can rebuild and re-register `app/build/Debug` all it
wants — `fileproviderctl dump` still shows `stream reset: no` and the
extension log still shows fresh PIDs and "reloadExtension: disconnecting
…" — while the domain keeps being served by the untouched, stale DerivedData
copy. **Diagnose**: `ps aux | grep Provider.appex` and check which of the
two locations the running `Provider` binary's path actually starts with. If
it's DerivedData, refresh that copy directly without launching anything:
`cd app && xcodebuild build-for-testing -project KopiaBrowser.xcodeproj
-scheme KopiaBrowserTests -configuration Debug -destination
'platform=macOS,arch=arm64'` (matches that scheme's `BUILT_PRODUCTS_DIR`
exactly; `build-for-testing` stages the binaries and re-runs
`lsregister -f -R` without running any tests), then reload as usual. Found
live during `prompts/062`'s build+reload+live-check session, 2026-08-27.

**This DerivedData fix is itself a live-kill risk if the domain is
currently connected — disconnect first.** `build-for-testing`'s `codesign
--force` step replaces the on-disk binary/signature of the *actively
running* `Provider` process, which `fileproviderd`/ExtensionKit treats as
an unannounced death ("Invalidating ... reason: extension was
unregistered") — the same costly path the warning at the top of this
section exists to prevent, just triggered by a rebuild instead of a `kill`.
Confirmed live, 2026-09-11 (`prompts/088`'s redeploy): `fileproviderctl
dump` showed `+ stream reset: yes` afterward for a 9.1TB/6M-item domain.
**Always disconnect gracefully first** (Reload Extension button, or
`NSFileProviderManager.disconnect(reason:options:.temporary)`/
`--reload-domains`) *before* rebuilding a live-registered binary by any
method — this applies to the DerivedData path above just as much as a plain
`make app` against `app/build/Debug`.

### Release build (`make release`)

```sh
make release                    # Developer ID signed + notarized releases/KopiaBrowser-<rev>.dmg
make release NOTARIZE=0         # signed, skip the (minutes-long) notarization; NOT distributable
make release SIGN=dev           # local build on THIS Mac only: Apple Development signed,
                                # no notarization; NOT distributable
open app/build/Release/KopiaBrowser.app   # after SIGN=dev
```

**One command, no manual steps** (prompts/013 item 1). The default `make
release` is the only build that runs on another Mac: the Go archive is built
with the release backends, `xcodebuild archive` + `-exportArchive`
(`tools/ExportOptions.plist`, method `developer-id`, Xcode creates the
Developer ID provisioning profiles via `-allowProvisioningUpdates`) produces a
Developer ID signed app, then `tools/package-release.sh` notarizes and staples
the app, builds `releases/KopiaBrowser-<rev>.dmg` (app + `/Applications` link),
signs the dmg, notarizes and staples it, and checks `spctl -a -t open
--context context:primary-signature -v <dmg>` and `spctl -a -vv <app>`, both of
which must say `accepted, source=Notarized Developer ID`.
`tools/release-preflight.sh` runs first and stops with a plain message if the
Developer ID certificate or the `notarytool` keychain profile
(`NOTARY_PROFILE`, default `kopiabrowser-notary`) is missing. **As of
2026-09-20 neither exists on this Mac, so the Developer ID path (archive,
export, notarize, staple, spctl) has never been run end to end — only the
preflight failure, the `SIGN=dev` path and a `DRY_RUN=1` of the packaging steps
are verified.** One-time setup: `prompts/013-…` "Briefing".
Every executable in the bundle (app, `Provider.appex`, `KopiaExtension.framework`)
needs the hardened runtime and a secure timestamp or notarization rejects it;
the export step normally handles that.

**Publishing to GitHub** (prompts/192). Commit the release notes and push main
first, since the dmg is named after the commit it was built from:

```sh
make release
DRY_RUN=1 ./tools/publish-release.sh release-notes/<date>.md   # checks only
make publish-release NOTES=release-notes/<date>.md
```

It refuses unless the dmg was built from GitHub's `main` and is notarized. It
uploads a draft, downloads it again to compare checksums, then makes it public
as `v1.0.<build number>`. README links to `releases/latest`, so it needs no
change.

**Which revision is running?** Every release build stamps
`REV = git describe --always --dirty --abbrev=12` (`-dirty` for an unclean tree)
and `BUILDNUM = git rev-list --count HEAD`:

```sh
plutil -p app/build/Release/KopiaBrowser.app/Contents/Info.plist | grep -E "KopiaGitRevision|CFBundleVersion"
plutil -p .../Contents/PlugIns/Provider.appex/Contents/Info.plist | grep KopiaGitRevision
/usr/bin/log show --last 10m --predicate 'subsystem == "org.liqui.kopiabrowser"' | grep "extension init.* rev "
grep "go archive revision" "$CONTAINER/logs/"*   # the Go archive stamps its own; Debug says "dev"
```

Debug builds report `dev`. `hdiutil create` prints a deprecation warning on
macOS 27 (`diskutil image create from` is its replacement); it still works.
Entitlements: Release builds use `*.release.entitlements` (no `/tmp` test-repo
exception); the variant is generated by `tools/gen-entitlements.sh`.

`make release` forces a fresh `build/libkopiafp.a` with `KFPTAGS=release`
(cloud-SDK storage backends — S3, Storj, Azure — instead of the lean dev
set, `gokopiafp/backends_release.go`) built `-trimpath -ldflags "-s -w"`
(strips the symbol table/DWARF info; measured ~40 MB vs. ~64 MB for an
unstripped dev archive with fewer backends compiled in), then builds the
`KopiaBrowser` target with `-configuration Release` (Swift
`SWIFT_OPTIMIZATION_LEVEL = -O`, vs. `-Onone` for Debug).

**Graceful switch from a running Debug build to Release:** Debug and Release
share identical bundle IDs (`org.liqui.kopiabrowser` / `.provider` /
`.extension` — verified with `PlistBuddy -c "Print :CFBundleIdentifier"` on
both `Info.plist`s) and the same App Group container, so switching is
mechanically the same "pick up a rebuild" case above, not a fresh install:

```sh
# 1. quit the running Debug KopiaBrowser normally (Cmd-Q / osascript quit —
#    never kill -9, see the stream-reset warning above)
# 2. launch the Release build and immediately disconnect/reconnect every
#    registered domain, same scripting hook as a Debug rebuild:
open app/build/Release/KopiaBrowser.app --args --reload-domains
```

`--reload-domains` iterates `DomainConfig.loadAll()` — persisted in the
App Group's `UserDefaults`, not tied to which `.app` bundle registered
them — so it reconnects domains a Debug process created just as well as
ones a prior Release process created. As above, verify with
`fileproviderctl dump` that no stream reset was triggered.

## 1. App Group container layout **[store/stats layout wired in P5]**

```
$CONTAINER/
  kopia/config              # legacy, no longer written (see §8.1)
  kopia/cache/<hex repo ID>/  # kopia content/metadata cache, one folder per
                            # repository unique ID (prompts/137: a recreated or
                            # different repository never reads another's blobs;
                            # other repositories' folders are pruned on open)
                            # (no config file and no credentials/ directory since prompts/095:
                            # the repository connection lives only in the Keychain, §8.1;
                            # kopia/cache/ is just cached blobs)
  domains/<domain-id>/
    store/store.bbolt       # metadata store (see §4)
    store/delta/            # dirty content, files named <itemID>.<generation>
    store/staging/<ns>/     # per-snapshot hard links pinning frozen dirty content
                            # during an upload; swept at open (SweepStaging) — a
                            # leftover means a run was killed mid-upload
    store/prefetch/prefetch.bbolt  # region bookkeeping for the read cache below
    store/prefetch/<itemID>        # sparse cache file per resident item, one
                                    # per clean file content.ensure has touched
                                    # (prompts/018-prefetch-cache.md); LRU-capped at
                                    # 64 resident files by default
```

`store/prefetch/` is a **separate** bbolt database from `store.bbolt`, not a
bucket in it — deliberately isolated from the metadata/delta store's
overlay-drain machinery (§4) so a bug in the read-cache can't affect
upload/dirty bookkeeping. It's a pure accelerator: holds bytes pulled from the
kopia repo ahead of being asked, distinct from and in addition to whatever
FileProvider's own materialized copy under `~/Library/CloudStorage/…` holds
(prompts/018-prefetch-cache.md explains the relationship). Survives a graceful
extension reload like everything else under `domains/<id>/`; wiped, with no
extra code, by the existing domain-removal cleanup (§6).

There is no longer a per-domain `stats/` directory: statistics events are
written to the shared extension log (see §2/§5), not a separate rotated file.

- Domain configs (id, display name, source, read-only flag) live in the
  app-group `UserDefaults` under key `domains`
  (`defaults read $CONTAINER/Library/Preferences/$GROUP.plist` — or via the
  app UI).
- **One repository at a time.** There is a single `kopia/config` +
  `kopia/cache/` and a single credential, and `DomainSession.open` resolves
  them through fixed shared paths — a `DomainConfig` records only the *source*,
  not which repository backs it. All domains therefore share the one imported
  repository. Importing a *different* repository is a **switch**, not an
  addition: the new config overwrites the old one, which would silently break
  every existing domain (each would look up its source in the wrong repo). The
  app guards this: importing while domains exist raises a "Switch repository?"
  confirmation; on confirm it removes the outgoing domains first — removal
  drives the extension's `invalidate → session.close → debounce flushAndClose`,
  snapshotting any pending edits into the still-current repo — and only then
  writes the new config and adds the new domain (`DomainModel.confirmSwitch` /
  `removeDomains`). The session/FFI layer's support for distinct sequential
  repos is locked by `TestSwitchRepositories` (`session/switch_test.go`).
- `tools/container.sh` **[planned P5]** — prints the resolved container path,
  disk usage per subdirectory, and per-domain summary (item count, dirty
  count, queue depth via kvdump).

## 2. Logs

### Extension / app logs (unified logging)

Our subsystem string: `org.liqui.kopiabrowser` (os_log wiring lands with the
real extension logic in P5).

```sh
# live tail of everything ours
log stream --level debug --predicate 'subsystem == "org.liqui.kopiabrowser"'

# last hour, including Go-side messages routed through the FFI event callback
log show --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser"' --info --debug
```

- `tools/logs.sh [stream|show <window>]` **[planned P5]** wraps the above.
- **Go-side log** (both statistics events and freeform diagnostics) is written
  by the standard Go logger to a durable app-group file, set once at extension
  startup via `kfp_set_log_path` (`Shared.extensionLogPath`; the app process
  uses `Shared.appLogPath`). Statistics events appear there as pretty-printed
  JSON blocks — see §5.
- **Logging is optional.** It is controlled from Swift via
  `KopiaFFI.setLoggingEnabled(_:)` → `kfp_set_logging_enabled`, and is **on by
  default only in debug builds** (`#if DEBUG`); release builds start silent.
  A Go build with `-tags debug` also defaults it on, and setting the
  `KOPIAFP_LOGGING=1` (or `=0`) environment variable overrides the default at
  process start — handy for `go test` and CLI tooling.
- **`category == "putback"`** (prompts/063, fourth proposal): the app-process
  side of the File-menu "Put Back…" flow (`app/KopiaBrowser/PutBackView.swift`)
  logs `.info` at mount-path resolution and per-item resolve/accept —
  `log stream --predicate 'subsystem == "org.liqui.kopiabrowser" AND category ==
  "putback"'`. Runs in the **app's own process** (`KopiaBrowser.app`), not an
  extension, so `ps aux`/`pluginkit` don't apply — just watch the app's own
  lifetime.

### Checking whether an app-extension target is loaded/registered/running

Three different targets, three different lifecycles — don't use the wrong
check for the wrong one:

- **`Provider.appex`** (the FileProvider extension, one process per domain,
  runs continuously once fileproviderd starts it): `ps aux | grep
  Provider.appex` shows a persistent PID per live domain (§0 above); its
  own log lines carry `category == "extension"`.
- **A Share Extension** (`com.apple.share-services` — e.g. prompts/063's
  now-removed `PutBackShare.appex`, kept here as a general technique in
  case a future Share Extension is ever added; this project has none
  live as of 2026-08-28) launches fresh only while the user has an actual
  Share-sheet action open, then exits: `ps aux | grep <ExtensionName>`
  shows **nothing** except during that narrow live window — its absence
  is not evidence it's broken, only that no one is using it right now.
  Two other checks matter more for this kind of extension:
  - **Registration**: `pluginkit -m -v -A -i <bundle-id>` (or `-p
    com.apple.share-services` to see every Share Extension registered on
    the machine, as a sanity check that the system's extension broker
    (`pkd`) is tracking a given bundle at all — a leading `+`/`-`/`!`/`=`/`?`
    character per `pluginkit`'s own man page is the user's election state
    for that plug-in; no leading character at all means no election has
    been made either way yet, not an error). Confirmed live (2026-08-28,
    with `PutBackShare` while it existed) that `com.apple.share-services`
    extensions genuinely are tracked this way, in contrast to the next
    bullet.
  - **Its own log lines**: give any such extension a `Logger(subsystem:
    "org.liqui.kopiabrowser", category: "<something>")` and filter with
    `log stream --predicate 'subsystem == "org.liqui.kopiabrowser" AND
    category == "<something>"'` (same subsystem as everything else ours)
    — `PutBackShareViewController.swift` logged `.info` (persisted, not
    `.debug`) at launch, item resolution, and each step, precisely
    because the process is too short-lived to reliably catch with
    `ps aux` alone; the same pattern applies to any future one.
- **A FileProviderUI extension (`com.apple.fileprovider-ui`) is
  fundamentally different and *not* covered by either check above** —
  documented here as a hard-won negative finding, not a hypothesis:
  confirmed live (2026-08-28, prompts/063) that `pluginkit -m -v -A` never
  lists such an extension **at all**, even after an explicit manual
  `pluginkit -a <path>`, and a full unfiltered `log show` across an entire
  extension reload contains zero lines mentioning it from any process.
  `fileproviderctl evaluate <path>` (§9's `evaluate`) is the only thing
  that reflects whether Finder will actually offer a given custom action
  at all — for a `com.apple.fileprovider-ui` extension specifically, the
  answer on macOS is: it never will, regardless of what `pluginkit`/`log`
  say, because the mechanism doesn't apply on this platform (see
  prompts/063's Notes for the full investigation). Don't spend time
  looking for a FileProviderUI extension in `pluginkit`'s registry again —
  this was checked thoroughly and the answer is no.

### Diagnosing per-request overhead (e.g. slow `tar xzf` on unmaterialized files)

`fetchContents`/`fetchPartialContents`/`createItem`/`modifyItem`/`deleteItem`
(`Extension.swift`) each log a `start` line when the queued closure begins
and a `done`/`failed` line when it completes, with `elapsed_ms` covering the
**whole** round trip from inside the closure — item.get, scratch-file setup,
and the read/write loop, not just the repo call — and, since
`prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md`,
`queue_wait_ms`: how long the request sat queued on `Extension.queue`
*before* that closure even started (measured from the moment FileProvider
called the method, at the `queue.async` call site itself). The two together
localize where time goes without cross-referencing anything by hand:

```
fetchPartialContents start item=<id> requested=[<loc>, <loc+len>) align=<n> queue_wait_ms=<ms>
fetchPartialContents done item=<name> aligned=[<start>, <end>) bytes=<n> queue_wait_ms=<ms> elapsed_ms=<ms>
```

Each fetch calls `item.get` before and after the read, so the item it
returns is the one the bytes belong to (prompts/149). When the content
version or size moved in between (an edit, a rebase), it drops the bytes and
reads again, up to 3 times, logging
`<op> item=<id> changed during the read (version A size N -> version B size M), attempt k/3`;
after the third it fails with `.serverUnreachable` (`kept changing during 3 reads`).
`fetchPartialContents` passes the minimal range and alignment to
`content.ensure` as given, and Go aligns, clamps and trims the reported
region (`session/partialrange.go`).
With `.strictVersioning` set, a partial fetch of an item no longer at the
requested content version logs
`fetchPartialContents item=<id> strict version mismatch (have <version>); versionNoLongerAvailable`
and fails with `.versionNoLongerAvailable` (fileproviderd then treats it as
a remote update and asks again). `fetchContents` never fails that way: it
serves the current version. A partial fetch whose region is the whole file,
`[0, size)`, returns `.knownSparseRanges`, so fileproviderd marks the file
fully materialized (prompts/163).

A caller that reads through a lazily-materialized file sequentially in small
blocks (`tar xzf` is the motivating case) drives `fetchPartialContents`
repeatedly, one aligned block per call. These lines are logged at `.info`,
**not** `.debug`, deliberately: unified logging does not persist `.debug`
messages to the on-disk store, so they're only visible if `log stream` is
already attached at the moment they fire — useless for "what happened during
that `tar` run I already finished." `.info` (like `enumerator(for:)` in
`Enumerator.swift`) *is* persisted, so a post-hoc `log show` finds it:

```sh
log show --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser" AND category == "extension"' --info \
  | grep fetchPartialContents

# or live, while the access is happening:
log stream --level info --predicate 'subsystem == "org.liqui.kopiabrowser" AND category == "extension"' \
  | grep fetchPartialContents
```

Cross-reference against the Go-side `fetch` stats event (§5,
`tools/statsview.sh <extension.log> fetches`), which times only the inner
`Session.readContent` call (delta-file read or `Repo.ReadFile`) in `Ms`. For
the same block: `elapsed_ms` (Swift, outer) minus `queue_wait_ms` minus that
event's `Ms` (Go, inner) is time spent entirely outside our own code and our
own dispatch queue — item.get's `kfp_call` marshalling, scratch-file
creation/truncation, or fileproviderd/XPC overhead we don't control. A large,
consistent residual there — with `queue_wait_ms` staying small — points
outside this codebase; a large `queue_wait_ms` instead would mean
`Extension.queue` (a concurrent `DispatchQueue`, `Extension.swift`) itself
is backed up — worth knowing, but per
[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]'s
2026-09-14 close-out, don't reach for parallel enumeration as the fix: live
`store.Store.mu`/dispatch-cadence data shows our own locking costs
microseconds against a `fileproviderd` pacing floor measured in minutes, so
internal parallelism has no meaningful latency budget left to reclaim. If
`elapsed_ms`
tracks `Ms` closely across many small aligned blocks with both other terms
near zero, the hypothesis holds: overhead is dominated by a per-call cost in
the kopia repository path (object-reader setup, index lookups, decryption)
that doesn't amortize over the small number of bytes each aligned block
carries.

**Request-rate attribution** (`prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md`):
the above localizes cost *within* one request; `tools/statsview.sh
<extension.log> dispatch` (§5) instead shows the *rate* fileproviderd issues
requests at, per op kind — a request-inter-arrival floor that stays flat
regardless of how fast `elapsed_ms` is, is fileproviderd's own pacing, not
something any of our own latency fixes would touch. `tools/statsview.sh
<extension.log> lock` (§5) separately rules our own `store.Store.mu` in or
out as a contention source, closing
[[006-item-get-dominates-storm-call-volume]]'s long-open profiling task.

**Measured root cause (2026-07-31) and the fix**: for the `tar xzf` case,
neither hypothesis above was it — a live `tar xzf` of a 28.4 MB de-reified
fixture showed our own code (repo read + FFI + scratch file) at ~30 ms
median per block, and **~640 ms of dead time between one request's `done`
and the next request's `start`** — i.e. almost all the time was outside
`Extension.swift`/`gokopiafp` entirely, in `fileproviderd`'s per-block
request cadence. `content.ensure`/the prefetch cache (`prompts/018-prefetch-cache.md`,
`gokopiafp/prefetch/`) is the fix: it collapses many small aligned requests
into far fewer real repository round trips by answering each request with a
generous, already-materialized region instead of exactly what was asked.
Cross-reference the `prefetch` stats kind (§5,
`tools/statsview.sh <extension.log> prefetch`) — a sequential read should
show mostly `hit` after the first few requests.

**`log show` gotcha for a high-volume burst**: unified logging's persistence
store throttles/samples repeated similar `.info` messages under heavy volume
(observed: a `log show` covering a ~20-minute, ~1,800-request `tar` run
returned only the last handful of lines, even though every line was logged
at `.info`). For diagnosing a sustained burst, attach `log stream` *before*
the burst starts and capture to a file — don't rely on a post-hoc `log show`
to have kept everything.

### Diagnosing lost moves/renames

`createItem`/`modifyItem`/`deleteItem` (`Extension.swift`) previously logged
nothing at all — unlike every other entry point, they gave no evidence of
what Finder asked for, whether the FFI call succeeded, or why. They now log a
`start`/`done`/`failed` line each, at `.info` (persisted, like
`fetchPartialContents`):

```
modifyItem start item=<id> fields=<NSFileProviderItemFields raw value> rename=<bool> name=<newName> reparent=<bool> newParent=<id|-> contents=<bool>
modifyItem done item=<id> name=<name> parent=<parentID>
modifyItem failed item=<id> rename=<bool> reparent=<bool> newParent=<id|-> error=<message>
```

```sh
log show --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser" AND category == "extension"' --info \
  | grep -E 'createItem|modifyItem|deleteItem'
```

The Go side (`session/ops.go`, tag `[session]`) mirrors this at the store
level — `item.modify rename:`/`rename ok:`/`rename failed:` lines report the
old and new `(parentID, name)`, whether the moved record's old placement got
tombstoned, and (for directories) `enumeratedAt` — an empty value means the
moved directory's children were **never faulted in from the base snapshot**
(the "not reified locally" case), which is the scenario under suspicion for
lost moves as of 2026-08-11 (see `prompts/005-dir-enumerate-cache.md` for what
`enumeratedAt` means). `item.create`/`item.delete` log similarly, which is
how to tell a real `modifyItem` call apart from a `deleteItem`+`createItem`
pair Finder might issue instead for some move.

Because a move isn't durable until its snapshot lands, also cross-reference
the snapshot pipeline: `[snapshot] modified going into upload (trigger=…): id=…
type=… parent=… name=…` lines (`gokopiafp/createsnapshot.go`) list every
record about to be uploaded, and `[snapshot] commit skip (…): id=… parent=…
name=…` lines name exactly which modified records didn't make it into the
just-uploaded manifest (previously only a `skipped` **count** was logged, via
the `snapshot` stats event). A record renamed/reparented again while an
earlier snapshot for it is still uploading is the known race this surfaces:
`commitSnapshotToStore` resolves the uploaded manifest using the record's
**current** (not upload-time) parent chain, so a second move during the
upload window makes the commit look the item up in the wrong place and skip
it — safe (left dirty for the next snapshot) but worth confirming against
these lines if a move looks "lost" only to reappear later.

```sh
log show --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser"' --info \
  | grep -E '\[session\] item\.(modify|create|delete)|\[snapshot\]'
```

**Root cause found, 2026-08-11 (the "pi-game-boy" incident): not a store bug
at all.** Live-reproduced against `KopiaBrowser-verify` while it was mid
reconciliation storm (`prompts/005-dir-enumerate-cache.md`): a Finder move of a
large, already-registered directory triggered **zero** `createItem`/
`modifyItem`/`deleteItem` calls into the extension (confirmed via the
logging above, both sides) — the move never reached our write path at all.
`fileproviderctl dump` showed the real mechanism instead: fileproviderd's
reconciliation was retrying `deleteItem` on several directories
(`org.liqui.kopiabrowser` domain, items resolving to `documents`, `scans`,
`synergy`, `pi-game-boy`, …) every retry cycle for hours, every one failing
with our own `op-failed: deleting: item "…" has local children` error, and
falling back to defensively re-materializing a duplicate `"<name> (restored)"`
copy rather than losing data — which is what a moved directory "reappearing"
actually was.

The bug: `deleteItem` (`Extension.swift`) received
`options: NSFileProviderDeleteItemOptions` but never inspected it, so a
recursive-delete request (`.recursive`, what the system sends for a
directory with descendants) was indistinguishable from a plain delete.
`Store.Delete` (`gokopiafp/store/store.go`) then unconditionally rejected
deleting any directory with a registered child, with no cascade path —
correct for the non-recursive case, wrong for the recursive one. **Fixed**:
`deleteItem` now forwards `options.contains(.recursive)` through to
`item.delete`'s new `recursive` arg; `Store.Delete(itemID, recursive)`
recursively purges registered descendants (content released, records and
child-index entries removed outright, never individually tombstoned) before
applying the same single-tombstone-at-base-placement logic as the childless
case — that one tombstone already masks the whole base subtree, registered
or not, so the purge only ever touches what's actually in the store
(bounded by `ChildrenOf`, never the live/unregistered base tree). Non-recursive
delete of a non-empty directory is still rejected, unchanged.

```sh
# confirm the fix reached a stuck domain: the delete-item retry queue in
# fileproviderctl dump should drain instead of climbing, and the
# reconciliation entry count should start falling
fileproviderctl dump | grep -A2 "delete-item:"
fileproviderctl dump | grep "reconciliation ("
```

**Follow-up, same day: the recursive-delete fix alone did not stop the storm
— found the actual reconciliation-growth mechanism.** After deploying the fix
above, the 8 already-stuck items sat unchanged for the next ~11 hours (retry
counts climbing per fileproviderd's own bookkeeping, but **zero** calls ever
reached the extension — confirmed via the logging above on both sides, across
the whole log file) while the reconciliation count kept climbing: 107,717 →
129,205 → 152,584 → 220,541 → 233,435 → 475,264. Individual files deleted by
hand ("Departures...mp4") reappeared too, ruling out "only directories with
children are affected."

Root cause: `Extension.mapError` (`Extension.swift`) mapped **every**
unrecognized FFI error code — including `op-failed`, the generic code nearly
every business-logic rejection in `session/ops.go` used (name collisions,
"has local children", etc.) — to `NSFileProviderError.serverUnreachable`.
That is Apple's "the provider is transiently down, retry with backoff" code.
A permanent, deterministic rejection (this name is taken; that directory
isn't empty) reported as transient never resolves by retrying, and per
Apple's own documented reconciliation triggers, `serverUnreachable` and
similar errors are exactly what makes the framework distrust its incremental
state and fall back to a full re-enumeration — so every one of these
rejections was plausibly re-triggering the very storm that kept re-attempting
them, compounding over time as reconciliation surfaced more of the same
class of item (the growth from ~108k to ~475k tracks this).

**Fixed**: two of `op-failed`'s most common, genuinely-permanent causes now
get their own codes instead of falling into the generic default:
- `Store.Delete`'s non-recursive rejection wraps a new sentinel,
  `store.ErrHasChildren`; `opItemDelete` detects it via `errors.Is` and
  returns `not-empty` instead of `op-failed`. Swift maps `not-empty` →
  `NSFileProviderError.directoryNotEmpty`.
- `Store.Rename`/`CreateFile`/`CreateDir`'s name-collision rejection wraps
  `store.ErrAlreadyExists`; `opItemModify`/`opItemCreate` detect it and
  return `already-exists`. Swift maps it → `NSFileProviderError.filenameCollision`.

Both are permanent-until-the-caller-changes-something failures, so both now
tell fileproviderd exactly that instead of "come back later." The generic
`op-failed` → `.serverUnreachable` default is deliberately kept for
everything else not yet classified (repo I/O errors during content
operations, for instance, really can be transient) — narrowing the default
further is future work if evidence points at another specific cause the same
way this one did.

**A third cause found live, 2026-08-16**, the same way: a rapid, unthrottled
retry loop (`item.create failed: parent="snap:…" … unknown parent`, dozens
of identical attempts per second against a stale `.snapshots`-rooted parent
ID) was reported as `op-failed`/`.serverUnreachable` and is suspected of
contributing to a reconciliation storm on the live domain observed the same
day (`stream reset: yes`, reconciliation entries growing, `dir.enumerate`
100% live-repo reads with zero cache hits). `.snapshots/` is permanently
read-only and outside the store entirely (design.md §4/Q3), so any create or
rename targeting it can never succeed by retrying. **Fixed**: `Store.Register`/
`CreateFile`/`CreateDir`/`Rename`'s "unknown parent" rejection now wraps a new
sentinel, `store.ErrParentNotFound`; `opItemCreate`/`opItemModify` detect it
and return `not-found` instead of `op-failed`. Swift already mapped
`not-found` → `NSFileProviderError.noSuchItem` (used elsewhere for missing
items), so no Swift-side change was needed. Regression test extended:
`TestWriteIntoHistoryRejected` (`gokopiafp/session/write_test.go`) now also
covers the rename-into-`.snapshots` case and asserts `not-found`, not
`op-failed`.

**A fourth, 2026-11-09 (prompts/148, from 120's code reading, not seen
live):** `item.delete` of an item the store doesn't hold (never known,
already removed, or already a tombstone) was `op-failed` →
`.serverUnreachable`, retried forever. The `deleteItem` header says "the
extension should report a success". **Fixed**: `Store.Delete` wraps
`store.ErrUnknownItem` and `opItemDelete` returns success, logging
`[session] item.delete: id="…" already gone; reporting success` (stats
outcome `duplicate`). A recursive delete now also logs `purged=<n>`, the
descendants it reports as deleted on the next `workingSet.changes`.

**A fifth and sixth, 2026-11-10 (prompts/153, 158):**
- A move that would make a cycle, or put the item under a file or a
  deleted directory, wraps `store.ErrInvalidMove`; deleting the root wraps
  `store.ErrDeleteRoot`. Both answer `refused` (Swift `.cannotSynchronize`,
  or `.deletionRejected` on delete), never `op-failed`.
- A rename onto a name another item still holds no longer answers
  `already-exists` (it was retried forever: fileproviderd never sent the
  holder's own rename). The holder is parked under
  `.kopiabrowser-parked-<id>-<name>` until its rename arrives (design.md
  §5.2). Lines:

  ```
  [session] item.modify rename: parked id="…" from=(…,"swapB.txt") as ".kopiabrowser-parked-i32-swapB.txt" until its own rename arrives
  [snapshot] commit: parked item left out: id=… parkedFrom=…        # a commit raced the parking
  [session] PARKED ITEM NEVER RENAMED: id=… left "…" and stays as "…"  # Go, at commit start
  PARKED ITEM NEVER RENAMED: item=… left … and stays as …            # Swift, .error
  ```

  A `PARKED ITEM NEVER RENAMED` means fileproviderd never sent the
  holder's rename (or delete): the file is committed and shown under its
  temporary name, nothing is lost. Look up the swap around it with the
  `item.modify` lines above.

**2026-11-10 (prompts/143, 154; 164 decisions 5, 6, 8):**
- A reimport (`createItem` `.mayAlreadyExist`) of a file with no contents
  opened `""` → `op-failed` → `.serverUnreachable`, retried forever. Now a
  reimport is matched first (design.md §5.2), and an unmatched dataless file
  answers a nil item. Lines (`grep 'item.create reimport'`):

  ```
  [session] item.create reimport matched: parent="…" name="…" type="f" id="i12"
  [session] item.create reimport without contents unmatched: parent="…" name="…"; answering no item
  [session] item.create reimport unmatched: parent="…" name="…" type="f"; creating
  ```

  Swift's `createItem start` line now carries `mayAlreadyExist=` and
  `deletionConflicted=`.
- **2026-11-15 (154 live check):** Go's log is off in Release, so
  item.create's answer carries `reimport` (`matched`, `none`, `created`)
  and Swift logs reimports at **.error** (kept in the persisted log, also on
  the host): `createItem start … mayAlreadyExist=true` and `createItem done
  … reimport=matched` (or `reimport=none (unmatched, no item)`). A
  `createItem failed … already-exists` for a reimport is a local, not yet
  uploaded item; it should match once its upload lands. One that keeps
  failing is a bug. To force a reimport on the **guest** (Debug only; never
  on the host's real domains):

  ```sh
  ./tools/vm/vm.sh run 'osascript -e "tell application id \"org.liqui.kopiabrowser\" to quit"; sleep 3; open -n ~/Deploy/KopiaBrowser.app --args --reimport-domain KopiaTest'
  ```

  It logs `reimport-domain <id> (KopiaTest): … reimport started` (app,
  .error), then a createItem per item fileproviderd holds.
- A date-only modify (`modifyItem start … fields=192 … contents=false`) is
  stored: `[session] item.modify modTime ok: id=… modTime=… changed=true`.
  If the same item's `fields=192` repeats, fileproviderd isn't taking the
  answer (the 119 loop shape).
- A delete whose `baseVersion` a rebase made out of date is refused
  (`.deletionRejected`, the file comes back with the other client's edit):
  `[session] item.delete refused: id=… name=… baseVersion=… is out of date (current …)`.
  Swift's `deleteItem start` line carries `baseVersion=`.

**Believed benign but unverified, flagged rather than changed**:
`DirectoryEnumerator.enumerateChanges` (`Enumerator.swift`) is a hardcoded
no-op ("no external-change detection yet (P6)") and has no
`currentSyncAnchor` override, unlike `WorkingSetEnumerator`. Per design.md
§4/P6, all real change tracking is meant to flow through the working-set
enumerator alone — regular per-directory enumerators are believed to never
have `enumerateChanges`/`currentSyncAnchor` invoked by
`NSFileProviderReplicatedExtension`'s change model. No live evidence either
way was gathered this round; worth confirming before ruling it out entirely
as a contributor to invalid-anchor-triggered reconciliation.

**2026-11-09 (prompts/150):** the host's persisted log had no
`dir.enumerateChanges` line, against 15 `dir.enumerateItems`, 51
`enumerator(for:)` and 2 `workingSet.enumerateChanges` lines. That is weak
evidence: `.info` lines survived less than a day (05:09–17:59), and
fileproviderd persisted 8 lines in 5 days. So the call now logs at `.error`,
which is kept longer. Any hit means fileproviderd does call it:

```sh
/usr/bin/log show --last 30d --predicate 'subsystem == "org.liqui.kopiabrowser" AND eventMessage CONTAINS "dir.enumerateChanges called"'
```

**Working-set starting list (prompts/164 decision 18).** It stays empty.
`workingSet.enumerateItems called` logs at `.error` too. fileproviderd
calls it after a `syncAnchorExpired` (and at a domain's first enumeration).
Guest check, 2026-11-11: around 2,700 empty answers in 50 s (144's loop,
forced with `faults.json` `anchorExpiredUntil`) left all 24 items in
`snapshot fs`/`snapshot fp` (25 entries before and after) and fpstate's
four-way report clean.

```sh
/usr/bin/log show --last 30d --predicate 'subsystem == "org.liqui.kopiabrowser" AND eventMessage CONTAINS "workingSet.enumerateItems called"'
```

### Backing content gone from the repository (prompts/075)

Retention and maintenance delete old snapshots, and `kopia snapshot delete`
can remove every snapshot of a source. A domain left without its backing
content is reported, once per transition, as:

```
[session] backing missing: source "<source>" manifest="<base>" is not in the repository
[session] backing missing: pinned "<source>" manifest="<pinned id>" is not in the repository
[session] backing restored: source "<source>" ...        # snapshots came back (e.g. our own commit)
stats backing {"what":"source"|"pinned","source":…,"manifest":…,"missing":true|false}
BACKING MISSING: …                                        # Swift side (category extension), .error
```

- **Live domain** (read-write or read-only): set when a *successful*
  `repo.poll` or working-set rebase lists no snapshots of the source. A
  failed listing (network, DNS) never sets it. A live read-write mount keeps
  committing: its next snapshot recreates the source from the mount's tree,
  and the state clears (decision 2026-11-05, design Q8). **That works only
  until maintenance collects the source's contents** (E2): then a commit
  fails on missing content, a successful listing confirms the source has no
  snapshots, and commits are **blocked**: logged once, `commit.blocked` sent
  to Swift, no further attempts (manual Snapshot Now returns
  `backing-gone`). The app shows "Source's contents removed from the
  repository". The block lifts when the source has snapshots again. A
  missing-content commit failure while the source still has snapshots, or
  with a failed listing, is not blocked.

  ```
  [session] commits blocked: source "<source>" has no snapshots and its contents were removed from the repository; N unsaved items stay local only: …
  [session] commits unblocked: source "<source>" has snapshots again
  COMMITS BLOCKED: <source>: …          # Swift side, .error
  ```

  State: store meta `commitsBlocked` (Go), and the App Group defaults key
  `commitsBlocked` (domain IDs; the extension writes it, the app reads it).
- **Pinned domain**: checked on every `repo.open` of an already-hydrated
  store (`checkPinnedBacking`); the open still succeeds, since the content
  stays readable until maintenance collects it.
- The state lives in the store's meta bucket (`backingMissing`, the UTC time
  it was first seen), so the extension's frequent relaunches don't repeat it:
  `go run ./cmd/kvdump -store … -meta`.
- When the content itself has been collected, reads fail with
  `content gone from the repository: item=…` (`kfp_read` −6, or
  `content.ensure` → `backing-gone`), mapped to `.cannotSynchronize` instead
  of the retryable `.serverUnreachable`. A first open with nothing to hydrate
  from returns `backing-gone` too. A process whose index still lists the
  collected content fails on the pack instead (`BLOB not found`): it logs
  `<op>: item=…: pack blob missing, refreshing the index and retrying`,
  refreshes, and retries once. Contents that maintenance only moved to a new
  pack read fine on the retry; collected ones then fail as gone.
  Live in the VM (2026-11-05): fileproviderd made one fetch attempt per read
  and didn't retry in the next 2–3 minutes. A POSIX reader (`cat`) sees
  `Operation timed out` (ETIMEDOUT) either way; Finder wasn't checked.
- **In the app**: the picker lists these domains under **Unavailable**, with
  the reason and a **Remove** button. It re-lists whenever the app comes to
  the front, and marks a domain only after `repo.sources` (and, for pinned
  domains, `snapshot.list`) succeeded. Remove skips the Loss Check for a
  pinned or read-only domain (nothing local to lose) and runs it for a
  read-write one. This replaces the old manual kvdump → kopia CLI →
  `--remove-domain-id` steps.

```sh
/usr/bin/log show --last 1d --info --predicate 'subsystem == "org.liqui.kopiabrowser"' \
  | grep -E 'backing (missing|restored)|BACKING MISSING|content gone|pack blob missing'
```

### System FileProvider machinery

```sh
# what fileproviderd itself is doing (very verbose)
log stream --predicate 'subsystem BEGINSWITH "com.apple.FileProvider"'

# domain and item state as the system sees it
fileproviderctl dump [-l] [<domain>]
fileproviderctl evaluate <item>                 # Finder actions and decorations on an item
```

`fileproviderctl` (macOS 27) has no `materialize` or `enumerate` command
(checked 2026-11-12; run it bare for the list). To download a tree use
`materialize` below.

`fileproviderctl` is preinstalled on macOS. `dump` output is the first stop
when Finder shows stale state: it prints per-domain sync anchors, pending
items, and error queues.

### Downloading a whole tree before a container uses it (prompts/089)

A Linux container reading the mount over virtiofs cannot trigger
materialization: dataless files fail inside it. Download the tree first:

```sh
cd gokopiafp && go build -o ~/bin/materialize ./cmd/materialize
materialize -n ~/Library/CloudStorage/KopiaBrowser-<name>/<dir>   # count only, reads nothing
materialize ~/Library/CloudStorage/KopiaBrowser-<name>/<dir>      # read every dataless file to EOF
```

It skips files that are already present (no `SF_DATALESS` in `st_flags`), so
a rerun is cheap and is the check before starting the container: it should
report `dataless 0`. `-j N` sets concurrent reads (default 32; fileproviderd
fetches 8 at a time). Exit 1 on any failure or file still dataless after its
read. It walks the whole tree with readdir, so every directory under the
path gets enumerated: point it at the subtree the container needs, not the
domain root.

### Hard links inside the mount (prompts/116)

A new hard link to a file that is already in a snapshot never reaches the
store. fileproviderd sends no `createItem` for the new name, so the snapshot
has the first name only. A link to a file with unsaved changes, or one from
outside the mount, is split into two files and stored, so it is safe. Nothing in the mount shows it until the files are evicted, or the
snapshot is restored. The usual cause is `git clone` from a local path on
the same volume, which hard-links `.git/objects`. Also `cp -l`, `ln`, and
tools that hard-link caches. `~/Library/CloudStorage` is on the Data volume,
like the home folder, so a link from outside the mount is possible too.

Inside a read-write mount:

```sh
git clone --no-hardlinks /path/to/repo dir    # copies the objects
git clone file:///path/to/repo dir            # a URL never hard-links either
```

To stop `git clone` hard-linking on this Mac at all, including relative paths
(every local clone then copies):

```sh
git config --global url."file:///".insteadOf "/"
```

`git worktree add` and `jj workspace add` make no clone, and `jj git clone`
makes no links. All four were checked on a mount (prompts/116): the trees were
complete in the next snapshot.

Find affected trees. `linkaudit` lists files with more than one link. It
uses lstat only and does not list dataless directories, so it does not
materialize anything, but still give it a subtree, not the whole mount:

```sh
cd gokopiafp
go run ./cmd/linkaudit ~/Library/CloudStorage/KopiaBrowser-<name>/some/subtree   # exit 1 = found some
```

The SDK says eviction of a file with several links fails with
`NSPOSIXErrorDomain` `EMLINK` (in iCloud Drive Finder said "link count too
high"). Finder's Remove Download on a directory skips such a file and reports
success. Unmounting deletes the names that were never stored, with no warning,
so run `linkaudit` on a tree first. "Evict Downloaded Files" logs each failure:

```sh
/usr/bin/log show --info --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser"' \
  | grep -E 'hardLinked=true|hard-linked item='
```

Repair, for a git clone: delete it and clone again with `--no-hardlinks`.
For other files, replace each name with its own copy (`cp -p f f.new && mv
f.new f`). The new inode is a new file to fileproviderd. Verified live on 317
linked git objects (prompts/116): all stored, `git fsck` clean.

### Diagnosing Provider.appex process-relaunch churn (prompts/087)

If the extension feels sluggish under sustained reconciliation load even
though `Provider.appex`'s own CPU sample looks idle or fast, check whether
the *process itself* is being killed and cold-relaunched by `fileproviderd`
faster than expected — every relaunch pays full process-launch cost
(sandbox/container/keychain/XPC init) plus a cold `DomainSession.open`
(`Extension.session()`'s `cachedSession` starts `nil` again), which can look
like lock contention in a point-in-time `sample` without being one.

```sh
tools/diagnose.sh relaunches [window]   # default 2h
```

Prints the count of distinct `Provider` PIDs seen in the window, interval
stats (min/median/max, and how many intervals were under 2 minutes), and a
count of `fileproviderd`'s `extension request grace timer ran out` warning
in the same window (see the caveat the command prints about that specific
line's reproducibility — it has been observed to not reappear on a later
`log show` re-query of the same historical window; treat a `0` count as
inconclusive, and rely on the relaunch-PID interval stats instead).

**Found live, 2026-09-09** (`prompts/087`): `Provider.appex` was relaunched
on a modal ~85–105s cadence, continuously, for hours under sustained
`reconciliation_table` backlog-draining load — 85 distinct PIDs over a 4-hour
window, 66/84 intervals under 2 minutes. Ruled out KopiaBrowser's own
`pollTimer` (`Extension.swift`, fixed 15-minute interval) as the cause. A
`sample` of the extension taken *during* one of these ~90s windows can show
every enumerator/session-lock caller queued for the entire sample with no
holder ever observed — that's very likely an artifact of sampling squarely
inside a cold-restart window, not a persistent contention bug: a follow-up
`sample` taken later, when the process had been alive several minutes past
its last relaunch, showed no such pileup under comparably busy conditions.
Still open: what specifically triggers each relaunch (only one instance of
the grace-timer warning was ever captured directly, and it did not
reproduce on re-query).

**Direct, self-reported cold-start logging**
(`prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md`):
the technique above (scraping the *system's* unified log for `Provider` PID
appearances) is no longer the only signal — every `repo.open` now logs its
own cold-start line directly:

```
[session] cold start: graceful=true sinceLastShutdown=87.4s
[session] cold start: graceful=false (no prior graceful-close marker found — first open, or the previous session did not close cleanly)
```

`graceful=true` means the *previous* session against this same domain's
store reached `Session.close()` normally (a `--reload-domains`/Reload
Extension cycle, or a real `repo.close`) — `sinceLastShutdown` is then how
long the domain was actually down. `graceful=false` means either this is the
very first open ever for this store, or the previous session never reached
`close()` at all — a crash, not fileproviderd's normal recycling of an
idle-but-registered process. `grep 'cold start'` across a window directly
answers the question 087's PID-scraping technique could only infer:
```sh
log show --last 4h --predicate 'subsystem == "org.liqui.kopiabrowser"' --info | grep 'cold start'
```
A run of `graceful=false` cold starts with a *short* `sinceLastShutdown`
between them (once parsed) would be a direct, first-class signature of a
crash loop, distinct from the benign ~90s idle-recycling cadence 087
documents.

**Note on reading `graceful=true`**: it only means `Session.close()` ran
before the process went away. That covers *both* a deliberate reload
(`--reload-domains`/Reload Extension) *and* `fileproviderd` calling our
normal deactivation path on its own schedule (see the RunningBoard finding
below) — the two are indistinguishable from this signal alone. Only
`graceful=false` reliably means an actual unannounced death. Don't read a
string of `graceful=true` cold starts as "we caused all of these restarts."

**Root cause found live, 2026-09-14** (`prompts/087`): the ~60–120s
`Provider.appex` relaunch cadence is `com.apple.runningboard` —
macOS's system-wide ephemeral-process lifecycle manager (the same
subsystem used for iOS app suspension) — not a crash loop, a grace-timer
timeout, or anything in this codebase. Confirmed via two independent
`log show --predicate 'process == "fileproviderd" OR process == "Provider"'`
cross-checks against real relaunch moments on 2026-09-14 (07:22:55–07:23:10
and 07:24:50–07:25:30). Each relaunch is preceded directly by:

```
com.apple.runningboard: Hit the server for a process handle ...
    resolved to: [xpcservice<org.liqui.kopiabrowser.provider(...)>...]
com.apple.runningboard: Starting death monitoring for handle <private>
```

`fileproviderd` treats `Provider.appex` as an on-demand helper, not a
resident daemon: rather than holding one continuous connection across a
whole multi-hour reconciliation recovery, it asks RunningBoard for a fresh
process handle each time it has a new batch of backlogged work, and lets
RunningBoard reclaim the process in between batches. Corroborating
evidence from the same windows: dozens of `fileproviderd` `create-item`
"persist job" log lines (tagged
`why:materialization|itemChangedRemotely`) completing simultaneously with
`[duration 1min18s]` each — i.e. each relaunch lines up with a batch of
backlogged persist work being handed off and drained together, not with
any error condition.

Bottom line: this is normal (if aggressive) macOS process-lifecycle
management surfacing at high frequency because there is a lot of batched
backlog work to hand off, not a bug in `Extension.swift`, not the
grace-timer theory from the 2026-09-09 update, and not something
KopiaBrowser's own code controls or should try to prevent. It closes 087's
long-standing "what triggers each relaunch" question. The exact
batch-boundary policy RunningBoard/fileproviderd use (how much work
triggers a fresh handle request, how idle it lets a handle go before
reclaiming it) is still uncharacterized and not worth chasing further —
087 remains open only for its original enumeration-parallelism question,
which is a secondary concern now that the relaunch cadence itself is
understood and not a target for a fix.

## 3. Test repository

Live tests against a mounted domain belong in the VM (§10), on the guest's
copy of this repository; on the host, mounted domains are production.

Created by `tools/mkrepo.sh`; removed by `tools/rmrepo.sh`. Fixture contents,
snapshot history, and how tests consume it: `tools/README.md`.

```sh
tools/mkrepo.sh          # idempotent; builds kopia from the fork pinned in gokopiafp/go.mod
tools/rmrepo.sh          # full wipe (repo, config, cache, binary)

# everything lives under $TESTREPO; the CLI built from the pinned fork is included
export KOPIA_PASSWORD=test-password
K="$TESTREPO/bin/kopia --config-file=$TESTREPO/config"

$K snapshot list
$K diff <manifestID1> <manifestID2>
$K content stats
$K snapshot delete <manifestID>   # exercise thinning/.snapshots removal
cat $TESTREPO/snapshots.json      # manifest IDs, oldest→newest, for tests
```

### Driving the test repository: `tools/testsnap.sh`

kopia CLI wrappers for the host's P0 repo; nothing in it touches a mounted
domain. The live acceptances that used to be here (`accept`, `write-accept`
and their `fresh`/`refresh` helpers) quit the host app, killed its Provider
and replaced its domains and repository record; they run on the guest now
(`make vm-e2e`, §10).

```sh
tools/testsnap.sh list           # manifests: id, start time, root
tools/testsnap.sh add            # new manifest (identical content — fixture stays pristine)
tools/testsnap.sh delete-newest  # drop the most recent manifest
tools/testsnap.sh diff <a> <b>   # kopia diff
```

**Write path (P7).** Edits in the mounted domain flow createItem/modifyItem/
deleteItem → Go delta store → a debounced snapshot (30 s quiet, 5 min cap, plus
flush on session close). `make vm-e2e`'s write-accept exercises all three and
asserts the new snapshot's `kopia diff`. Force a snapshot immediately from Finder:
right-click the domain → **Snapshot Now** (the app's disabled "Snapshot now"
button points here — it can't reach the extension's session cross-process).
Conflicts (an external snapshot advancing the source while local edits are
pending) emit `conflict.detected` to os_log and the stats log; the snapshot
still proceeds (last-writer-wins). `make vm-e2e` changes the guest's fixture
and restores it (`make vm-fixture`) on exit; `testsnap.sh add` changes the
host's — rerun `tools/mkrepo.sh` afterward to reset it
for the Go unit tests. (`make test-swift` doesn't: its committing tests use
private `test@kopiabrowser:/swifttest/…` sources and delete them.)

**Finder integration extras (followup phase).**
- **Remove Download** (right-click a downloaded file/folder → *Remove Download*):
  Finder's **built-in** eviction item handles this — it appears (with its native
  icon) once files are evictable, which the `contentPolicy = .downloadLazily`
  setting provides (see "Eviction safety" below). It evicts back to dataless
  placeholders and frees local disk without touching the repository. We do NOT
  ship a custom action for this: File Provider Info.plist actions cannot carry an
  icon and the native item is strictly better. Verify: open a file (materializes
  it, `du` grows), Remove Download, confirm `fileproviderctl dump` shows it
  non-materialized and `du` drops; re-opening re-fetches. NOTE: content policy is
  cached per item at enumeration time, so only files re-enumerated *after* the
  policy shipped are evictable — a file downloaded before it will not show the
  option until the domain re-enumerates it.
- **Pending / uploading badge** (P2): a file edited in the mount but not yet
  snapshotted shows Finder's "waiting to upload" badge (`isUploaded=false`)
  during the debounce window, and spins (`isUploading=true`) while the snapshot
  push runs; both clear when it completes. Driven by the store `dirty` flag and
  the `snapshot.started`/`snapshot.completed` events.
- **Eviction safety (data-loss guard).** Files declare `contentPolicy
  = .downloadLazily` so they are evictable — without it, eviction fails with
  `NSFileProviderErrorNonEvictable` (-2008). But an un-snapshotted (dirty) file
  reports `isUploaded=false`, which the OS reads to *exclude it from eviction*
  (`NSFileProviderItem.h`: "you must set the uploaded flag to false, in order
  for the item to be excluded from eviction"). So Remove Download / OS purge can
  never discard edits that aren't yet in a kopia snapshot. This invariant is
  pinned by tests on both sides: `gokopiafp/session/eviction_test.go`
  (`TestUnsnapshottedFileReportedDirty`, the Go dirty-reporting half) and
  `app/KopiaExtensionTests/EvictionSafetyTests.swift` (the Swift
  dirty→`isUploaded=false` mapping; `make test-swift`).
- **Evict Downloaded Files** (right-click a directory → *Evict Downloaded
  Files*, `org.liqui.kopiabrowser.action.EvictHierarchy`, prompts/076): unlike
  Remove Download above, this custom action bulk-evicts a directory whose
  descendants are only *partially* materialized — Remove Download's own
  aggregate gating refuses to offer itself at all unless every descendant is
  already fully materialized and clean, which a large mixed-state tree (e.g.
  a big source checkout where a user has only opened a handful of files)
  never satisfies. Mechanism: `hierarchy.evictable` (a new `gokopiafp` op)
  walks `Store.ChildrenOf` recursively in one call — no per-directory
  `dir.enumerate` round trip — and returns every descendant file split into
  `candidates` (clean, safe to attempt) and `skippedDirty` (excluded before
  ever calling `evictItem`, matching the eviction-safety invariant above).
  `Extension.swift`'s `performAction` case runs the actual `evictItem` calls
  on a dedicated queue (`evictionQueue`, not the shared request-handling
  `queue`) with bounded concurrency (8 in flight) and real `Progress`
  reporting, logging a summary line on completion:
  ```
  performAction EvictHierarchy done: evicted=<n> skippedDirty=<n> failed=<n>
  ```
  Applied directly to a plain file (not a directory), it degenerates to
  evicting just that one file. Tests: `gokopiafp/session/hierarchy_evict_test.go`
  (the recursive classification logic — clean/dirty/tombstoned/nested) and
  `app/KopiaExtensionTests/DomainSessionTests.swift`'s
  `testEvictableDescendantsAgainstFixture`/`testEvictableDescendantsUnknownItemThrowsNotFound`
  (the Swift↔Go round trip). No CLI equivalent yet — see
  [[089-cli-bulk-materialize-dematerialize-hierarchy]] for that separate,
  still-open request; this action's `hierarchy.evictable` op is designed to
  be reusable by it.

  **`evictItem` only frees the FileProvider-managed copy — it does not
  touch `gokopiafp`'s own separate prefetch cache** (`store/prefetch/`,
  prompts/018), which can independently hold a large resident copy of the
  same content (found live 2026-09-14: 33GB resident, barely shrank after
  a real bulk eviction, because nothing had ever wired the two together).
  Fixed the same day: after each root's `evictItem` calls complete,
  `Extension.swift` calls the new `prefetch.evict` op
  (`{itemIDs: [...]}`, the IDs that actually succeeded) to drop those
  entries from the prefetch cache too (`Cache.Evict`, logged as a
  `stats prefetch {"op":"evict-requested",...}` line, distinct from the
  LRU-driven `"evict"` Op the cache's own file-count cap produces).
  An item still being downloaded isn't dropped at once (prompts/179). That
  would delete the cache file under the download, whose final clone then
  failed and restarted from byte 0. Instead it logs `"evict-deferred"` and
  is dropped (`"evict-requested"`) when the download releases it. A new
  request for the item before then cancels the drop.
  Kopia's own local blob/content cache (`kopia/cache/`, ~11GB in the same
  live check) is a separate, out-of-scope concern — a repository-level
  read-through cache, not a per-item materialization concept, with no
  natural "this item was evicted" hook.

- **Audit Subtree** (right-click any item → *Audit Subtree*,
  `org.liqui.kopiabrowser.action.AuditSubtree`, prompts/151): read-only;
  writes `$CONTAINER/logs/audit-<ts>.json` with the extension's items and
  fileproviderd's materialized and pending sets for `fpaudit` (§4).

- **`add` never modifies fixture files** — kopia's "ignore identical
  snapshots" policy is off, so an identical-content snapshot still gets a
  fresh manifest. This keeps the deterministic P0 fixture intact for the Go
  unit tests. If a run leaves extra manifests, `delete-newest` until
  `count` is 3 (or rerun `mkrepo.sh`).
- **Manifest-cache gotcha:** a kopia repository handle caches the manifest set
  at open; externally-created snapshots are invisible until
  `Repository.Refresh`. The extension calls it before every manifest listing
  (`session.currentManifestIDs` / `snapshotFolders`), which is what makes
  polling see CLI-made snapshots. If you ever see the domain "stuck" on an old
  set, that refresh is the thing to check.
- **Propagation latency:** after a `refresh`, the system's working-set sync
  applies the delta within a few seconds (not instant). `accept` waits 30 s
  per phase to be safe.

## 4. Metadata store (bbolt)

Store design: `design.md` §5.1; implementation `gokopiafp/store/`. bbolt is
canonical and reads are lazy — nothing is hydrated wholesale at open, so the
store scales to millions of registered items. Buckets: `items` (itemID →
Record JSON), `children` (parentID␀name → itemID), `modified` (IDs of records
that change the base snapshot — the only bucket loaded at open), `meta`
(`baseManifest`, `syncAnchor`, `seq`). A store directory holds `store.bbolt`
plus `delta/` with dirty content named `<itemID>.<generation>`, and
`prefetch/prefetch.bbolt`. Path: `$CONTAINER/domains/<id>/store/store.bbolt`.

Inspector: `gokopiafp/cmd/kvdump` (read-only). It **can't read a live
domain's store**, and trying does no harm. The session's process holds
bbolt's exclusive file lock for the session's lifetime: KopiaWriter whenever
it's reachable (r/w, r/o and pinned domains alike), Provider.appex only for
the in-process read-only fallback (`design.md` §5 "Lock discipline").
kvdump waits 3 s for the shared lock, then exits 1 with
`kvdump: opening …/store.bbolt: timeout`. The live domain keeps serving
(122, guest macOS 27.2, 2026-11-09).

To look at a live store, clone it and read the clone:
`cp -c …/store/store.bbolt /tmp/s.bbolt && kvdump -store /tmp/s.bbolt …`.
`-c` uses clonefile(2), which is atomic ("expected to be atomic", its man
page). So the clone is the file as of one instant: at worst mid-commit,
and then bbolt opens the previous commit, because a half-written meta
page fails its checksum. This is the sound way to read a live store, for
people and for tools (`fpstate` uses it, below). The clone must be on
the same APFS volume (`/tmp` is), or `cp -c` silently falls back to a byte
copy. Don't use a plain `cp`: it reads the meta pages first and the data
after, so a copy that spans two or more commits can pair the older meta
with data pages a later commit has reused, and nothing detects that.
(Under write load, 405 plain copies and 406 clones all passed
`tx.Check`; 122.) Never add a tool that opens
`store.bbolt` without `bolt.Options.Timeout`: against a live store it
blocks forever.

```sh
cd gokopiafp   # GOMODCACHE=/Users/rjkroege/.go-mod for all go commands

# dump everything as JSON lines (jq-friendly)
go run ./cmd/kvdump -store "$CONTAINER/domains/<id>/store/store.bbolt"

# single item, live children of a directory, or the meta bucket
go run ./cmd/kvdump -store … -item <itemID>
go run ./cmd/kvdump -store … -children <itemID>
go run ./cmd/kvdump -store … -meta
```

**All four states at once: `gokopiafp/cmd/fpstate <domain-id|display-name>`**
(`prompts/145`, read-only, host-safe). It clones the domain's fileproviderd
database (`fpdb`: located by xattr, `cp -c` of `db-wal` then `db`), clones
`store.bbolt` as above, and walks the mount with dataless materialization
off (`gokopiafp/fswalk`: no `find`, no `ls`, never descends into a dataless
directory). It prints the backlog headline (`prompts/080` W7.1 buckets), a
four-way consistency report (store / FP_snapshot / FS_snapshot / disk,
counts plus up to 10 paths each) and the materialization census. It's the
only detector of a stale content version on disk (080 E14(a)). `-headline`
reads the database only, `-json` for scripts, `-capture build/fpstate/<label>`
replays an 080 capture. Exit 4 means a check or the census found a
difference. How to read it: `prompts/skills-reconciliation-monitoring.md`.
The checks themselves live in `gokopiafp/fpcheck` (`Consistency`, and
`Index`, the one join of store and fileproviderd tables), shared with
`fpaudit` below.

**A scenario against a table written beforehand: `tools/fp120-scenario.sh`
+ `gokopiafp/cmd/fpaudit`** (`prompts/151`, 120 sub-prompt Z). The script
runs on the machine with the mount, in one fresh directory
`T=<mount>/fp120-<date>`: `run` makes the known state (files of 0 B to
20 MiB, directories, a symlink, a `.nib` package, a tag, a syncing xattr,
`chmod 755`, `touch -m`, `SetFile -d`, rename, reparent, swap, deletes,
overwrite, append, an edit during a Snapshot Now upload, eviction, and the
known-lossy controls: a hard link, `chgrp`, a non-syncing xattr);
`collect` runs Snapshot Now and Audit Subtree through the app's hooks,
`kopia ls -l -r` of `T` in the newest snapshot (with `TZ=UTC`),
`fileproviderctl dump` and `check -a T`, then `fpaudit`. Its default mount
is the guest's KopiaTest; **any other mount needs `--go-ahead`, which
only the user gives**: on the host every mount commits into a real lineage
(debugexercise is production `/a`). The expected final state is
`tools/fp120-expected.tsv` (columns in its header; `limits` names the
fields that are known to differ and why: `design.md` Q5, filed bugs).

```sh
# guest (runbook §10): copy the script, table and binary, then run there
(cd gokopiafp && go build -o ../build/vm/fpaudit ./cmd/fpaudit)
scp build/vm/fpaudit goldenmac.local:Deploy/bin/
scp tools/fp120-scenario.sh tools/fp120-expected.tsv goldenmac.local:Deploy/
ssh goldenmac.local '~/Deploy/fp120-scenario.sh all'     # → /tmp/fp120/<name>/

# fpaudit alone (read-only; clones like fpstate)
fpaudit -expected expected.tsv -subtree fp120-<date> [-audit audit.json] \
    [-kopia-ls kopia-ls.txt -kopia-links kopia-links.tsv] [-json] [-all] <domain-id|display-name>
```

fpaudit joins eight legs by path under the subtree: `expected` (the
table), `store` (the store clone, as `session.ItemFromRecord`), `audit`
(the extension's `makeItem` of every item), `enum` (fileproviderd's
materialized and pending sets, from the same report), `fp`
(`FP_snapshot`), `fs` (`FS_snapshot`), `disk` (lstat, xattrs, link
targets; dataless-safe) and `kopia`. Per path and field (exists, type,
size, owner bits, mtime, btime and gid where the table names them,
xattrs, tag, symlink, materialized, version, uploaded, pending, error) it
prints `agree`, `known-limit (<reason>)` or `MISMATCH`, only the
non-agreeing rows unless `-all`, then fpstate's four-way report for the
whole domain and every pending item. A path no leg should have (a deleted
one) or one the table doesn't list is a MISMATCH on `exists`. Directory
versions are a built-in known limit (fpstate's `dir-version`, information
only: a directory is enumerated, never fetched). A package's version is
the exception: a package is fetched, so a stale `pkg:<gen>` is a MISMATCH
here and a `content-version` finding in fpstate (prompts/164 decision 12,
157). A package's descendants are not compared (fpstate skips them too).
fileproviderd's materialized and pending set items carry no item version
and report `isUploaded` false for every item (macOS 27.2), so the `enum`
leg compares only membership and errors. A run: prompts/151 "Guest dry
run". Exit 4 on any MISMATCH, failed
fpstate check or pending item.

**Audit Subtree** (`org.liqui.kopiabrowser.action.AuditSubtree`, any item
in Finder): writes `$CONTAINER/logs/audit-<UTC time>.json` from inside the
extension: every registered item under the selection (`debug.subtree`, a
read-only `Store.ChildrenOf` walk, no faulting in) as `makeItem` builds
it, plus `NSFileProviderManager.enumeratorForMaterializedItems` and
`enumeratorForPendingItems` (pending must be empty at quiescence). It logs
`performAction AuditSubtree done: <path>`. From a shell, through the
extension's own service in a fresh app process (`open -n` after quitting
the app), with the result in the app log and, in Debug, in
`/tmp/kopiabrowser-testrepo/<hook>-result.txt`:

```sh
open -n KopiaBrowser.app --args --audit-subtree <path in a mount>   # or <domain-id>:<item-id>
open -n KopiaBrowser.app --args --snapshot-now <path in a mount>    # Snapshot Now, same route
```

- Record fields of note: `dirty` (content modified, in `delta/`),
  `tombstone` (masks a deleted/renamed-away base entry), `base` (the kopia
  DirEntry JSON, placeholder-compatible), `gen` (content generation),
  `enumeratedAt` (directories only — the Base ObjectID this directory's
  children were last fully registered at; `prompts/005-dir-enumerate-cache.md`).
  When `enumeratedAt` equals the ObjectID inside `base`, `dir.enumerate`
  serves that directory entirely from `children`/`items` and skips a live
  repo `ReadDir` — the mechanism that keeps a reconciliation replay of an
  already-known tree from re-paying one round trip per directory. Empty
  means "never fully listed"; safe default, just costs one real `ReadDir` on
  the next enumeration.
- Crash recovery: content in `delta/` newer than the KV state is re-marked
  dirty by the reconcile pass on open (`design.md` §5.1); a `reconcile` event
  appears in the stats log when this happens. `delta/` files whose itemID the
  store doesn't know are left in place (`result:"orphan"`) for manual recovery.
  A leftover file whose record is already clean at that generation — a snapshot
  completed but a crash preceded the (unlocked) unlink — is dropped
  (`result:"cleanup"`) rather than resurrected as a dirty edit.

## 4.1. Content/path index (`declutter`, formerly `kopia-paths`)

Extracted to its own repo, `~/tools/kopiadeclutter`
(`prompts/055-extract-kopia-paths-standalone-repo.md`), 2026-08-21 — a
standalone tool with no wiring into this extension or the FFI surface, so
it had no real reason to keep living in this monorepo. See that repo's own
`prompts/runbook.md` §2 for the current command surface (binary renamed
`declutter`) and `prompts/056-remove-kopia-paths-from-kopiabrowser-history.md`
for the history-cleanup that removed its code and original design docs
(`prompts/028`–`042`) from this repo.

## 5. Statistics log

Implementation `gokopiafp/stats/`. Each event is a strongly-typed Go struct
(one type per kind: `SnapshotEvent`, `StoreEvent`, `ReconcileEvent`,
`PollEvent`, `RebaseEvent`, `FetchEvent`, `ConflictEvent`, `PrefetchEvent`,
`OpEvent`).

When logging is enabled (§2 — on by default in debug builds), each event is
written to the standard Go logger as a **pretty-printed JSON block**, preceded
by a `stats <kind>` header line, into the shared extension log. There is **no
separate `events.ndjson` and no size rotation** — the OS/logging layer owns the
file's lifetime. A single event looks like:

```
2026/07/26 12:00:01 stats snapshot
{
  "trigger": "manual",
  "manifest": "…",
  "duration_ms": 42,
  "files_reused": 10,
  "files_hashed": 1,
  "clean_opens": 0,
  "skipped": 0
}
```

Current kinds and fields:

| kind | fields |
|------|--------|
| `snapshot` | `trigger`, `manifest`, `duration_ms`, `files_hashed`, `files_reused`, `clean_opens` (must stay 0), `skipped` (items created/renamed mid-upload, left dirty for the next snapshot), or `err` |
| `store` | `op:"drain"`, `batch` (ops per bbolt txn), `err` |
| `reconcile` | `result:"remarked-dirty"\|"orphan"\|"cleanup"`, `item`/`content` |
| `fetch` | `item`, `offset`, `bytes`, `ranged`, `ms`, `err` — one per `kfp_read` |
| `poll` | `count`, `added`, `removed`, `ms`, `time`, `base`, `latest` — one per manifest poll; `base`/`latest` are the store's tracked base manifest and the newest manifest currently visible for the source, for `cmd/actionaudit` (§9) to pair consecutive polls into windows |
| `conflict` | `manifest`, `trigger` — external snapshot advanced the source while local edits were pending (LWW) |
| `backing` | `what:"source"\|"pinned"`, `source`, `manifest`, `missing` — the domain's backing content left (or came back to) the repository; once per transition (prompts/075, §2 "Backing content gone") |
| `rebase` | `prevManifest`, `manifest`, `updated`, `added`, `removed`, `conflicts` — mutable top fast-forwarded onto another client's snapshot on refresh (design Q3); recorded on every successful rebase, not just ones with a nonzero diff |
| `prefetch` | `item`, `op:"hit"\|"new"\|"extend"\|"invalidate"\|"evict"\|"reconcile-reset"`, `region_start`/`region_end`, `fetched_bytes`, `ms`, `err` — one per `content.ensure` call (`gokopiafp/prefetch/`, `prompts/018-prefetch-cache.md`) |
| `op` | `op:"item.get"\|"dir.enumerate"`, `source:"cache"\|"repo"` (`dir.enumerate` only) — one per dispatched call; `prompts/005-dir-enumerate-cache.md` Step 0/4. Count `dir.enumerate`/`repo` vs `dir.enumerate`/`cache` lines during a reconciliation replay to confirm the index is actually being hit; compare total `item.get` vs `dir.enumerate` volume to see which op dominates a given storm (Step 0's decision gate) |
| `dispatch` | `op`, `count`, `min_ms`/`p50_ms`/`p99_ms`/`max_ms` — request inter-arrival cadence for one op kind, summarized every 500 dispatches into `Manager.Call` (`prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md`). fileproviderd's own pacing/throttling is otherwise invisible to us except as this cadence: a floor that stays flat regardless of how fast the op answers is the signature of external pacing, not our own code |
| `lock` | `count`, `min_us`/`p50_us`/`p99_us`/`max_us` — how long callers waited to acquire `store.Store.mu` on the `Get`/`ChildrenOf` hot paths, summarized every 2000 acquisitions (`prompts/090`, closing `prompts/006-item-get-dominates-storm-call-volume`'s long-open "profile store.Store.mu contention" task). Sub-millisecond `p99`/`max` even under a real storm rules out our own locking as the bottleneck |

**Per-kind aggregation is not in production.** The `stats.get` FFI op is a
placeholder that returns no aggregates: the app-UI summary it will feed (design
§9.1) is unbuilt and will be reworked when that UI lands. Until then the folding
logic lives in the test-only package `gokopiafp/stats/statstest` (imported only
from `_test.go`, never linked into the shipped extension), where tests capture a
recorder's events (`Recorder.CaptureForTest` / `Captured`) and assert on counts
and short-circuit sums.

`tools/statsview.sh` parses those JSON blocks out of the extension log
(injecting `kind` and the log timestamp as `logtime`), so it now takes the
**log file**, not an ndjson file:

```sh
tools/statsview.sh <extension.log>            # event counts by kind
tools/statsview.sh <extension.log> snapshots  # per-snapshot hash/reuse/latency
tools/statsview.sh <extension.log> fetches    # ranged-vs-whole read mix
tools/statsview.sh <extension.log> reconciles
tools/statsview.sh <extension.log> polls
tools/statsview.sh <extension.log> conflicts
tools/statsview.sh <extension.log> prefetch     # content.ensure hit/new/extend/evict mix
tools/statsview.sh <extension.log> opcalls      # item.get vs dir.enumerate, repo-vs-cache split
tools/statsview.sh <extension.log> dispatch     # request inter-arrival cadence per op (prompts/090)
tools/statsview.sh <extension.log> lock         # store.Store.mu wait times (prompts/090)
```

**Live dashboard: `gokopiafp/cmd/backlogserver`.** A standalone Go binary
that tails the extension log and serves a live-updating HTML view of
everything `tools/statsview.sh` reads offline — op call volume, dispatch/
lock percentiles, cold-start/relaunch events (`prompts/090`) — plus
`fileproviderd`'s own backlog (`prompts/080` W7 buckets, `prompts/145`)
from a clone of each domain's database, and live CPU% for both `fileproviderd` and the
extension itself. Written specifically to replace the one-off workflow
`prompts/restart.md` documents (a hand-maintained HTML file with a
`SAMPLES` array, updated by a recurring Claude-driven cron job shelling out
to `sqlite3` and republishing to a claude.ai Artifact) with an actual
reusable tool. Every chart carries a terse **Source:** line (fileproviderd
itself, vs. our own extension, vs. this tool's own OS-level sampling) —
this project's data keeps landing on one side or the other of exactly that
question (`prompts/006`, `prompts/084`), so the dashboard says which side
for every number instead of leaving it to be re-derived by hand each time.

**CPU chart, and how it's collected.** `cpustats.go` samples both
processes' CPU% using the same technique `~/tools/_builds/mactop` uses
(confirmed by reading its `internal/app/processes.go`, not guessed): cgo
bindings straight to `libproc`/Mach — `sysctl(CTL_KERN, KERN_PROC,
KERN_PROC_ALL)` to find a PID by its `kinfo_proc` command name, then
`proc_pidinfo(pid, PROC_PIDTASKINFO, …)` for cumulative user+system CPU
time, converted via `mach_timebase_info` and diffed against the previous
sample. **No subprocess is ever exec'd** — not `ps`, not `top`, not
`powermetrics` (the initial guess going in; wrong — mactop doesn't shell
out for this at all). Re-resolves each target's PID every sample, so a
relaunch (`prompts/087`) is picked up automatically rather than silently
sampling a dead PID forever.

**Restart annotations, and what "graceful" actually means.** Every chart
draws a vertical marker at each cold-start event from the same feed the
"Cold starts / relaunches" card lists: dashed and `--good`-colored for
`graceful=true`, solid and `--critical`-colored for `graceful=false`.
**`graceful=true` does not mean *we* restarted it** — it only means
`Session.close()` ran before the process went away, which happens
identically whether the trigger was a deliberate redeploy
(`--reload-domains`) or fileproviderd calling our normal deactivation API
on its own schedule (an idle timeout, a defensive cycle under load —
whatever `prompts/087`'s still-open "what triggers each relaunch" question
turns out to be). The two are indistinguishable from this signal alone.
Confirmed live, 2026-09-14: a run of 7 consecutive restarts, all
`graceful=true`, at irregular 7.5–120s intervals, none of them a deploy —
each one immediately followed by the store's startup orphan-reconcile scan
and a large backlogged-write drain (batches over 1000), consistent with
fileproviderd cycling the extension under the sustained load of an
ongoing stream-reset recovery, not anything KopiaBrowser's own code
requested. `graceful=false` (no `Session.close()` at all) is the only
signal here that actually means "this really was an unannounced death."

**The reconciliation card's paired mini-chart.** fileproviderd's own
backlog bucket counts (up to 10⁵–10⁶ items) and the request rate actually
reaching the extension (10⁰–10³/min) are different scales entirely — the
dataviz "one axis" rule (never a dual-axis chart) means they're two
separate charts stacked in the same card, sharing the same time window, not
one chart with two y-axes. Compare their *shapes* over time, not the raw
numbers.

```sh
cd gokopiafp
go run ./cmd/backlogserver                      # tails the default App Group
                                                  # log, serves http://localhost:8090,
                                                  # charts every mounted domain's
                                                  # backlog, summed (see below)

go run ./cmd/backlogserver -domain bins         # one domain (id or display name)

go run ./cmd/backlogserver \
    -reconciliation-db /path/to/a/copy/db        # chart this file instead (cloned,
                                                  # unchecked: the card shows a banner)

go run ./cmd/backlogserver -reconciliation-db=off   # disable that chart entirely

go run ./cmd/backlogserver -addr localhost:9000 -cap 50000   # custom port / retention
```

**Which database, and how it's read (`prompts/145`).** Every
`-reconciliation-interval` (60 s), for each mounted KopiaBrowser domain
(found by the xattr `com.apple.file-provider-domain-id` on its
`~/Library/CloudStorage` folder), `fpdb.Locate` picks the one instance
directory under `~/Library/Application Support/FileProvider/` that carries
the same xattr: exactly one, or the sample fails with an error naming the
candidates. `fpdb.Clone` copies `db-wal` then `db` (`cp -c`) into a
temporary directory, checks the copy with `PRAGMA quick_check` and retries;
the buckets are computed on the copy, which is then deleted. fileproviderd's
own files are never opened (a WAL reader writes `-shm` next to them). This
replaced the "newest WAL" guess, which on 2026-09-14 (macOS 26.6.2) picked
a stale database and showed a settled-looking count while the live domain
was mid stream reset. The series are 080 W7.1's buckets (local → extension
in four parts, extension → disk, unclassified, plus our own uncommitted
items and retrying throttle rows), not raw `is_pending`. For one domain's
detail, and the four-way consistency report, run
`go run ./cmd/fpstate <domain>`.

Read-only against the log (never writes to it) and against the two watched
processes (`proc_pidinfo` is a read-only query); in-memory only (a restart
starts the picture over — it's a live-progress monitor, not a system of
record, and it deliberately tails from the current end rather than
backfilling the whole multi-GB log on startup). `/api/summary`,
`/api/events?kind=<kind>` (kinds include `op`, `dispatch`, `lock`, `cpu`,
and every existing stats kind — `snapshot`/`fetch`/`poll`/`rebase`/
`prefetch`/`reconcile`/`store`), `/api/coldstarts`, `/api/reconciliation`
back the dashboard and are equally useful with a bare `curl` for a quick
check without opening a browser.

**Verifying partial fetch (Q6 / P5 acceptance).** Reading a prefix of a large
asset must fetch only aligned chunks, never the whole file (logging must be on):

```sh
head -c 65536 ~/Library/CloudStorage/KopiaBrowser-<name>/media/bigasset.bin >/dev/null
tools/statsview.sh "$CONTAINER/logs/extension-stderr.log" fetches
# expect several small ranged reads summing to ~64 KiB — NOT a 64 MiB read
```

(macOS materializes and caches blocks, so a range only shows up in the log the
first time it is read; evict via Finder or re-add the domain to re-observe.)

## 6. Domain reset / recovery

```sh
# 1. remove the domain in the app UI (or:)
open app/build/Debug/KopiaBrowser.app --args --remove-domain-id <domain-id>

# 2. wipe extension state for that domain
rm -rf "$CONTAINER/domains/<domain-id>"

# 3. re-add the domain in the app; first enumeration re-faults from the repo
```

Adding a domain without the UI (prompts/125):

```sh
open -n KopiaBrowser.app --args --add-domain <name> <source> \
    [--read-only] [--manifest <manifest-id>] [--subpath <path>]
```

`--manifest` pins it ("Restore from…") and implies `--read-only`. It takes
the manifest ID (`kopia snapshot list --manifest-id`, the `manifest:` field),
not the root object ID (`k…`) that `snapshot list` prints first. A wrong ID
registers the domain but it never mounts (`repo.open … snapshot not found`).
Quit the running app first or the hook may not run. Overlap is refused only
between r/w domains; the status line isn't logged, so check the saved
domain list for a refusal.

- Resetting **never** touches the kopia repository; all local state is
  reconstructable from it except un-snapshotted dirty deltas — check
  `kvdump -meta` / `delta/` for dirty items **before** wiping.
- If Finder shows a ghost domain: `killall Finder` after domain removal;
  stubborn cases: `fileproviderctl dump` to confirm the domain is really gone.
- **`fileproviderctl domain remove <domain-id>` does not exist** on macOS 26
  (`fileproviderctl help` lists no `domain` subcommand) — use the app's own
  `--remove-domain-id` scripting hook (`KopiaBrowserApp.applyScriptingHooks`)
  instead. It constructs the domain client-side and calls
  `NSFileProviderManager.remove` directly by identifier, rather than going
  through `getDomainsWithCompletionHandler` (which does not reliably list a
  domain fileproviderd registered speculatively rather than via `.add()` —
  see `prompts/004-stray-ghost-domain.md` and the `KopiaBrowser-Ghost`
  incident it describes). Find `<domain-id>` for a broken/orphaned domain via
  `fileproviderctl dump | grep -A2 "^domain:"` under the
  `org.liqui.kopiabrowser.provider` section — identifiers there are
  obfuscated (`X{N}Y` = first/last char shown, `N` hidden chars between), so
  cross-reference against `log show --predicate 'subsystem ==
  "org.liqui.kopiabrowser"'` for the real identifier in a nearby "no
  DomainConfig for domain …" or "extension init for domain …" line.

## 7. Building the FFI archive & smoke test

```sh
make libkopiafp   # build/libkopiafp.a + build/libkopiafp.h (darwin/arm64, c-archive)
make smoke        # builds tools/ffismoke (Swift) and drives the C ABI against the test repo
make test         # go test ./... across gokopiafp
make test-swift   # xcodebuild test: KopiaExtension unit tests (Item logic)
make clean
```

- The C ABI is 4 symbols (`kfp_call`, `kfp_read`, `kfp_free`,
  `kfp_set_event_callback`); ops and shapes: `design.md` §3-Q2, implementation
  `gokopiafp/session/` (unit-tested there), cgo shim `gokopiafp/ffi/ffi.go`
  (symbol semantics documented in its package comment). `content.ensure`
  (`prompts/018-prefetch-cache.md`) is the newest `kfp_call` op — the sparse-region
  cache added zero new C symbols, per design.md §3-Q2's "growth adds ops, not
  symbols" ABI stance.
- `kfp_call` error envelope: `{"error":{"code":…,"message":…}}` with codes
  `invalid-request`, `unknown-op`, `bad-handle`, `not-found`, `read-only`,
  `unimplemented`, `op-failed`, `backing-gone` (prompts/075), `not-empty`,
  `already-exists`, `refused` (prompts/153). `kfp_read`
  negative returns: -1 internal, -2 bad handle, -3 unknown item, -4 not a
  file, -5 I/O, -6 content gone from the repository. `not-found` and -3 mean
  only "no such record": a store closed under a request is `op-failed` / -5
  (prompts/152). `bad-handle` / -2 (the session was closed under the request) is
  `.serverUnreachable` in Swift, and the Provider drops that cached session
  (prompts/167).
- `repo.poll` and `changes.since` return `unimplemented` until P6.
- Linking the archive needs `-framework CoreFoundation -framework Security
  -lresolv` (see the `smoke` Makefile target for the working recipe).
- **`make app` succeeding does not guarantee fileproviderd runs the binary
  you just built.** ExtensionKit resolves `Provider.appex` via
  LaunchServices' registered path for `org.liqui.kopiabrowser`, not
  "whichever instance most recently called `NSFileProviderManager.add`".
  If a rebuilt fix doesn't seem to take effect, check
  `ps aux | grep Provider.appex` for the actual running binary's path — if
  it isn't `<repo>/app/build/Debug/...`, a stale copy is registered
  (confirmed live 2026-08-30: a two-day-old
  `~/Library/Developer/Xcode/DerivedData/KopiaBrowser-.../Build/Products/Debug/...`
  copy kept running after a successful `make app`, alongside a leftover
  scratchpad test build from an earlier session — `lsregister -dump | grep
  -A2 "path:.*KopiaBrowser.app"` showed all three). Fix:
  ```sh
  LSREGISTER=/System/Library/Frameworks/CoreServices.framework/Versions/Current/Frameworks/LaunchServices.framework/Versions/Current/Support/lsregister
  $LSREGISTER -u <stale-path>/KopiaBrowser.app   # once per stale copy
  $LSREGISTER -f -R -trusted app/build/Debug/KopiaBrowser.app
  ```
  then remove and re-add any live domain so its extension re-resolves.
  Confirm with `strings <running Provider.appex path>/.../KopiaExtension
  | grep <a symbol only in your fix>` before trusting a rebuild-and-retest
  cycle — see [[065-fetchcontents-feature-not-supported-cluster]] for the
  full incident.

### 7.1 Moving the kopia fork pin

kopia is the fork `github.com/rjkroege/kopia` (branch `main`, clone at
`~/tools/_builds/kopia`), used as an ordinary Go module: `gokopiafp/go.mod`
has `replace github.com/kopia/kopia => github.com/rjkroege/kopia <pseudo-version>`
(prompts/112). There is no vendored copy in this repo. Kopia changes land in
the fork, after discussing them with the user (design.md Q12); this repo only
moves the pin, once the change is pushed to the fork's `main`.

```sh
cd gokopiafp
go mod edit -replace=github.com/kopia/kopia=github.com/rjkroege/kopia@main
go mod tidy          # resolves @main to a pseudo-version naming the fork commit
go build ./... && go test ./...
```

- To pin a specific fork commit instead of `main`, use `@<commit>` in the
  `go mod edit`. Put the picked commit (the pseudo-version's last 12 hex
  digits) in the commit message.
- Every type in `gokopiafp` that implements `fs.Entry` must follow kopia's
  interface; when the fork adds a method, `go build` names each type.
- `build/libkopiafp.a` depends on every non-test, non-doc file under
  `gokopiafp/` (Makefile `GO_SRCS`), go.mod/go.sum included, so a moved pin
  rebuilds it. Rebuilding the app under a live Provider is still governed by
  `quit-app` (see the kopiabrowser-deployment skill).
- `tools/mkrepo.sh` builds the test CLI from the same pinned module (inside its
  module-cache directory), so after moving the pin run
  `tools/rmrepo.sh && tools/mkrepo.sh` to rebuild the test repo with it.

## 8. Pointing the tool at your own repository (any backend, incl. Storj)

The extension is sandboxed and can only read the App Group container, so the
tool works by **importing** a kopia config you created with the CLI — copying
it into the container and redirecting its cache there. Backend details
(filesystem, Storj, S3, B2, …) live in the config, so nothing else changes.

1. **Create/connect the repo with the kopia CLI** (this writes a config file):
   ```sh
   # example: Storj — see kopia docs for the exact backend flags
   kopia --config-file=/path/to/myrepo.config repository create storj \
       --bucket=… --access-key=… --secret-access-key=… --endpoint=…
   kopia --config-file=/path/to/myrepo.config snapshot create /some/source
   ```
   Note the **source** it prints (`user@host:/path`) and the **password**.

2. **Import it into KopiaBrowser** — pick one:

   - **Paste a connection token (simplest — carries storage + password):**
     ```sh
     kopia --config-file=/path/to/myrepo.config repository status -st
     ```
     Copy the printed `--token …` string (everything after `--token`). In the
     app, use the *"Paste a kopia connection token"* section → paste the token,
     enter the source, a display name → *Import token & Add Domain*. The token
     base64url-encodes the storage config **and** the password, so no separate
     password entry is needed. **The token is a secret** (the password is
     trivially decodable from it): the app never logs or persists the raw token
     — it decodes it in memory, writes only the derived storage config, hands
     the password to the credential store, and clears the field. For the same
     reason there is deliberately **no CLI flag** for the token (process args
     show up in `ps`); paste it in the UI only.

   - **Point at the config file:** the *"Use an existing kopia config"* section
     → choose the config file, enter the source, a display name, and the
     password → *Import & Add Domain*.

   - **Scripted (config descriptor):** write a descriptor and launch with it:
     ```sh
     cat > /tmp/import.json <<EOF
     {"configPath":"/path/to/myrepo.config",
      "source":"user@host:/path",
      "password":"…",
      "name":"MyRepo",
      "readOnly":false}
     EOF
     open app/build/Debug/KopiaBrowser.app --args --import-descriptor /tmp/import.json
     ```

3. **Enable the extension** the first time (runbook §0), then find
   **KopiaBrowser-MyRepo** in Finder.

**Connect progress & validation (followup P4).** On import, the app opens the
repository on a background thread *before* adding the domain — validating the
token/config/password and reachability, and warming the shared metadata cache
(the slow part on Storj/S3). The UI shows staged, indeterminate progress
(*Connecting… → Opening repository… → Loading snapshot index… → Ready*) with a
**Cancel** button; a bad password / missing repo / unreachable backend / missing
source snapshot fails fast with a message and the domain is *not* added. Driven
by the Go `repo.validate` op (`session/ops.go`), which emits `connect.stage`
events; the app receives them via its own `kfp_set_event_callback`. Go-level
coverage: `session/validate_test.go` (stage ordering + bad-password / bad-source
error paths). Note: a filesystem "New repo" connect stays synchronous (local and
instant, and it has no source snapshot to warm yet).

Constraints:
- **Storj / any network backend: no extra steps** — the extension has the
  network-client entitlement, and config + cache live in the container.
- **Filesystem backends:** the repo directory must be readable by the
  sandboxed extension. Dev builds only grant `/tmp/kopiabrowser-testrepo/…`
  (see `Provider.entitlements`); a filesystem repo elsewhere needs its path
  added to a `temporary-exception` entitlement (or use a network backend).
- The repository connection is stored in the Keychain (see §8.1).

### 8.1 The repository connection: Keychain only, sync, reset, troubleshooting

**Where it lives.** One JSON record in the data-protection keychain — service
`org.liqui.kopiabrowser.repository`, account `repository`, access group
`L3UL39T9CD.org.liqui.kopiabrowser`, class `AfterFirstUnlock` — holding kopia's
`storage` section (**including the cloud credentials**) and the kopia password.
There is **no kopia config file and no credentials file on disk** (prompts/095,
096): the app and the extension read the record and hand the Go side an
in-memory `config` (storage + a device-local caching section), which kopia opens
through `repo.OpenWithLocalConfig` (the kopia fork, prompts/096). Only kopia's
cache directory (`kopia/cache/`) remains; it holds cached blobs, not credentials.
The record carries no `hostname`/`username` (they default per device, so two Macs
never write snapshots under one identity) and no mounts.

**First-version scope.** Only storage configurations shaped like the production
repository are accepted: `cdnread` and plain `s3` with static keys (and
`filesystem` in Debug builds, for the fixture). A config that sets `sessionToken`,
`roleARN`, `roleEndpoint`, `roleRegion`, `sessionName`, `webIdentityToken` or
`webIdentityTokenFile` — or any other provider — is refused with a message naming
the field (never a value) and nothing is stored (`RepositoryPolicy`).

**iCloud Keychain sync is on by default**, so on a new Mac the repository arrives
without a token. Launching KopiaBrowser reads the Keychain; a repository found
there is announced once and attached (no mounts — you choose those). The connect
dialog also has **Reconnect from iCloud Keychain** beside the token field, for
when the record has not arrived yet. iCloud syncs the storage credentials as well
as the password; it is protected by your iCloud account, not this app's sandbox.

**Turning sync off.** The toolbar's key ("Password") menu, *Sync repository via
iCloud Keychain* (`syncCredentialsViaICloud` in the App Group defaults, on by
default), re-stores the item because the synchronizable attribute cannot be changed
in place. Turning it **off asks for confirmation**: deleting a synchronizable item
deletes it from your other Macs too. There is deliberately no plaintext fallback: if
the re-add fails twice the record is gone and the token must be pasted again.

**Reset (wipe and re-paste).** Quit KopiaBrowser and unmount every domain, then:

```sh
open app/build/Debug/KopiaBrowser.app --args --reset-repository
```

It removes the repository record, the pre-095 password item and file (keyed by
the old config path), the old config file, the old `credentials/` directory and
kopia's cache. Then paste the token again. Deleting a synchronizable item also
deletes it on other Macs.

**Troubleshooting**

- `no repository connection in the keychain — connect a repository in the app first`
  (extension log): nothing is stored, or it has not synced yet. Use *Reconnect from
  iCloud Keychain*, or paste the token.
- `This repository can't be used yet: …` when pasting a token: the policy above;
  the message names the unsupported field or storage type.
- `keychain unavailable (-34018 …)` / "This build cannot use the Keychain": the
  running binary was signed without `keychain-access-groups`. Check:
  ```sh
  codesign -d --entitlements - app/build/Debug/KopiaBrowser.app 2>&1 | grep -A3 keychain-access-groups
  security cms -D -i app/build/Debug/KopiaBrowser.app/Contents/embedded.provisionprofile | plutil -p - | grep -A2 keychain-access-groups
  ```
  Both must cover `L3UL39T9CD.org.liqui.kopiabrowser` (the profile may hold the
  wildcard `L3UL39T9CD.*`). Rebuild with `make app` (it passes
  `-allowProvisioningUpdates`; Xcode must be signed in). There is **no file
  fallback and no build variant without the entitlement**: a build lacking it cannot
  hold a repository (prompts/095).
- `keychain read failed: -25308` (interaction not allowed): the Mac has not been
  unlocked since boot; `AfterFirstUnlock` items are unavailable until then.
- Bisecting to a build from before prompts/095 needs the repository re-pasted into
  that build (older builds read a config file and a per-path password item).
- Tests: unhosted `make test-swift` keeps the record in memory; the hosted
  `make test-swift-app` uses a throwaway service and never a synchronizable item.
- `An older version of the application is currently in use` when removing or
  adding a domain: `fileproviderd` sees older-versioned copies of the app registered
  with LaunchServices (`lsregister -dump | grep KopiaBrowser.app`); unregister the
  stale copies (`lsregister -u <path>`; build artifacts only), keep just
  `app/build/Debug`, and retry. Every xcodebuild is stamped with the same build
  number so Debug is never older than a Release from the same tree.
- **Manual QA (not automatable): iCloud sync.** On a second Mac signed in to the
  same Apple ID with iCloud Keychain enabled, install the Developer-ID `.dmg`, launch,
  and mount a slice with **no token pasted and no file copied**. Success proves the
  sync, because nothing else can supply the repository parameters.

## 9. End-to-end checks

The live phases below mount a KopiaTest domain: run them in the VM against
the synthetic repo (§10), not on the host next to production domains.

- `tools/e2e.sh` — the gate: Go suites on the host. `--vm` adds the Swift
  suites and the live phases on the guest (`make vm-test-swift
  ARGS=--fixture`, `make vm-e2e`): external-snapshot propagation into the
  live mount (accept) and the write path's debounced snapshot, checked by
  its `kopia diff` (write-accept).
- **`gokopiafp/cmd/actionaudit` — mandatory before considering any change to
  the write path (`session/ops.go`), snapshot upload (`createsnapshot.go`),
  or rebase/poll (`rebase.go`, `session/snapshots.go`) verified.** Passing
  `go test` alone is not sufficient for those areas: cross-check what the
  extension log says happened against what the kopia repository's own
  snapshot history actually shows.

  ```sh
  cd gokopiafp   # GOMODCACHE=/Users/rjkroege/.go-mod for all go commands
  go run ./cmd/actionaudit -log "$CONTAINER/logs/extension-stderr.log" \
      -config "$CONTAINER/kopia/config" -store "$CONTAINER/domains/<id>/store/store.bbolt" [-json]
  ```

  Read-only against both the log file and the repository — safe to run
  against the live domain. Reports `MISSING` (a logged create/modify/delete
  never showed up in the manifest it should have landed in — a lost write),
  `UNEXPLAINED` (a diff entry with no logged cause — the direct signature of
  [[046-second-writer-resurrects-committed-delete]] /
  [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]'s
  tombstone-purge-on-write race), and `MISMATCH` (an externally-driven
  rebase's diff entry count disagrees with its logged counts). Full design:
  prompts/045-audit-harness-fileprovider-cross-check.md's addendum.

  For a slice (a subdomain mounted at a directory of its source, 091) pass
  `-subpath <dir>` (prompts/131): the log's paths are slice-relative and the
  diff is source-relative, so without it every committed file is a
  MISSING/UNEXPLAINED pair and every rebase a MISMATCH. Diff entries outside
  the slice are INFO. Slices of one source share the writer log
  (`writer-stderr.log` since 124) with no session tag, so a batch or rebase
  with nothing under the subpath is INFO ("another slice's").

  **This tool is not expected to pass clean today.** It cannot until 047
  lands — the race it exists to catch is still present. Treat a run that
  finds nothing with more suspicion than one that finds the expected
  046/047-shaped anomalies; the goal after any change is a *stable,
  understood* set of findings, not zero findings.
- Conflict / async-mutation framework (prompts/126): `TestConcurrentWriterConflict`
  (`gokopiafp/session/conflict_test.go`) — another client commits while the
  session holds edits; the commit rebases onto it and the latest has both
  (per-item `conflict.detected` where both changed a file; ours kept).
  `gokopiafp/commit126_test.go` and `merge3_test.go` cover two real clients,
  including a commit overtaken during its upload. Live on the guest:
  `make vm-merge126` (two-writer: the kopia CLI commits while the mount's
  debounce is pending; folder-date: `touch -t` on a folder makes no commit;
  readd: a file deleted in the mount and committed comes back when the CLI
  commits a tree that still has it).
  The writer log shows `[snapshot] rebased before commit` and, for an
  overtaken commit, `overtaken by ... merged as ...`.
- Error paths (`errorpath_test.go`): wrong password → `bad-password`, missing
  repo → `repo-not-found`, offline backend classified `repo-unreachable`
  (mapped to `notAuthenticated` / `serverUnreachable` in the extension).

## 10. VM-based testing (prompts/123)

**Run live tests in the VM, against the synthetic kopia repository, never
against the host's mounted domains or the production repository.** On the
host, KopiaBrowser holds one repository connection as one iCloud-synced
Keychain record (§8.1), and its mounted domains are production. A live
test there either has to repoint that record (`--add-test-domain` replaces
it on every Mac) or commit, poll and rebase against real data. In the
guest, the throwaway P0 repo (§3) is the only repository. Snapshots can be
deleted and full maintenance run there freely. Unit tests that don't mount
a domain (`make test`) still run on the host.

Scripts: `tools/vm/` (README there: commands, guest setup, gotchas, what
wasn't ported from kopiaserver). Guest: UTM VM `macOS` (macOS 27.2),
`goldenmac.local`; override with `VM_NAME` / `SSH_HOST`.

```sh
make vm-start            # boot, wait for ssh, restore the fixture if needed, health check
make vm-deploy           # host build into build/vm + deploy app and kopia CLI
make vm-make-repo        # P0 repo on the guest (/tmp/kopiabrowser-testrepo)
make vm-attach           # --add-test-domain on the guest; waits for the KopiaTest mount
make vm-health           # VERDICT: healthy | unhealthy | unreachable | icloud
make vm-ui-smoke         # the app's window lists KopiaTest
make vm-ui-picker-check  # prompts/186: subpath picker stays responsive while the repo stalls
make vm-finder-trash     # prompts/185: Finder's Cmd-Delete moves a file and a dir to ~/.Trash
make vm-test-swift       # Swift unit tests (both suites) on the guest; ARGS='--fixture' for a fresh repo first

make vm-kopia ARGS='snapshot list --all'
make vm-kopia ARGS='snapshot delete <manifest-id> --delete'
make vm-kopia ARGS='maintenance run --full --safety=none'
make vm-run CMD='"ls ~/Library/CloudStorage/KopiaBrowser-KopiaTest"'

make vm-feedloss-check   # prompts/162: forced Provider deaths fire the W2/W3 detectors; ARGS='quiet w2 w3'
make vm-partial-range    # prompts/187: out-of-order partial reads leave a 1 GB file unreadable; ARGS='down tail-evict ...'
make vm-restart          # in-place reboot; deployed app kept, fixture rebuilt
make vm-fixture          # fresh repo + re-attached KopiaTest domain
```

**The iCloud rule.** The guest must never be signed in to an Apple Account.
`tools/vm/guest-icloud-check.sh` runs before every step that touches the
guest's app, Keychain or repo, and stops the run when the guest's accounts
database (`~/Library/Accounts/Accounts4.sqlite`) has an `AppleAccount`,
`idms`, `AppleIDAuthentication` or `CloudKit` account, or can't be read.
(`defaults read MobileMeAccounts` is useless on macOS 27: missing even when
signed in.)

**Building for the guest doesn't touch the host's live Provider.** The guest
never builds. `make vm-build` (and `vm-deploy`) builds Debug on the host
with no `quit-app`, into `build/vm` instead of `dist/export` or `app/build`.
Xcode's unavoidable LaunchServices registration of the result is undone
right after the build, and the build's CFBundleVersion is 1 so it can't
outrank the live Release meanwhile. Before and after, the script prints the
host's Provider processes and PlugInKit registrations and fails if they
changed (deployment skill rules 1, 4, 6, 10). Debug is required: only it
allows a filesystem repository and has the `/tmp/kopiabrowser-testrepo`
sandbox exception.

**Swift unit tests run on the guest too** (`make vm-test-swift`, 2026-11-05).
That keeps `make test-swift`/`test-swift-app` off the host, where they
quit the app and register `app/build/Debug` above the live Release. The
host builds both test schemes into `build/vm-tests` (CFBundleVersion 1,
unregistered after, like `vm-build`). The script copies Xcode's XCTest
runtime to the guest (`~/Deploy/xctest-runtime`), runs
KopiaExtensionTests with Apple's `xctest`, and runs the app-hosted
KopiaBrowserTests by launching a Provider-less copy of the app with
`libXCTestBundleInject.dylib`. Logs: `build/vm-tests-{ext,app}.run.log`.
Tests that count the fixture's snapshots fail after live tests deleted
some: use `ARGS=--fixture`. `tools/vm/test-swift.sh`'s header has the
details, including why no platform binary (`timeout`) may wrap the app.

**Before merging any branch to main**, every integration test passes on
that branch's build, deployed to the guest (`make vm-deploy`, then
`make vm-health` says healthy and the revision matches the branch).
Not only the tests the change touches, and not "it passed on an earlier
branch":

```sh
make test                    # Go suites (host; mounts nothing)
make vm-test-swift ARGS=--fixture   # both Swift suites on the guest
make vm-ui-smoke             # the app's window lists KopiaTest
make vm-package-roundtrip    # prompts/139: package write → snapshot → kopia restore → remount → materialize
make vm-e2e                  # prompts/141: e2e.sh's live phases (accept, write-accept); restores the fixture
make vm-merge126             # prompts/126: two-writer merge, folder dates, re-add; restores the fixture
make vm-fixture              # put the fixture back afterwards
```

plus `cmd/actionaudit` for write-path, snapshot or rebase changes (§9).
`tools/e2e.sh --vm` runs `make test`, `vm-test-swift ARGS=--fixture` and
`vm-e2e` in one go.
A failure blocks the merge, even when it looks unrelated to the branch.

**Recovery.** `make vm-health` names the problem. Unreachable:
`make vm-restart`. Revision mismatch or Provider not registered:
`make vm-deploy`. Test repo gone (every reboot clears `/tmp`):
`make vm-fixture`. `user-disabled`: `make vm-enable-extension`, then flip the
toggle it opens. A clone isn't a recovery path: `utmctl clone` doesn't keep
the Provisioning UDID the profile is checked against (kopiaserver,
2026-09-06). For a guest that won't boot, restore the manual backup copy.
