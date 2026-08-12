# Open work

Tracking doc for fixing a performance issue in fetchPartialContents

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

### 1. RESOLVED (diagnosed) — shell ops (e.g. `tar xzf`) against a not-reified
file make progress extremely slowly.

**Diagnosed (2026-07-31):** measured live via `Extension.swift`'s
`fetchContents`/`fetchPartialContents` start/done/`elapsed_ms` logging
(the uncommitted changes referenced above — now confirmed correct and
worth committing) plus the Go-side `fetch` stats event, against a real
`tar xzf` of a de-reified 28.4 MB fixture (`pi-game-boy.tgz`) end to end:
19.7 minutes, 24.7 KB/s effective throughput, 1,793 aligned-block fetches.

**Root cause: not our code.** The kopia repo read (~8 ms median, Go side)
and the full Swift round trip (~27 ms median, item.get + scratch file +
read) together account for only ~5% of the ~659 ms average per-block cycle.
The remaining ~95% (~640 ms median, stable across the entire run) is dead
time between our `fetchPartialContents` completion and the *next* request
even arriving — i.e. it's in `fileproviderd`/the kernel's per-block
round-trip scheduling for a sequential lazily-materializing reader, outside
`Extension.swift`/`gokopiafp` entirely. Full breakdown: `perf-improvement.md`
#4.

**Proposal written, not yet implemented:** `perf-improvement.md` #4,
revised 2026-07-31 against Apple DTS guidance found in the Apple Developer
Forums thread "NSFileProviderPartialContentFetching and high-latency API
calls" (Kevin Elliott, Jan 2026). The key correction from that thread:
`fetchPartialContents`'s requested range is a *floor*, not a contract — the
completion handler is allowed to return more (up to the whole file), and the
documented pattern for exactly this situation is to background-download the
whole item to a growing scratch file and answer every request with a cheap
APFS clone of it, reporting back however much is ready. That collapses the
*number* of round trips subject to the ~640 ms external gate (rather than
just hiding the gate's latency behind each one, which is what the original
in-memory-buffer draft of #4 did). All-Swift (`DomainSession.swift`), no FFI
or Go changes; falls back to today's direct ranged read for genuinely
non-sequential access and for files over a size cap. Next step: implement +
test per that section's acceptance criteria.

