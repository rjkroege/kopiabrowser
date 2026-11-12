# reconciliation-monitoring skills

Ongoing notes on watching `fileproviderd`'s reconciliation state for a
KopiaBrowser domain and judging storm vs. benign churn. Referenced from
`always.md`. Grew out of the 2026-08-18/20 storm-recurrence experiment
(`open-work.md`, `prompts/046`-`054`) — append to this list rather than
re-deriving the technique each time.

## First: `fpstate` (prompts/145)

`gokopiafp/cmd/fpstate <domain-id|display-name>` reads a clone of the
domain's fileproviderd database (found by xattr, never by guessing), a
clone of its `store.bbolt`, and a non-materializing walk of the mount. It
answers the backlog question in under a second on every domain seen so
far, and doesn't hang under load like `fileproviderctl dump`:

```bash
cd gokopiafp
go run ./cmd/fpstate bins             # headline + four-way report + census
go run ./cmd/fpstate -headline bins   # backlog only (database clone only)
go run ./cmd/fpstate -json bins       # the same as JSON
```

Read the headline (prompts/080 W7.1), not raw `is_pending`:
- **local → extension** (waiting on parent / scheduled / deleting /
  other): disk changes fileproviderd hasn't sent us yet. A 10k-file copy
  shows up here first and drains at ~110 creates/s.
- **extension → disk**: our commits and rebases not yet applied to disk;
  drains at ~700/s.
- **ours, not committed**: our own upload backlog (dirty items); should
  equal the store's dirty count printed next to it.
- **retrying**: throttle rows with `retry_count > 0`, each with its error.
  This is the "failing and retrying" signal; a delete hold (retry 0) is
  normal and shown separately.
- **ANCHOR EXPIRED**: the `syncAnchorExpired` loop signature (prompts/144).
  Treat it as a storm.
- **unclassified**: not at rest but in no bucket. 0 in every 080 capture;
  anything else is a state 080 didn't decode, so capture it.
- parked rows, FP-side tombstones and job rows are shown but not counted.

The consistency report then compares store / FP_snapshot / FS_snapshot /
disk. `disk-size` and `content-version` are the only detectors of a stale
content version (080 E14(a)). `dir-version` is informational: directory
versions in FP_snapshot lag after every commit. Exit status 4 means a
non-informational check or the census found a difference. backlogserver
charts the same buckets, summed over the mounted domains.

Never open fileproviderd's `database/db` directly, not even with
`sqlite3 -readonly`: a WAL reader writes `-shm` into fileproviderd's
directory. `fpstate` and `fpdb.Clone` copy it first (`cp -c` of `db-wal`,
then `db`).

`fileproviderctl dump` (below) is still the tool for what the database
doesn't hold (`stream reset`, the dump's own error text).

## Getting a dump

- `fileproviderctl dump <domain-uuid>` is the source of truth for
  reconciliation state, but **reliably hangs under load** and there is no
  `timeout`/`gtimeout` binary on this machine. Always wrap it:
  ```bash
  fileproviderctl dump <domain-uuid> > out.txt 2>&1 &
  DPID=$!
  ( sleep 90 && kill -9 "$DPID" 2>/dev/null ) &
  WPID=$!
  wait "$DPID" 2>/dev/null
  kill "$WPID" 2>/dev/null
  ```
  90s is usually enough; bump toward 600s if the domain is under heavy load
  and the dump keeps coming back empty.
- The three fields that matter, extractable with plain `grep -oE`:
  `reconciliation \([0-9]+ entries\)`, `stream reset: (yes|no)`, and a count
  of `itemNotFound` occurrences.
- Domain UUIDs churn: `--remove-domain-id` retires one for good, a fresh
  `--add-domain` mints a new one. The current one is the xattr
  `com.apple.file-provider-domain-id` on the mount
  (`xattr -p com.apple.file-provider-domain-id ~/Library/CloudStorage/KopiaBrowser-<name>`,
  value `org.liqui.kopiabrowser.provider/<id>`). The instance directory
  under `~/Library/Application Support/FileProvider/` carries the same
  xattr; its name is fileproviderd's own instance UUID, not the domain ID.
  `fpstate` and `fpdb.Locate` do this lookup.

