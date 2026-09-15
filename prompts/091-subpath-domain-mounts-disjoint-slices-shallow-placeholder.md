---
id: 091
title: "Sub-path domain mounts: directory-picker UI, strictly-disjoint subtree slices, and shallow-placeholder write isolation between siblings"
status: backlog
priority: high
type: feature
created: 2026-09-15
updated: 2026-09-15
tags: [domain-model, fileprovider, performance, ui, scaling, sub-path-mount]
---

## Session handoff, 2026-09-15 (read this first if resuming after a restart)

Written immediately before a deliberate assistant restart, so the next
session (this one or a fresh one) has exact state instead of having to
reconstruct it. **091 itself is untouched design work below** — nothing
implemented, no code started. The state worth knowing is all about
what's live and what's in flight on the branch that produced this issue.

**Branch**: `evict-hierarchy-proposal`, not yet merged to `main`. 8 commits
ahead: 076's proposal + implementation + two live-use fixes (prefetch-cache
wiring, concurrency cap 8→2000), then this issue (091) and its "slider"
clarification. `git log --oneline -8` from repo root shows the exact list.
Decide whether to merge/rebase onto `main` before starting new work, per
this project's usual fast-forward pattern (see earlier session history) —
not done as part of this handoff.

**Live deployment state, verified 2026-09-15 ~11:00**:
- The concurrency=2000 fix (`Extension.swift`'s `EvictHierarchy` case) is
  **already built and live** — no pending redeploy. Confirmed via `make
  app` reporting zero compile/link/codesign steps (fully cached/up to
  date) after the code change.
- `Provider.appex` is currently up (PID varies — check `ps aux | grep
  Provider.appex`) and doing **ordinary reconciliation** (`dir.enumerate`
  churn), not an eviction sweep. `fileproviderctl dump` still shows
  domain "a" `stream reset: yes` with reconciliation climbing steadily —
  the same long-running post-088 replay as the whole rest of this
  session, not a new condition.
- **The overnight `EvictHierarchy` sweep (8 items, 100,000+ resolved
  candidates, started ~20:16 on 09-14) was aborted non-gracefully**, not
  completed and not paused. Cause: an accidental `make app` run (for the
  concurrency-cap fix) while `Provider.appex` was actively serving that
  sweep — confirmed via the `"reason: extension was unregistered"` crash
  signature at 06:08:17 on 09-15, the same signature as the original 088
  incident. Whatever that sweep had already evicted stays evicted;
  nothing about it will resume on its own. If exercising the new
  concurrency=2000 behavior for real is wanted, re-select a large
  directory and click "Evict Downloaded Files" again from scratch.
- **Cleanup performed as part of this handoff**: a diagnostic `log
  stream` capture (started to catch the `EvictHierarchy` invocation live,
  `/tmp/evict_live_capture.log`) was left running for ~15 hours and grew
  to **12.3GB** before being noticed. Killed and deleted just now. If a
  future session needs the same live-capture technique again (see
  `076`'s "Live use findings" section for why `log show` alone is
  unreliable for this), remember to stop it once its diagnostic purpose
  is served — don't let it run unattended.

**Known open follow-up, not fixed**: `076`'s "still open" note —
`Extension.swift`'s `evictionQueue` is a **serial** `DispatchQueue`; a
second `EvictHierarchy` invocation while one is already running queues
silently behind it, with no user-visible feedback. This is exactly what
produced the "did it even do anything" confusion during live testing
that this whole investigation started from. Not fixed this session;
`076` has the full write-up.

**091 itself (this issue)**: pure proposal, nothing started. Whoever
picks it up next should read `083-domain-slicing-ui-and-system-support`
in full first (091's own Notes section says so already) before writing
any code.

## Goal

Let a user mount a *subpath* of a kopia source as its own FileProvider
domain, instead of always mounting the entire source — so `fileproviderd`
only has to reconcile/index the subtree actually in use, not the whole
(potentially multi-million-item) source. Concretely:

- A button that opens a directory picker scoped to a connected source,
  populated from the kopia cache on demand (not an upfront full-tree
  walk) — replacing (or standing alongside) the existing per-source
  "Mount read-write" switch (`SnapshotPickerView.swift:277`,
  `Toggle(..., isOn: readWriteBinding(row)).toggleStyle(.switch)`), which
  today is strictly all-or-nothing: flipping it on mounts the *entire*
  source as one domain. The button gives a second path for "mount
  something from this source" that scopes to a subpath instead of the
  whole thing.
- The picked subtree mounts as its own domain.
- Multiple subtree mounts of the same source are allowed, but must be
  **strictly disjoint** — no two mounted subtrees where one contains the
  other or they share any path prefix.
- When domain A (one subtree) has in-flight local edits being pushed to
  the repository, and domain B (a disjoint sibling subtree of the same
  source) needs to write its own snapshot, B must not read or wait on A's
  in-flight state — B references A's portion of the tree via a "shallow
  placeholder" pinned to A's last *already-committed* state, not
  whatever A currently has in flight.

## Context

**This is this session's own live pain, not a hypothetical.** The whole
motivation is fresh: hours spent this session on `fileproviderd`'s
reconciliation cost scaling with domain "a"'s ~6.2M-item size (087's
RunningBoard/relaunch-cadence finding, 006's dispatch-cadence data
showing `fileproviderd`'s own external pacing dominating by orders of
magnitude, and — most recently — a bulk `EvictHierarchy` sweep
([[076-evict-partially-materialized-directory-hierarchy]]) that took
9.5+ hours to work through 100,000+ candidates in one selection, entirely
because the domain it's scoped against is enormous). None of that is
fixable from KopiaBrowser's side by making our own code faster — it's
structurally a function of *how many items one domain tracks*.

**Directly inspired by a sibling project's already-working mount syntax.**
`../kopiaserver/prompts/022-domain-id-registry.md` (a separate,
FSKit-based exploration project — see
[[084-consider-abandoning-fileprovider]]'s resolution: KopiaBrowser stays
FileProvider-based, `kopiaserver` is where FSKit alternatives get tried)
already has a working `user@host:/domain-id/[snapshot-id/]subpath` mount
syntax — i.e., mounting an arbitrary subpath of a source is already a
solved, shipped concept one project over, just via a completely different
macOS integration mechanism (FSKit's `mount(8)`-driven resource spec
parsing, not a FileProvider `NSFileProviderDomain` per subtree). This
issue is *not* proposing to reuse any of that code — FSKit and
FileProvider are unrelated APIs — only citing it as proof the underlying
idea (a source is addressable by subpath, not just as a whole) is sound
and already validated in the other project's design.

**This is an elaboration of, not a replacement for,
[[083-domain-slicing-ui-and-system-support]].** 083 already established
the core thesis (per-domain item count is the real cost driver, backed by
079/080/081's measurements) and asked five open design questions (A-E:
data model, Go-side scoping, UI, sizing guidance, overlap handling). This
issue answers/sharpens several of those with concrete decisions this
session's direct instructions settled:

- **083's Task E (overlap handling) is resolved**: strictly disjoint only,
  no overlap-conflict machinery needed — 083's option (a), "an explicit
  rule preventing overlapping slices at creation time." Simpler than 083
  left it, deliberately.
- **083's Task C (UI)** gets a concrete shape: a button + directory
  picker, populated from the kopia cache on demand, not a general
  tree-browsing view. "Keep it simple" per direct instruction — don't
  build more UI than a flat/lazy directory listing needs.
- **New territory 083 didn't cover at all**: the write-isolation
  mechanism between disjoint sibling domains (the "shallow placeholder"
  idea below) — 083's Task E only posed "what happens on a write to the
  overlapping region," which doesn't apply once overlap is disallowed by
  construction; this issue's write-isolation question is about
  *disjoint* siblings that still share a common parent tree, a distinct
  problem 083 never reached.

Whoever picks this up should read 083 in full first — this issue doesn't
repeat its Task A (data model) or Task B (Go/session-side root-resolution
scoping) sections, which still apply unchanged.

## Task

### 1. UI: button + on-demand directory picker

Precedent already exists for a native picker in this codebase —
`PutBackView.swift`'s `NSOpenPanel` (`canChooseDirectories = true`,
rooted at a resolved path) is the closest existing pattern, though that
one picks a *local* destination directory, not a path inside a remote
kopia source. For a kopia-source-rooted picker, `NSOpenPanel` itself
doesn't apply (nothing local to browse) — build a lightweight custom
list/outline view instead, backed by a new lazy "list children of this
path in the source's latest snapshot" call. This is **not** the same as
083's Task C assumption of reusing the existing `dir.enumerate` FFI op:
that op needs an already-open `DomainSession` for an already-mounted
domain, but subpath picking happens *before* a domain exists (you're
choosing what to scope a not-yet-created domain to). Needs a new,
narrower Go-side op — reading the latest manifest's tree and listing one
directory's immediate children, using kopia's already-connected
repo/local-cache handle, not requiring a full domain/store/session. Keep
it lazy (expand one directory level at a time, on demand, as the user
drills down) — no upfront full-tree walk, matching "keep it simple."

### 2. Data model: subpath-scoped `DomainConfig`

Per 083's Task A (still open, still needs a representation decision):
extend `DomainConfig` (`app/Shared/SharedConstants.swift:103`) with an
optional subpath anchor. Suggest deciding this issue's own scope: a
plain relative path string is simplest and matches how the directory
picker in Task 1 naturally produces its result; a manifest-anchored
`ObjectID` (more robust to upstream renames, matching how
`pinnedManifestID` already anchors a domain to a historical manifest) is
more robust but adds complexity 083 flagged as an open trade-off. Given
"keep it simple" is this issue's own explicit instruction, default to the
plain-path representation unless whoever implements this finds a
concrete reason it breaks down.

### 3. Enforce strict disjointness at creation time

When creating a new subpath-scoped domain, check its chosen subpath
against every other domain already scoped to the *same* underlying
`source` (full-source domains and other subpath domains alike): reject
creation if the new subpath is a prefix of, is prefixed by, or equals any
existing one. A full-source domain (no subpath) and any subpath domain of
the same source are trivially overlapping (the full-source domain
contains everything) — decide whether that combination is simply
disallowed outright (simplest) or requires the full-source domain to be
removed first. Surface the rejection clearly in the picker UI (Task 1),
not just as a validation error after the fact.

### 4. Shallow-placeholder write isolation between disjoint siblings

The genuinely new mechanism this issue introduces. Needs careful design,
not just implementation — write up the design before coding it (matching
083's own "this is under-specified by design" posture for its hardest
question).

**The problem**: if two disjoint subtree domains A (`/foo/A`) and B
(`/foo/B`) are slices of the same parent source tree, and a kopia
snapshot is fundamentally a tree rooted at the *source's* root (not at
each slice's own root) — then when B commits a new snapshot for its own
edits, that snapshot still needs *some* representation of `/foo/A`'s
content, since a directory-tree snapshot can't have a hole where a
sibling subtree used to be. B's own store only knows about `/foo/B` —
it has no live view of what's currently under `/foo/A`.

**The proposed shape of the fix**: B's snapshot commit references
`/foo/A`'s portion of the tree via whatever ObjectID A's *own* domain
last successfully committed — treated as an opaque, unexpanded reference,
exactly the way kopia's existing incremental-snapshot machinery already
reuses an unchanged subtree's prior `ObjectID` without re-walking it
(the `files_reused` vs. `files_hashed` split already visible in this
project's own `stats snapshot` events). Critically: B must use A's
*last-committed* ObjectID, never A's in-flight/uncommitted draft state —
if A is mid-upload when B commits, B still references A's state from
*before* that upload started. This means:

- B never needs to read A's local store/delta state at all — only A's
  already-durable, already-in-the-repository manifest history (something
  any domain can already read read-only, same as
  [[061-single-file-source-put-back-workaround]]'s historical-manifest
  reads).
- A's own in-flight upload proceeds independently; when it completes, a
  *later* snapshot from either A or B would then be able to reference
  A's newly-committed state (B is only ever "one commit stale" relative
  to A's own not-yet-committed work, never blocked by it).
- No cross-domain locking or coordination needed at write time, since
  the reference is always to something already durable, never something
  moving.

**Cross-reference**: this is a different problem from 046/047's
single-writer-actor/lineage-tombstone machinery, which solves *concurrent
writers to the same path*. This is *disjoint* writers to sibling paths
under one shared, un-owned-by-anyone parent — closer in shape to how a
git subtree merge references a sibling subtree's last-known commit than
to a write-conflict scenario. Don't assume 046/047's machinery reuses
directly; check whether it does once the design is worked out, don't
default to reusing it just because it's adjacent.

**Open question, needs a decision before implementation**: when a domain
is scoped to a subpath, does its own kopia snapshot lineage represent the
*whole source* (with siblings referenced as shallow placeholders, per
above) or *just its own subpath* as an independent snapshot root? The
above assumes the former (one shared snapshot lineage, sliced into
domains) because that's what makes "shallow placeholder" a meaningful
concept — if each subpath domain instead had its own fully independent
snapshot lineage rooted at its own subpath, there would be nothing to
coordinate at all (this is worth confirming isn't the simpler answer
before building the shallow-placeholder machinery — it may be that
independent per-slice snapshot lineages are actually sufficient and this
whole Task 4 is unnecessary complexity for a problem that doesn't exist
under that model).

## Acceptance criteria

- A user can pick a subpath of a connected source via the new directory
  picker (populated lazily/on demand, no full-tree walk) and mount it as
  its own domain.
- Creating a second domain whose subpath overlaps (contains, is
  contained by, or equals) an existing domain's subpath on the same
  source is rejected at creation time, with a clear reason shown in the
  picker UI.
- That domain's real `fileproviderd`-tracked item count (080's SQL
  technique) is verified to be bounded to roughly the subtree's actual
  size, not the whole source's — this is the entire point, so it must be
  directly measured, not assumed.
- Task 4's open question (shared vs. independent snapshot lineage per
  slice) has an explicit answer, recorded here, before any
  shallow-placeholder code is written — don't build coordination
  machinery for a problem that might not exist under the simpler model.
