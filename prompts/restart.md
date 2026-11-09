# Restart notes — 2026-09-05, before a machine reboot

Written right before a planned reboot, mid-way through a long reconciliation
health monitoring run for domain "a". Read this first on resume — it covers
what survives, what doesn't, and exactly how to restart the monitor.

## What does NOT survive the reboot

- **The cron job** (`3a86848d`, "every 6 minutes", session-only) that has
  been sampling `reconciliation_table` and updating the chart. Cron jobs
  from `CronCreate` are session-scoped and in-memory — they die with this
  session regardless of whether the reboot happens; a fresh session after
  reboot has to recreate it from scratch (see below).
- The local scratchpad copy of the chart HTML,
  `/private/tmp/claude-501/-Users-rjkroege-tools-kopiabrowser/4edec5da-965e-4ffa-bf98-98be27748dd8/scratchpad/reconciliation_backlog.html`
  — under `/private/tmp`, which a reboot may clear depending on how it's
  done. Not the source of truth regardless (see below).
- `fileproviderd`, `Provider.appex`, and `KopiaBrowser.app` will restart
  fresh on boot — normal, uneventful, not itself a concern.

## What DOES survive (nothing lost)

- **The live trend chart itself**:
  https://claude.ai/code/artifact/3c9553f1-adf0-481b-a077-b960def92a0c
  — 249 samples as of this writing, spanning back through *yesterday's*
  reboot too (this chart has now survived one reboot already). This is
  the durable source of truth, not the local scratchpad file above.
- **Uncommitted `prompts/` changes** — a plain reboot doesn't touch the git
  working tree. Currently uncommitted, no commit requested:
  - Modified: `prompts/079-survey-bulk-materialization-performance-levers.md`,
    `prompts/081-spotlight-indexing-performance-vs-icloud-drive-comparison.md`
  - New: `prompts/080-measure-fileproviderd-backlog-size-proposal.md`,
    `prompts/082-benchmark-workingset-enumerate-changes-time-to-reply.md`,
    `prompts/083-domain-slicing-ui-and-system-support.md`,
    `prompts/084-consider-abandoning-fileprovider.md`, and this file.
  - Current branch: `064-cross-domain-putback-separate-processes-per-domain`.
- Memory files, notably
  `project_screen_lock_stalls_live_credentialstore_reads.md` (see below).

## Baseline snapshot, right before this reboot

