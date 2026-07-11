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
                  # P0 test repo without UI interaction (used by e2e)
```

**First install on a machine: the extension starts user-disabled.** macOS 26
shows no approval dialog; domains stay dead (`ls` of the CloudStorage dir
hangs, `fileproviderctl dump` shows `user-disabled` / `FP -2011 "Sync is not
enabled"`). Fix: **System Settings → General → Login Items & Extensions →
Extensions → File Providers (ⓘ) → enable KopiaBrowser.** Takes effect
immediately, no relaunch needed.

Targets: macOS 26+, arm64 only, dev-signed (team L3UL39T9CD, automatic
signing). Bundle IDs: `org.liqui.kopiabrowser` (app), `.provider` (appex),
`.extension` (framework).

## 1. App Group container layout **[store/stats layout wired in P5]**

```
$CONTAINER/
  kopia/config              # kopia repo config (repo.Connect output)
  kopia/cache/              # kopia content/metadata cache
  domains/<domain-id>/
    store/store.bbolt       # metadata store (see §4)
    store/delta/            # dirty content, files named <itemID>.<generation>
    stats/events.ndjson     # statistics event log (see §5), size-rotated
```

- Domain configs (id, display name, source, read-only flag) live in the
  app-group `UserDefaults` under key `domains`
  (`defaults read $CONTAINER/Library/Preferences/$GROUP.plist` — or via the
  app UI).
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
- Go-side log lines are also appended to
  `$CONTAINER/domains/<id>/stats/events.ndjson` when they are statistics
  events (§5); plain Go logs go to os_log via the Swift callback **[planned P5]**.

### System FileProvider machinery

```sh
# what fileproviderd itself is doing (very verbose)
log stream --predicate 'subsystem BEGINSWITH "com.apple.FileProvider"'

# domain and item state as the system sees it
fileproviderctl dump
fileproviderctl enumerate <itemIdentifier>     # force an enumeration
fileproviderctl materialize <path>             # force a download
fileproviderctl evaluate                        # sync-status evaluation
```

`fileproviderctl` is preinstalled on macOS. `dump` output is the first stop
when Finder shows stale state: it prints per-domain sync anchors, pending
items, and error queues.

## 3. Test repository

Created by `tools/mkrepo.sh`; removed by `tools/rmrepo.sh`. Fixture contents,
snapshot history, and how tests consume it: `tools/README.md`.

```sh
tools/mkrepo.sh          # idempotent; builds kopia from the subtree
tools/rmrepo.sh          # full wipe (repo, config, cache, binary)

# everything lives under $TESTREPO; the subtree-built CLI is included
export KOPIA_PASSWORD=test-password
K="$TESTREPO/bin/kopia --config-file=$TESTREPO/config"

$K snapshot list
$K diff <manifestID1> <manifestID2>
$K content stats
$K snapshot delete <manifestID>   # exercise thinning/.snapshots removal
cat $TESTREPO/snapshots.json      # manifest IDs, oldest→newest, for tests
```

## 4. Metadata store (bbolt)

Store design: `design.md` §5.1; implementation `gokopiafp/store/`. bbolt is
canonical and reads are lazy — nothing is hydrated wholesale at open, so the
store scales to millions of registered items. Buckets: `items` (itemID →
Record JSON), `children` (parentID␀name → itemID), `modified` (IDs of records
that change the base snapshot — the only bucket loaded at open), `meta`
(`baseManifest`, `syncAnchor`, `seq`). A store directory holds `store.bbolt`
plus `delta/` with dirty content named `<itemID>.<generation>`.

Inspector: `gokopiafp/cmd/kvdump` (read-only; safe against a live domain).

```sh
cd gokopiafp   # GOMODCACHE=/Users/rjkroege/.go-mod for all go commands

# dump everything as JSON lines (jq-friendly)
go run ./cmd/kvdump -store "$CONTAINER/domains/<id>/store.bbolt"

# single item, live children of a directory, or the meta bucket
go run ./cmd/kvdump -store … -item <itemID>
go run ./cmd/kvdump -store … -children <itemID>
go run ./cmd/kvdump -store … -meta
```