- If shallow-placeholder write isolation is needed: a live test with two
  disjoint sibling domains, one committing a snapshot while the other has
  a genuinely in-flight (not-yet-committed) local edit, confirms the
  first domain's commit succeeds without blocking on or reading the
  second's uncommitted state.

## Notes

- **"The slider" confirmed**: not a literal `Slider` control — a
  `Toggle` styled `.switch` (a radio-button-shaped control with a sliding
  visual affordance). `SnapshotPickerView.swift:277`'s per-source "Mount
  read-write" toggle (and its sibling at :296, per-snapshot "Mount
  read-only") are the ones meant — see Task 1 above.
- This is a **backlog** feature/design item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Read [[083-domain-slicing-ui-and-system-support]] in full first — this
  issue assumes and builds on its Tasks A and B, only elaborating C and
  E and adding Task 4 (shallow placeholder) as new scope. Consider
  whether these two issues should be merged once 083's Task A/B design
  questions are actually answered, rather than tracked as two separate
  backlog items indefinitely.
- Ghost-domain lifecycle discipline (083's own closing note) applies
  doubly here: subpath slicing means potentially many more domains per
  source over a project's lifetime than whole-source mounting ever did —
  removal/cleanup UX (070/071's `--remove-domain-id` machinery) needs to
  stay a first-class part of whatever UI Task 1 builds, not an
  afterthought.
