# Open work — reconciliation-storm investigation — RESOLVED 2026-08-21

**RESOLVED.** Declared fixed by the user 2026-08-21 after the domain
(`3F087B9B-21C7-4078-A3F8-C3601C79A6D4`) ran ~74 hours continuously with
`stream reset: no` throughout and reconciliation settled flat at 3097 for
the final 48+ hours — through a real bulk-delete stress test and an organic
recurrence of 053's exact trigger condition, both handled cleanly (see the
2026-08-19/20 checkpoints below). The fix was
[[053-eisdir-contentpath-retry-storm]] (EISDIR permanent-failure
classification) plus [[049-snapshots-spotlight-mitigation-cheap-tactics]]'s
two tactics (`.metadata_never_index` + content-type genericization,
generalized to every `.git` directory, live and historical) — both now
marked `status: done`. The monitoring methodology developed during this
investigation is preserved in `prompts/skills-reconciliation-monitoring.md`
for reuse. This file is retained as the detailed incident log; see that
skills file and 053/049/048/054 for the durable, structured record.

Still open, not touched by this resolution:
[[048-reconsider-snapshots-default-off-separate-domain]] (defense-in-depth,
downgraded from urgent) and
[[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]] (a
separate, still-live `.snapshots` materialization bug found during this
same watch, unaffected by the storm fix).

## Update 2026-08-25: "downgraded from urgent" was wrong — 048 is next

A live "why is fileproviderd working so hard" check on the production
domain (`org.liqui.kopiabrowser.provider`) found: no stream reset, but
reconciliation climbing (74,993 → 79,910 in 6 min), `item.get` dominating
`dir.enumerate` (498:14 in a 20s window, the [[006-item-get-dominates-storm-call-volume]]
shape), and whole-log totals (1.38M `item.get`, 547K live-repo
`dir.enumerate` misses vs 84K cache hits, 10.9M store writes) that dwarf the
domain's ~75k Spotlight-*indexable* item count — because that count
excludes everything under `.git` (`isNotIndexable`), i.e. it undercounts the
real tree size by exactly the git-annex content already diagnosed here as
the dominant cost. `poll` events confirmed the repo itself is static
(`added:0, removed:0` every 15 min) — this is pure item-count scale, not
churn. Full writeup: [[006]]'s and [[019-fileproviderd-runs-forever]]'s
2026-08-25 notes; a previously-unfiled side issue (permanent `update-item`/
itemNotFound retries on the `.metadata_never_index` sentinels themselves)
is now [[058-metadata-never-index-update-item-retry-storm]].

**Next step: fix 048.** 049/053's sentinel tactics are confirmed-shipped but,
per their own write-ups, only ever reduced Spotlight's follow-on content
analysis — never the enumeration cost, which is what's dominating today.
048 (`.snapshots/` off-by-default, explicit separate domain) is the only
proposed fix that actually shrinks the walked item count, and it's still
`status: backlog`. Recommend picking it up before 050/051/052/054.

---

**Read this first if picking up after a reboot or a fresh session.** Working
status note, not permanent — safe to delete once the experiment below is
resolved. Cross-reference: `prompts/046`-`053` (fix history), `prompts/048`,
`049` (Spotlight/`.snapshots`/`.git` investigation).

## State as of 2026-08-18 ~11:15AM — experiment resumed post-reboot