## The single most useful discriminator: itemNotFound expired vs. throttled

A raw `itemNotFound` count going up is **not** by itself a storm signal —
what matters is whether those entries are actively retrying or have given
up:
```bash
grep itemNotFound dump.txt | grep -c 'expired:'   # settled, harmless
grep itemNotFound dump.txt | grep -c '🛑'          # actively throttled/pending
```
Every benign episode this session (routine deletes, a CPU-pegging
bulk-delete script, a 12k-entry photo-library enumeration spike) showed the
`🛑` count pinned at 1 (at the time, one long-lived, slowly-backing-off known
issue, since fixed — see "Known permanent floor" below) while `expired` climbed into the hundreds.
An actual storm would show `🛑` count climbing and *not* expiring.

## Storm vs. benign checklist

Run through these before concluding either way — don't pattern-match on
raw entry counts alone, they swing by hundreds or low thousands during
completely normal use (a big Finder enumerate, a bulk delete, a photo
library with thousands of small sidecar files):

1. **`stream reset`**: `yes` is a real signal — the actual 2026-08-17 storm
   had it. Every benign episode this session stayed `no` throughout, even
   ones that spiked reconciliation by 10,000+ in one interval.
2. **itemNotFound expired-vs-🛑 ratio** (above). Growing `🛑` = concerning.
3. **Does it drain?** A benign spike (delete burst, big enumerate) settles
   back down within the next check or two once the triggering activity
   stops. A storm keeps climbing independent of new work.
4. **CPU, and *which* process**: `ps aux | grep -E "fileproviderd|Provider.appex"`.
   - Only `fileproviderd` busy, our `Provider.appex` near-idle: the
     daemon's own tracking-DB bookkeeping — can still be entirely
     legitimate (e.g. processing a real bulk delete), corroborate with the
     other three checks rather than treating high daemon CPU alone as
     proof of a bug.
   - Both busy: likely genuine work on our side too (e.g. prefetch churn
     from a large enumerate).
   - CPU dropping to ~0% and process state going `R`→`S` within seconds of
     the triggering activity stopping is itself a good sign.
5. **Correlate with `extension-stderr.log`** for the same window — tail
   the last few KB and look for what's actually driving it:
   `item.delete ok` / `item.modify rename` bursts, `dir.enumerate`,
   `stats snapshot` (debounced commits), `stats prefetch new/evict`
   (prefetch-window thrashing on a directory with more small files than
   fit in the window). A plausible real cause found in the log is worth
   more than raw numbers alone.

## Deeper diagnosis when it's ambiguous

- `sample <fileproviderd-pid> 5 -file out.txt` — look for the heaviest
  thread's stack. Real work looks like `sqlite3BtreeDelete`/`sqlite3_step`
  with actual `guarded_pwrite_np`/`pread` calls underneath (genuine disk
  I/O proportional to real changes). A tight loop with no real I/O
  underneath would be the more concerning shape (not observed this
  session — every busy sample showed real I/O).
