# KopiaBrowser runbook

Operational and debugging reference for KopiaBrowser (design in `design.md`).
This is a **living document**: every implementation prompt that adds a log,
store, stat, or tool updates the matching section here (stipulated in
`design.md` §11 preamble). Entries marked **[planned Pn]** land with that
prompt; everything else works today.

Conventions used below:

```
GROUP=group.org.liqui.kopiabrowser            # App Group id — TBD, fixed in P4
CONTAINER=~/Library/Group\ Containers/$GROUP
TESTREPO=/tmp/kopiabrowser-testrepo
export GOMODCACHE=/Users/rjkroege/.go-mod     # all Go commands
```

## 1. App Group container layout **[planned P4; store/stats P2]**

```
$CONTAINER/
  kopia/config              # kopia repo config (repo.Connect output)
  kopia/cache/              # kopia content/metadata cache
  domains/<domain-id>/
    store.bbolt             # metadata store (see §4)
    delta/                  # dirty content, files named <itemID>.<generation>
    stats/events.ndjson     # statistics event log (see §5), size-rotated
```

- `tools/container.sh` **[planned P4]** — prints the resolved container path,
  disk usage per subdirectory, and per-domain summary (item count, dirty
  count, queue depth via kvdump).

## 2. Logs

### Extension / app logs (unified logging)

Our subsystem string: `org.liqui.kopiabrowser` (TBD, fixed in P4).

```sh
# live tail of everything ours
log stream --level debug --predicate 'subsystem == "org.liqui.kopiabrowser"'

# last hour, including Go-side messages routed through the FFI event callback
log show --last 1h --predicate 'subsystem == "org.liqui.kopiabrowser"' --info --debug
```

- `tools/logs.sh [stream|show <window>]` **[planned P4]** wraps the above.
- Go-side log lines are also appended to
  `$CONTAINER/domains/<id>/stats/events.ndjson` when they are statistics
  events (§5); plain Go logs go to os_log via the Swift callback **[planned P4]**.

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

Store design: `design.md` §5.1. Buckets: `items`, `children`, `meta`.

- `tools/kvdump.go` **[planned P2]**:

```sh
# dump everything as JSON lines (jq-friendly)
go run ./tools/kvdump.go -store "$CONTAINER/domains/<id>/store.bbolt"

# single item, children of a directory, or store header (anchors, generation)
go run ./tools/kvdump.go -store … -item <itemID>
go run ./tools/kvdump.go -store … -children <itemID>
go run ./tools/kvdump.go -store … -meta
```

- The store is opened read-only by kvdump and is safe to run while the
  extension is live (bbolt supports concurrent read-only opens of the mmap;
  if it ever locks, copy the file first).
- Reconcile behavior after a crash (delta files newer than store state) is
  described in `design.md` §5.1; kvdump `-meta` shows the last drained
  generation so you can spot a lagging queue.

## 5. Statistics log

Format: JSON lines, one event per line, in
`$CONTAINER/domains/<id>/stats/events.ndjson` **[planned P2]**. Event `kind`s:
`snapshot`, `fetch`, `store`, `poll`, `conflict` (schema documented in
`gokopiafp/stats/` once it exists).

```sh
# snapshot pushes: when, why triggered, how much was actually hashed vs reused
jq -r 'select(.kind=="snapshot") | [.time,.trigger,.files_hashed,.files_reused,.duration_ms] | @tsv' events.ndjson

# fetch latency and ranged-vs-whole mix (partial-fetch verification)
jq 'select(.kind=="fetch") | {ranged, bytes, ms}' events.ndjson

# conflicts detected
jq 'select(.kind=="conflict")' events.ndjson
```

- `tools/statsview.sh` **[planned P2]** wraps the common queries.
- Live aggregate: the `stats.get` FFI op returns current summaries; exposed in
  the app UI at a later stage (`design.md` §9.1).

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

## 7. End-to-end checks

- `tools/e2e.sh` **[planned P8]** — scripted mkrepo → domain → mutate → verify
  via kopia CLI cycle.
- Conflict/async-mutation harness **[planned P8]** — dirty local state +
  concurrent CLI snapshotter; verifies `conflict.detected` events and LWW
  outcome.