Reboot completed 11:05AM. Confirmed no stray KopiaBrowser/Provider.appex
process beforehand. Re-added the domain fresh:
`open .../KopiaBrowser.app --args --add-domain Archive "rjkroege@adaskin:/a"`
— **new domain UUID: `3F087B9B-21C7-4078-A3F8-C3601C79A6D4`** (the old
`AC0B99BD` one from before the reboot is gone for good, don't reuse it).

Baseline (~2-3 min after domain add, two dumps taken ~90s apart): reconciliation
flat at **68 entries** both times, `stream reset: no`, quiet
`item.get`/`dir.enumerate`/small `drain` batches in `extension-stderr.log`.
One `itemNotFound(.snapshots)` retry (fileID for `.snapshots` root, count:4,
backing off) seen in both dumps without multiplying — read as a normal
one-off race from the domain being brand new, not evidence of the storm
mechanism; worth re-checking if it ever does multiply.

**Automated watch running in this session**: a background Monitor task
(`monitor_storm.sh` in this session's scratchpad) dumps the domain every 25
minutes, greps `reconciliation (N entries)` / `stream reset` / `itemNotFound`
count out of the dump, and emits one line per check. This only lives inside
the current Claude Code session — **a fresh session will need to re-arm it**
(script is scratchpad-local, i.e. gone once this session ends). If picking up
fresh: re-check current reconciliation count via
`fileproviderctl dump 3F087B9B-21C7-4078-A3F8-C3601C79A6D4` (60-600s
timeout wrapper needed, see below) and decide whether to keep watching or
the storm already recurred while unattended.

## Checkpoint: 24+ hours, no storm recurrence (2026-08-19 ~10:30AM)

Domain `3F087B9B-21C7-4078-A3F8-C3601C79A6D4` has now run ~23.5 hours since
the fresh re-add with **no storm recurrence**, despite real load:

- Ongoing individual file/dir deletes and renames throughout the day (user's
  normal usage), each producing the expected bump-then-settle reconciliation
  pattern, never sustained growth.
- **A bulk-delete script run 2026-08-19 ~05:50-05:57AM** — the best stress
  test so far. `fileproviderd` (not our extension — Provider.appex stayed at
  ~3% CPU throughout) hit **81% CPU**, `sample`'d live showing real
  `sqlite3BtreeDelete` work with actual disk writes (`guarded_pwrite_np`) on
  its own tracking DB, i.e. genuine bookkeeping proportional to the delete
  burst — not a stuck retry loop. Reconciliation climbed 884→1303 while the
  script ran. **The moment the script finished, CPU dropped to 0% within
  seconds** (process went `R`→`S`) and reconciliation drained 1303→947→935
  over the next few minutes, then stayed flat. `stream reset` was `no`
  throughout — never flipped to `yes` the way the real 2026-08-17 storm did.
  This is the clearest evidence yet that **bulk deletes alone, even ones
  that visibly peg fileproviderd's CPU, are not sufficient to reproduce the
  storm** — something else about the original incident (git-annex
  `.git/annex/objects/` fan-out under `.snapshots/` combined with Spotlight
  indexing, per 048's diagnosis) is the actual missing ingredient, not mere
  delete volume.
- Current reconciliation count as of the last check: **1253, flat**
  (unchanged across 4 consecutive 25-min checks). `itemNotFound` steady at
  210 (all but the one known `.snapshots`-materialization entry are
  `expired`, i.e. resolved, not actively retrying).
- The persistent `.snapshots` `itemNotFound` floor (see below) is unrelated
  to any of this activity and has not changed in kind — still stuck, still
  just backing off, never escalating.

**New finding from this investigation**: a brand-new domain's `.snapshots`
directory never successfully materializes (`itemNotFound`, permanent
retry-with-backoff, never recovers) — this is a live, present-tense bug,
independent of the storm. Written up as
[[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]], an
alternative to 048 that deletes `.snapshots/` entirely rather than scoping
it. See `prompts/054-*.md` and the cross-reference added to `prompts/048-*.md`.

### Update 2026-08-20 ~05:30AM: organic EISDIR recurrence, contained cleanly

At 05:22:18-05:24:54, the exact same two files that triggered 053 in the
first place recurred organically: `Alfred.alfredpreferences` and
`Dash.dashsync` (both real macOS app-support **directories** with
file-like dot-extensions, under `parent="i22712"`) hit `item.create failed:
... is a directory` — same error, same two filenames as the 2026-08-17
pre-fix log. This time: 16 attempts total over ~2.5 minutes with visibly
*growing* backoff (seconds → tens of seconds → ~78s apart), then **stopped
cleanly** — no further occurrences, `fileproviderd` CPU back to 0%,
reconciliation count settled (grew +543 total across this window, mixed
with unrelated normal activity — nowhere near storm scale). Read as a live,
organic confirmation that 053's permanent-classification fix is working:
the trigger condition itself isn't fixed (those two items will likely never
successfully sync — they're directories masquerading as files) but it no
longer compounds into runaway retry growth the way it did pre-fix. Not
urgent, but worth a narrow follow-up issue if this class of "extension-name
directory" recurs elsewhere.

**Assessment**: given 24 hours including a deliberate bulk-delete stress
test produced no recurrence, this specific re-add-fresh-and-watch
experiment is trending toward "053's fix + the live-tree `.git` sentinel
generalization actually worked" rather than "just hasn't happened yet."
Recommend: either keep the background watch running longer (multi-day) for
higher confidence, or consider the experiment provisionally concluded and
move on to picking up the backlog (050/051/052/054) — user's call.

## What to tell a fresh session to read

In order: `prompts/always.md`, `prompts/design.md` (architecture), then
`prompts/runbook.md` (build/ops/recovery commands), then this file, then
`prompts/053-eisdir-contentpath-retry-storm.md` (most recent fix, deployed
this session) and `prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md`
(the `.git`-sentinel generalization landed today isn't yet written up as its
own issue — see "Not yet filed" below).

## State as of 2026-08-18 ~10:57AM (this note's write time)

- **KopiaBrowser.app: not running.** Quit deliberately.
- **Domain removed**: `AC0B99BD-5F44-4A1E-9D6A-A10C71E33476` (the
  `rjkroege@adaskin:/a` / "Archive" domain) was removed via
  `open KopiaBrowser.app --args --remove-domain-id AC0B99BD-5F44-4A1E-9D6A-A10C71E33476`.
  Confirmed via unified log: `CoreSpotlight delete-domains` fired. No
  `Provider.appex` process running afterward.
- **`fileproviderd` restarted** as a side effect (new PID, matches the
  pattern seen every time KopiaBrowser quits/relaunches — not something we
  do deliberately, just an observed consequence).
- **git**: clean, nothing pending. Latest relevant commit `3ab2a2c5`
  ("classify EISDIR content-path failures as permanent; extend
  .metadata_never_index to every .git directory" — prompts/053 fix +
  live-tree `.git` sentinel generalization). Built and deployed this
  session (05:20AM redeploy).
- **The user is about to reboot** to install pending software updates
  (unrelated to this investigation, just needs to happen). Will restart
  Claude Code afterward with this file as the starting point.

## The experiment in progress (why the domain is removed)

User's hypothesis: reconciliation storms may be caused by KopiaBrowser
returning invalid data, made worse by significant state that persists
*across reloads* of the extension (not just within one run). Test: remove
the domain entirely (not just quit the app) so no domain-scoped state
survives, reboot (clears everything else — fileproviderd, caches, etc.),
then re-add the domain fresh and **watch closely** for the storm to
recur. If/when it does, review KopiaBrowser's own action log around that
moment carefully and speculate on a specific mechanism — don't just
re-conclude "Spotlight/git-annex" reflexively; look at what *our* code
specifically did right before/during the recurrence.

### Steps for the next session, in order

1. Confirm no stray KopiaBrowser/Provider.appex process from before reboot
   (should be moot after a real reboot, but check).
2. Re-add the domain fresh:
   `open /Users/rjkroege/tools/kopiabrowser/app/build/Debug/KopiaBrowser.app --args --add-domain Archive "rjkroege@adaskin:/a"`
   — this mints a **new** domain UUID (the old `AC0B99BD` one is gone for
   good, don't reuse it in monitoring commands).
3. Watch `extension-stderr.log`
   (`~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/logs/extension-stderr.log`)
   and periodic `fileproviderctl dump` (see caveat below) for the
   reconciliation-entry count and `pending-indexable-count` climbing the
   way they did overnight 2026-08-17→18 (156K→460K+ reconciliation entries,
   0→490K pending-indexable).
4. **The moment growth resumes**, stop and read back through
   `extension-stderr.log` for exactly what KopiaBrowser did in the window
   just before — item.create/modify/delete calls, poll/rebase activity,
   anything unusual — and reason about *why*, rather than assuming it's the
   same git-annex/Spotlight mechanism as before. That reasoning is the
   actual point of this experiment.

## Key findings from this session (context for the review above)

- **053's fixes (EISDIR permanent-failure classification + generalized
  `.metadata_never_index` sentinel to every `.git` dir, live and
  historical) were deployed 05:20AM and appear to have worked**: by the
  final `fileproviderctl dump` before removal (~10:53AM), the indexing
  backlog had fully drained — `pending-indexable-count` went
  490,839 → 328,167 → **1**, and the reconciliation count had gone
  completely flat at 475,745 for 3.5+ hours (was still climbing before the
  fixes). `stream reset` still read `yes` at that final check, but per
  this session's own established lesson, that flag is not fully trusted in
  isolation — treat the backlog-size trend as the primary signal.
- **Diagnosed via `sample`, not just log-watching**: `sample <fileproviderd-pid> 5 -file out.txt`
  showed the daemon spending virtually 100% of one thread's time inside its
  own per-domain SQLite database (`org.liqui.kopiabrowser.provider/…:
  database` serial dispatch queue), deep in `sqlite3_step`/B-tree
  traversal with real disk I/O (hundreds of `pread` calls in 5s) — not our
  extension code, not a live kopia repo call. This is the technique to
  reach for again if the storm recurs and CPU-only monitoring isn't enough.
- **`fileproviderctl dump` reliably times out under load** — it needed a
  manual 60-600s background-wait wrapper (no `timeout`/`gtimeout` binary
  installed on this Mac) rather than trusting the default invocation to
  return. See `monitor_postdeploy2.sh` pattern below if resuming scripted
  monitoring.
- **WAL file size (not mtime) is the reliable "is it actually doing
  something" signal** when `dump` won't respond: checked
  `~/Library/Application Support/FileProvider/<extension-instance-uuid>/database/db-wal`
  size twice ~30s apart and saw real growth (2.7MB→9.2MB) — confirms active
  writes even when the diagnostic tool itself is stuck. The instance-UUID
  directory changes per extension relaunch; find it fresh via
  `ls -la "~/Library/Application Support/FileProvider/"` (the two
  hex-UUID-named top-level dirs, not the bundle-ID-named ones).
- **Last real content actually pushed to the repo before removal**: diffed
  kopia's last two real snapshots (`k87960d8ea01d6bff9a62b76c29ee6402` →
  `kbd343db83fab6cdda28205ea773ac25d`, 06:28→08:53) — a single `.DS_Store`
  deletion, 12KB. Nothing large or suspicious. Doesn't rule out the user's
  "invalid data" hypothesis (that's about internal reconciliation
  bookkeeping, not repo content per se) but worth having on record.
- Full incident/root-cause history (git-annex `.git/annex/objects/`
  fan-out under both `.snapshots/` and the live tree, the two 053 bugs,
  etc.) is in `prompts/046` through `053` — read those rather than
  duplicating here.

## Not yet filed as its own issue

Today's `.metadata_never_index` generalization from `.snapshots`-only to
every live+historical `.git` directory landed as part of the same commit as
053 (`gokopiafp/session/snapshots.go`: `neverIndexSentinelIDFor`/
`isNeverIndexSentinelID`, `gokopiafp/session/ops.go` live-tree wiring) but
was never given its own `prompts/0NN` file — it rode along in 053's commit
message. Low-priority cleanup: split it out or at least cross-reference it
from 049 if picking up housekeeping later.

## Remaining backlog (unchanged from before this session, still true)

- **050** (high) — seed the prefetch cache from the delta file on commit
  instead of deleting it (avoids the redundant upload-then-immediately-
  redownload pattern found live 2026-08-17).
- **051** (low, follow-up to 050) — skip indexing/prefetch for
  `.kopiaignore`-excluded files.
- **048** (high — **NEXT, per 2026-08-25 update above**) — make
  `.snapshots/` off-by-default / separate domain. Bigger structural fix;
  note from 2026-08-17 investigation that the *live* tree's own git-annex
  content turned out to matter at least as much as `.snapshots`, so 048
  alone wouldn't have been sufficient even before today's live-tree
  sentinel fix — but 049/053's sentinel-only mitigations, now confirmed
  live, don't touch the enumeration-cost root cause either, and 048 is the
  only proposed fix that would.
- **054** (high, NEW 2026-08-18) — alternative to 048: delete `.snapshots/`
  entirely, replace with an on-demand "Restore from…" that mounts one
  chosen manifest as its own ephemeral read-only domain. Written up after
  today's storm-recurrence baseline dump showed a brand-new domain gets a
  permanently-stuck `.snapshots` `itemNotFound` (never materializes, never
  recovers) — a live bug on top of 048's original indexing-cost argument.
  048 and 054 solve the same problem differently; pick one, don't do both.
- **052** (medium, unrelated to the storm) — filesystem perf benchmark,
  not started.