- WAL file size (`stat` only; don't open it) as a liveness check when
  `dump` itself won't respond:
  `~/Library/Application Support/FileProvider/<instance-uuid>/database/db-wal`
  — growing size across two checks a few seconds apart confirms real
  activity even when the diagnostic tool is stuck.

## Known permanent floor — don't expect 0

A domain's reconciliation count can sit above zero without a storm.
Establish a fresh per-domain baseline (dump twice, ~90s apart, right after
domain creation) rather than assuming a "clean" domain reads 0.

The floor causes recorded here before are fixed (updated 2026-11-12):
- `.snapshots` permanent `itemNotFound` (~60 `⧗parentCreation`-blocked
  entries): `.snapshots` removed by `prompts/054` (8c00479d).
- `<id>/.metadata_never_index` `update-item` itemNotFound, one per `.git`
  directory: `opItemModify` now answers the sentinel (085, eb79ba28; loop
  fix 119, e14ac0a9); sentinel only under a live `.git` (164 decision 20).
  See `prompts/058`.
So a lasting `🛑` entry on either of those is a regression, not the floor.

## Long-run watch pattern (multi-hour/day)

For a watch longer than a few `Bash`+`sleep` calls, use the `Monitor` tool
with a self-contained loop script rather than polling manually — keeps the
raw dump output out of context and only surfaces one line per check:
```bash
while true; do
  sleep 1500   # 25 min
  fileproviderctl dump "$DOMAIN" > "$OUT" 2>&1 &
  DPID=$!; ( sleep 90 && kill -9 "$DPID" 2>/dev/null ) & WPID=$!
  wait "$DPID" 2>/dev/null; kill "$WPID" 2>/dev/null
  RECON=$(grep -oE "reconciliation \([0-9]+ entries\)" "$OUT" | grep -oE "[0-9]+" | head -1)
  RESET=$(grep -oE "stream reset: (yes|no)" "$OUT" | head -1)
  ITEMNF=$(grep -c "itemNotFound" "$OUT")
  echo "$(date '+%Y-%m-%d %H:%M:%S') check: reconciliation=$RECON (delta=+$((RECON-PREV)) since last) $RESET itemNotFound=$ITEMNF"
  PREV=$RECON
done
```
`Monitor({command: "bash script.sh", persistent: true})`. Each stdout line
becomes a notification; only pull the full dump file back into context
(via the discriminator checks above) when a delta looks worth
investigating, not on every tick.

## Scripting gotchas found the hard way (2026-08-28)

- **A system-wide `fileproviderctl dump` (no domain arg) obfuscates every
  domain UUID in its text output** (`domain: 7{34}6 (A{5}e)` — `{N}` = N
  hidden characters, first/last shown) — a script that greps that output
  for a real UUID substring to attribute a section to "our" domain **will
  never match, silently**, and everything falls into an "other" bucket
  that looks deceptively like a clean negative result. Symptom hit live: a
  213-count "other" bucket that was actually two entirely different
  things bundled together — 212 real KopiaBrowser `fetch-content` failures
  in one domain plus unrelated iCloud Drive noise in another — indistinguishable
  until re-checked with per-domain dumps. **Use `fileproviderctl dump
  <domain-uuid>` per domain** (wrapped with the background+kill pattern
  above, once per domain) whenever a script needs to attribute a count to
  a *specific* domain — it needs no obfuscation-matching at all, since the
  dump is already scoped.
- **macOS's system `/bin/bash` is 3.2, which has no `declare -A`**
  (associative arrays). A script using one to track per-domain previous
  values doesn't error loudly in every case — the assignment can silently
  degenerate to a single indexed slot (bash treats the unrecognized `[name]`
  as an arithmetic index, evaluating to 0), so every domain's "previous
  value" collapses onto the same slot and deltas come out nonsensical
  (observed: a domain with 279 entries reporting a delta of -51523).
  Confirmed via `bash --version` before assuming a fix — don't guess-fix
  a delta bug without checking the shell version first. Use plain scalar
  variables (`PREV_DOMAIN1=`, `PREV_DOMAIN2=`, …), one per domain, instead.
- `timeout`/`gtimeout` are confirmed absent on this machine (matches the
  "Getting a dump" section above) — re-confirmed live, not assumed.

## History / cross-references

`open-work.md` (repo root) has the full 2026-08-18/20 experiment log this
skill was extracted from — the specific incidents (bulk-delete stress test,
organic EISDIR recurrence, photo-library enumeration spike) are worked
examples of every checklist item above. `prompts/046`-`048`, `053`, `054`
are the underlying bug/fix history.