- Record fields of note: `dirty` (content modified, in `delta/`),
  `tombstone` (masks a deleted/renamed-away base entry), `base` (the kopia
  DirEntry JSON, placeholder-compatible), `gen` (content generation).
- Crash recovery: content in `delta/` newer than the KV state is re-marked
  dirty by the reconcile pass on open (`design.md` §5.1); a `reconcile` event
  appears in the stats log when this happens. `delta/` files whose itemID the
  store doesn't know are left in place (`result:"orphan"`) for manual recovery.

## 5. Statistics log

Format: JSON lines, one event per line (implementation `gokopiafp/stats/`),
in the domain's stats directory (`events.ndjson`, rotated to
`events.1.ndjson` at 8 MiB). Every event has `time` and `kind`; numeric
fields are also folded into in-memory aggregates served by the `stats.get`
FFI op (app-UI summary, later stage).

Current kinds and fields:

| kind | fields |
|------|--------|
| `snapshot` | `trigger`, `manifest`, `duration_ms`, `files_hashed`, `files_reused`, `clean_opens` (must stay 0), or `err` |
| `store` | `op:"drain"`, `batch` (ops per bbolt txn), `err` |
| `reconcile` | `result:"remarked-dirty"\|"orphan"`, `item`/`content` |
| `fetch`, `poll`, `conflict` | reserved — wired in P5–P8 |

```sh
tools/statsview.sh <events.ndjson>            # event counts by kind
tools/statsview.sh <events.ndjson> snapshots  # per-snapshot hash/reuse/latency
tools/statsview.sh <events.ndjson> reconciles
```

## 6. Domain reset / recovery

```sh
# 1. remove the domain in the app UI (or:)
fileproviderctl domain remove <domain-id>

# 2. wipe extension state for that domain
rm -rf "$CONTAINER/domains/<domain-id>"

# 3. re-add the domain in the app; first enumeration re-faults from the repo
```

- Resetting **never** touches the kopia repository; all local state is
  reconstructable from it except un-snapshotted dirty deltas — check
  `kvdump -meta` / `delta/` for dirty items **before** wiping.
- If Finder shows a ghost domain: `killall Finder` after domain removal;
  stubborn cases: `fileproviderctl dump` to confirm the domain is really gone.

## 7. Building the FFI archive & smoke test

```sh
make libkopiafp   # build/libkopiafp.a + build/libkopiafp.h (darwin/arm64, c-archive)
make smoke        # builds tools/ffismoke (Swift) and drives the C ABI against the test repo
make test         # go test ./... across gokopiafp
make clean
```

- The C ABI is 4 symbols (`kfp_call`, `kfp_read`, `kfp_free`,
  `kfp_set_event_callback`); ops and shapes: `design.md` §3-Q2, implementation
  `gokopiafp/session/` (unit-tested there), cgo shim `gokopiafp/ffi/ffi.go`
  (symbol semantics documented in its package comment).
- `kfp_call` error envelope: `{"error":{"code":…,"message":…}}` with codes
  `invalid-request`, `unknown-op`, `bad-handle`, `not-found`, `read-only`,
  `unimplemented`, `op-failed`. `kfp_read` negative returns: -1 internal,
  -2 bad handle, -3 unknown item, -4 not a file, -5 I/O.
- `repo.poll` and `changes.since` return `unimplemented` until P6.
- Linking the archive needs `-framework CoreFoundation -framework Security
  -lresolv` (see the `smoke` Makefile target for the working recipe).

## 8. End-to-end checks

- `tools/e2e.sh` **[planned P8]** — scripted mkrepo → domain → mutate → verify
  via kopia CLI cycle.
- Conflict/async-mutation harness **[planned P8]** — dirty local state +
  concurrent CLI snapshotter; verifies `conflict.detected` events and LWW
  outcome.