Domain "a" (`3E339800-EFA5-44ED-9A9A-758F5DD4A011`) `reconciliation_table`,
last sample at `2026-09-05T15:00:48Z`:
`0=1640675, 2=1342, 6=18, 7=270594, 9=6, 11=941789` — total ≈2,854,424,
consistent with the slow long-run decline in `11` (was ~2.86M total /
1.27M in bucket 11 two days ago per prompts/080's original numbers).
Compare against this after reboot rather than the very first historical
baseline.

## How to restart the monitor after reboot

1. **Confirm the reboot actually happened**: `uptime` — expect a small
   number.
2. Run the standard post-reboot health checks (fileproviderd running
   once instance, extension registered, no `ReportCrash` naming
   `fileproviderd`, ghost domains at
   `org.liqui.fp9.p9provider.disabled-*` /
   `com.example.apple-samplecode.FruitBasket*.disabled-*` still present).
   These are the same checks done after yesterday's reboot — see this
   session's transcript or just re-derive them; not repeating the full
   command list here since they were already routine and clean both
   times.
   - **One thing to actually check, not just repeat by rote**: confirm
     `ls ~/"Library/Application Support/FileProvider/"` shows a **fresh,
     inert** (`Enabled: false`, bare `Domains.plist`) stub re-created
     next to each `*.disabled-*` directory. This happened after
     yesterday's reboot too — `fileproviderd` recreates a stub for any
     app bundle LaunchServices still knows about, every boot, regardless
     of the rename-to-disable trick. It's expected, not a regression;
     only worry if a stub shows `Enabled: true` or an actual live domain
     UUID.
3. **Recover the chart's current state** — read it, don't guess:
   ```
   Artifact(action: "read", url: "https://claude.ai/code/artifact/3c9553f1-adf0-481b-a077-b960def92a0c")
   ```
   Save the returned HTML to a new local scratchpad file (this session's
   own scratchpad directory will have a new UUID — don't reuse the path
   above, it belongs to the pre-reboot session).
4. **Take one fresh sample** to close the gap. *(Superseded 2026-11-09:
   use `go run ./cmd/fpstate -headline <domain>` from `gokopiafp`, which
   reads a clone; the query below opens fileproviderd's live file, and
   `is_pending` alone is misleading, see the note below.)*
   ```
   DB=~/"Library/Application Support/FileProvider/3E339800-EFA5-44ED-9A9A-758F5DD4A011/database/db"
   sqlite3 -readonly "file:$DB?mode=ro" "SELECT is_pending, COUNT(*) FROM reconciliation_table GROUP BY is_pending;"
   ```
   Append it to the `SAMPLES` array (keep only keys 0,2,6,7,9,11 — drop
   anything else as noise, see the `is_pending` semantics note below),
   then republish to the **same URL** (pass `url:` explicitly, don't
   omit it — omitting creates a new, separate artifact instead of
   updating this one).
5. **Recreate the sampling cron job** so monitoring resumes
   automatically:
   ```
   CronCreate(
     cron: "*/6 * * * *",
     recurring: true,
     prompt: <the exact prompt text below>
   )
   ```
   Prompt text (verbatim, so the recreated job matches the original):
   > Query domain "a"'s reconciliation_table is_pending counts via
   > `sqlite3 -readonly "file:$HOME/Library/Application
   > Support/FileProvider/3E339800-EFA5-44ED-9A9A-758F5DD4A011/database/db?mode=ro"
   > "SELECT is_pending, COUNT(*) FROM reconciliation_table GROUP BY
   > is_pending;"`, append one new {t:"<UTC ISO8601>",
   > v:{0:...,2:...,6:...,7:...,9:...,11:...}} entry to the SAMPLES array
   > in `<this session's new scratchpad path>/reconciliation_backlog.html`
   > (only keep keys 0,2,6,7,9,11 — drop any other is_pending value that
   > appears, it's noise), then republish that file with Artifact action
   > publish url=https://claude.ai/code/artifact/3c9553f1-adf0-481b-a077-b960def92a0c
   > to update the live trend chart in place. Keep looping indefinitely
   > until told to stop.

## Established context, so you don't have to re-derive it

- **Screen lock stalls reconciliation, self-resolves on unlock** — see
  memory `project_screen_lock_stalls_live_credentialstore_reads.md`.
  Confirmed three separate times in yesterday's session (durations
  ~78min, ~8h overnight, ~144min): screen lock →
  `.completeFileProtection` keychain access lost → `Provider.appex`
  logs `no stored credential for account` / `FP -1000` on every fetch →
  `is_pending` counts go completely flat, sometimes with `Provider.appex`
  restarting or fully exiting (`networking grace period is over` in the
  log) — → resumes on its own within one ~6min sample of unlock, no
  intervention needed. **Don't treat a flat reading as an emergency** —
  check `ioreg -r -d 1 -k IOConsoleUsers | grep CGSSessionScreenIsLocked`
  first; a `Yes` (the key is absent when unlocked) explains it.
- **Superseded (2026-11-09):** `prompts/080` "Results" decoded these
  values on macOS 27.2 (2 is any FS-side change, not deletion; 7 and 9
  weren't seen; 11/12 are new local items) and replaced raw `is_pending`
  with the W7 buckets. Use `gokopiafp/cmd/fpstate` or backlogserver's
  chart; see `prompts/skills-reconciliation-monitoring.md`. The old note,
  for the record:
- **`is_pending` semantics** (from `prompts/080`, refined yesterday):
  `11`=pending, slowly declining; `0`+`7`=resolved, climbing; `2`=deletion
  tracking, flat around 1342; `6`/`9`=noise, single digits; `12`=a
  transient staging state — new finding yesterday: values that appear
  briefly in `12` (seen up to ~2200) fold back into `11` within one
  sample interval, so don't be alarmed by a `12` spike alone.
- **`fileproviderctl dump` is still unreliable under load** — use the
  direct SQL query above instead; see `prompts/080` for the full
  backstory.
- Filed today: `prompts/084-consider-abandoning-fileprovider.md` — a
  strategic issue asking whether continuing to build on Apple's
  FileProvider framework is still worth it, prompted directly by
  yesterday's accumulated findings including the screen-lock stalls.
  Worth reading if the pattern of fragility keeps recurring.
