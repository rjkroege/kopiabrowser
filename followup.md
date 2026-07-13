# KopiaBrowser follow-up: Finder UX & connect polish

Design proposal for the next work phase, layered on the shipped P0–P8 build
(`design.md`). These five features are **Finder-integration and app-UI polish**;
none needs a kopia-subtree change, and the heaviest (P4) is the only one with an
unresolved mechanism question — flagged inline with ❓ for sign-off.

> **Numbering note.** The P0–P4 below are *local to this follow-up phase* and are
> unrelated to `design.md`'s P0–P8 (which are all `*(done)*`). Where this document
> says "P7" etc. unqualified, it means the original build phase.

## Preamble (applies to every implementation prompt)

> Repo: `/Users/rjkroege/tools/kopiabrowser`. Use `ugrep` for code search. For
> all Go commands set `GOMODCACHE=/Users/rjkroege/.go-mod`. The kopia library
> lives in the `kopia/` git subtree (branch lineage `better-storj`); never
> modify `fruitbasket-example/`; any change under `kopia/` must be its own
> commit, separate from commits touching the rest of the tree. Read `design.md`
> first. If your change adds or moves a log, store, stat, or debugging tool,
> update `runbook.md` (and any script it references) in the same change.

## Grounding facts (verified against the current tree)

- The extension already implements `NSFileProviderCustomAction`
  (`Extension.swift:324` `performAction`) and ships two actions in
  `Provider/Info.plist` (`FetchNow`, `SnapshotNow`). A third action is a
  copy-paste of that pattern — new Info.plist entry + a new `case` — not new
  machinery.
- `fetchContents`/`fetchPartialContents` already return a `Progress` with
  `totalUnitCount = size` and stream through `session.read(…, progress:)`
  (`Extension.swift:164`, `:200`). Finder's per-file download indicator is
  driven by exactly this object; P1 is largely *verify + tune*, not *build*.
- The Go `item.get` response already carries `Dirty bool`
  (`gokopiafp/session/ops.go:27`, `:41`) and the Swift `FFIItem` already
  decodes `dirty` (`KopiaFFI.swift:139`). The "pending upload" state (P2) is
  therefore **already at the Swift boundary** — only the `Item` →
  `isUploaded`/`isUploading` mapping is missing.
- `handleGoEvent` already re-signals the working set on `snapshot.completed`
  (`Extension.swift:56`), so any per-item badge cleared by a completed snapshot
  refreshes without new event plumbing.
- The app UI (`ContentView.swift`) is a single `Form` with four creation
  `Section`s (filesystem-create, existing-config, **token**, add-domain) above a
  Domains list + status line. `DomainModel` exposes `connect`,
  `requestImportConfig`, `requestImportToken`, `addDomain`, and the
  `pendingSwitch` gate.
- `NSFileProviderManager(for: domain)` is already used throughout; it also
  vends `evictItem(identifier:completionHandler:)` (P0) and
  `signalEnumerator` (already used).

---

## P0 — Finder "Remove Download" (de-reify materialized files)

**Goal.** A right-click entry in Finder, inside a KopiaBrowser domain, that
evicts the selected item(s) — turning materialized files back into dataless
placeholders and reclaiming local disk, while leaving the repository untouched.

> **RESOLUTION (shipped).** Route 2 (system-native) won. A custom action was
> built first, but the real blocker was that materialized files were
> non-evictable (no content policy) — fixing that (`Item.contentPolicy =
> .downloadLazily`, plus `isUploaded=false` on dirty items so un-snapshotted
> edits are never purged) makes Finder's **built-in** "Remove Download" appear
> with its native icon and native recursive behavior. The custom action was
> then **removed**: Info.plist actions can't carry an icon, so the native item
> is strictly better. What remains from P0 is the content-policy + eviction-
> safety work (pinned by `eviction_test.go` / `EvictionSafetyTests.swift`); the
> mechanism discussion below is retained for history.

**Mechanism (historical — see RESOLUTION above).** Two routes existed:

1. **Custom action (recommended, reliable).** Add a third
   `NSExtensionFileProviderActions` entry
   `org.liqui.kopiabrowser.action.RemoveDownload` to `Provider/Info.plist`, and a
   `case` in `performAction` that, for each identifier, calls
   `NSFileProviderManager(for: domain)?.evictItem(identifier:completionHandler:)`.
   This mirrors the existing `FetchNow`/`SnapshotNow` actions exactly and is
   fully under our control.
2. **System-native.** For a replicated provider, Finder *may* already offer
   "Remove Download" on materialized items without extension code. This is
   version- and state-dependent and not guaranteed to appear; we treat it as a
   bonus, not the design.

**Activation rule.** Unlike the existing two actions (scoped to the root
container), Remove Download must activate on the *selected* items and only when
at least one is a materialized, non-historical file. Use a `SUBQUERY` over
`fileProviderItems` matching non-root identifiers; the handler additionally
skips `.snapshots/` items (they were never separately downloaded in a way worth
evicting) and reports per-item errors without failing the whole batch.

**Design.**
- `performAction` iterates identifiers, calling `evictItem` on each; aggregates
  errors (best-effort: one failure does not abort the rest); logs an
  `extLog.info` count.
- Eviction is a no-op on already-dataless items, so double-invoke is safe.
- No Go/FFI change: eviction is a pure FileProvider operation on state the
  *system* owns; the extension never had the bytes pinned.

**Folders — DECIDED: recurse.** When the selection includes a folder, Remove
Download evicts every materialized descendant (`evictItem` on a directory does
not implicitly evict children). The handler enumerates the subtree via the store
and evicts each materialized file, matching "free the space under here." Cost: a
subtree walk per invocation — acceptable for an explicit user action.

**Acceptance.** Materialize a fixture file (open it), confirm on disk it holds
bytes; right-click → Remove Download; confirm it reverts to a dataless
placeholder (`fileproviderctl dump` shows it non-materialized, `du` drops) and
the repository is unchanged. Re-opening re-fetches it.

---

## P1 — Finder circular (upload/download) progress

**Goal.** The iCloud-style pie/circular progress badge on a file while it is
downloading (reifying) or uploading, so long transfers over a network backend
(Storj/S3) are visible in Finder.

**Mechanism.** The badge is rendered by Finder from the `Progress` object the
extension returns and keeps updating:
- **Download (reify):** `fetchContents`/`fetchPartialContents` already return a
  `Progress` with `totalUnitCount = size` and increment `completedUnitCount`
  through `session.read(…, progress:)`. This is the exact hook. Work here is to
  **verify** the increments arrive at a useful granularity (the pie only moves
  as `completedUnitCount` advances) and, if `session.read` currently sets
  completion only at the end, to thread periodic progress updates from the Go
  read loop (chunk-by-chunk) so the pie animates instead of snapping 0→100%.
- **Upload:** subtle, because our snapshots are **decoupled** from Finder's
  write. When Finder writes a file, the system calls `createItem`/`modifyItem`,
  which return quickly after we copy content into the delta store — from
  Finder's point of view the "upload" is that call, and it is near-instant. The
  *real* durability event (the debounced kopia snapshot) happens out of band and
  is what P2 surfaces. So P1's "upload pie" is only meaningful for the delta-store
  copy (large local writes); the "not-yet-in-repo" state is P2's job, not a pie.

**Design.**
- Confirm/adjust the download `Progress` cadence: have the Go read path report
  bytes as it streams (the `progress` parameter already exists on
  `session.read`); ensure `completedUnitCount` is advanced per chunk, not once.
- For `createItem`/`modifyItem`, return a `Progress` sized to the source file
  and advance it during the delta-store copy if the copy is non-trivial;
  otherwise leave the current single-step completion (the copy is local and
  fast, so a pie rarely appears — acceptable).
- No new FFI symbols; at most a byte-count callback cadence tweak in
  `session.read` (already ranged and progress-aware).

**Acceptance.** Point a domain at a network backend (or throttle a filesystem
read); open a large fixture asset from Finder and observe the circular progress
fill as bytes arrive; verify via the stats log (`fetch` events) that ranged
reads correspond to the observed progress. No full materialization for a partial
preview (unchanged P5 guarantee).

---

## P2 — "Not-yet-snapshotted" (pending upload) affordance

**Goal.** A Finder indicator that a file (or its containing folder) has local
edits captured in the delta store but **not yet written to a kopia snapshot** —
the honest analogue of iCloud's "waiting to upload" badge. Because snapshots are
debounced (30 s quiet, 5 min cap; `design.md` Q7), this pending window is real
and user-visible, and today nothing shows it.

**Mechanism — nearly already wired.** `NSFileProviderItemProtocol` exposes
optional `isUploaded` / `isUploading` (and `uploadingError`). Returning
`isUploaded = false` marks an item as having local changes the provider has not
yet persisted upstream; Finder renders the pending badge. The dirty bit that
drives this already crosses the FFI (`FFIItem.dirty`), so:

- **`Item.isUploaded`** = `!(ffi.dirty ?? false)` — dirty ⇒ not uploaded. This
  is the steady pending badge across the whole debounce window.
- **`Item.isUploading` — DECIDED: spin during the active push.** In addition to
  the static pending badge, the item flips `isUploading:true` while the kopia
  snapshot is actually being written, so Finder briefly animates. This requires a
  **new `snapshot.started` Go event** (paired with the existing
  `snapshot.completed`): on start, `handleGoEvent` signals the working set so
  affected dirty items re-fetch and report `isUploading:true`; on completion the
  existing signal clears both flags. The dirty item therefore needs to know a
  push is in flight — surfaced as an `uploading bool` on the `item.get` response
  (set while the debouncer's `doSnapshot` runs), so `Item.isUploading =
  ffi.uploading ?? false`.
- **Clearing:** on `snapshot.completed`, `handleGoEvent` already signals the
  working set (`Extension.swift:56`); the system re-fetches affected items, which
  now report `dirty:false` ⇒ `isUploaded:true` and `uploading:false`, and both
  badge and spinner clear. The completion signal already exists; only the
  `snapshot.started` event is new.
- **Read-only / historical items** are never dirty, so they always report
  `isUploaded:true` — no spurious badges under `.snapshots/`.

**Folder propagation.** Finder does not automatically roll a child's pending
state up to its ancestors. If we want a folder to show pending because something
beneath it is dirty, the folder's `Item` must report `isUploaded:false` too.
The store already tracks the `modified` set; a `dir.hasDirtyDescendant(id)`
query (cheap over the `modified` bucket, which is loaded at open) can back this.
*Recommended: propagate* so a collapsed folder still signals unsaved work — but
this is the one part of P2 that needs a small Go query + FFI field
(`dirtyDescendant`), so it is called out as optional scope below.

**Design.**
- Leaf case: add `isUploaded` (from `ffi.dirty`) and `isUploading` (from a new
  `ffi.uploading`) to `Item`.
- Go: emit `snapshot.started` at the top of the debouncer's `doSnapshot`
  (`session/debounce.go:129`) and set an in-flight flag the `item.get` response
  reads as `uploading`; clear it on completion (the `snapshot.completed` path).
- Optional folder roll-up: add `HasDirtyDescendant` to the store, expose it on
  the `item.get` response as `dirtyDescendant bool`, map folder `isUploaded`
  from it.
- The `uploadingError` property can later surface a failed snapshot (e.g.
  `repo-unreachable` during push); v1 leaves it nil and relies on the stats log.

**Acceptance.** Edit a file in the mounted domain; before the debounce fires,
Finder shows the pending badge on that file (and, with roll-up, its folders);
after the snapshot completes (or a manual **Snapshot Now**), the badge clears
within the working-set sync latency (a few seconds). Verify the transition
against the `snapshot` stats event and `kvdump -item` dirty flag.

---

## P3 — Tabbed connect UI (token tab default)

**Goal.** Replace the stacked creation `Section`s with a `TabView` so the three
mutually-exclusive *ways to attach a repository* are tabs, with **"Paste a
connection token" as the default (first, selected) tab** — it is the
recommended path (`runbook.md` §8) and the least error-prone.

**Current layout.** `ContentView` `Form` has, top to bottom: (1) filesystem
create-new, (2) use-existing-config, (3) paste-token, (4) add-domain, then the
Domains list and status line.

**Tab scope — DECIDED: all four creation sections become tabs**, ordered
**Token (default) · Existing config · New filesystem repo · Add domain**. The
Domains list and status line stay always-visible below the `TabView`.

**Design.**
- Introduce a `TabView(selection:)` holding all four creation forms as tabs, the
  selection `@State` defaulting to the Token tab. Each tab keeps its own `@State`
  form fields (already separate today) and its existing button wiring
  (`requestImportToken` / `requestImportConfig` / `connect` / `addDomain`) — no
  `DomainModel` change.
- The **Add domain** tab operates on the already-attached repo, so it is only
  meaningful once a repository is connected. Disable its submit (or show a short
  "attach a repository first" hint) when no repo/domain exists yet, so the tab
  isn't a dead end on first launch.
- The `.alert("Switch repository?", …)` gate (`ContentView.swift:131`) stays at
  the view level and fires regardless of which tab initiated the import — it is
  bound to `model.pendingSwitch`, not to a section.
- The Domains list and status line render **below** the `TabView`, always
  visible, so "what's mounted" and errors are never hidden behind a tab.
- Preserve the token-field security behavior verbatim: `SecureField`, the
  "Run `kopia repository status -st`" caption, and `tokenText = ""` clear on
  submit (`ContentView.swift:59-72`) — do not regress the "never log/persist the
  token" constraint when moving it into a tab.

**Acceptance.** App launches with the Token tab selected; switching among the
four tabs shows the correct form; each attach path still works end-to-end and
still triggers the switch-confirmation when a repo is already attached; the Add
domain tab is inert (with a hint) until a repo is attached; the Domains list and
status remain visible without tab-switching.

---

## P4 — Initial-connect progress

**Goal.** When a repository is first attached, the initial open populates the
kopia metadata cache (index + manifest blobs fetched from the backend — slow on
Storj/S3). Give the user a progress affordance during that wait instead of a
frozen button.

**The hard part.** kopia's `repo.Open` and first manifest load do **not** expose
a clean, monotonic "cache warmed: X%" signal. Cache population is a side effect
of fetching index blobs on first access; there is no total-known-up-front to
divide by. So a *determinate* progress bar would be, at best, an estimate
(bytes-downloaded against a guessed total) requiring us to wrap the storage
backend to count bytes, and at worst misleading.

**Style — DECIDED: staged activity (indeterminate + stage labels).** An
indeterminate `ProgressView` with a live label walking known stages —
*"Connecting…" → "Opening repository…" → "Loading snapshot index…" → "Ready."* —
rather than a fake-percentage bar. Honest (kopia gives no reliable total), cheap,
and no storage-backend wrapping. The byte-counted determinate bar is explicitly
rejected for v1.

**Design.**
- **Async attach:** `DomainModel.connect`/`importToken`/`importConfig` must run
  the FFI open on a background queue and publish progress to a
  `@Published var connectProgress` the tabbed UI (P3) renders. Today these
  appear to run inline and only set a final status string.
- **Progress channel:** reuse the Go→Swift event callback already installed in
  the extension. For the *app* side (which also opens the repo to validate an
  import), add a lightweight `kind:"connect.stage"` event carrying a `stage`
  string emitted from the Go open path at each milestone. This is the same
  callback mechanism, just a new event kind — no new C symbol, no percentages.
- **Cancel:** wire the `ProgressView` to allow cancel (`request.cancel` op
  already exists in the FFI op table, `design.md` §3-Q2) so a wedged Storj
  connect is escapable.

**Acceptance.** Attaching a network-backed repo shows live progress (moving bar
or advancing stage labels per the chosen design) from click to browsable; the
main thread never blocks (UI stays responsive); cancel aborts a hung connect and
restores the form. A fast filesystem repo shows a brief indicator and completes.

---

## Sequencing & risk

| Feature | New FFI? | New Info.plist? | Risk | Notes |
|---------|----------|-----------------|------|-------|
| P2 pending badge (leaf) | `uploading` field | no | low | `ffi.dirty` already there; add `uploading` + `snapshot.started` |
| P0 Remove Download | no | yes (1 action) | low | clone of FetchNow; recurses into folders |
| P1 progress cadence | no | no | low | tune existing `Progress` increments |
| P3 tabbed UI | no | no | low | SwiftUI restructure only (all 4 sections) |
| P2 folder roll-up (opt.) | `dirtyDescendant` field | no | med | needs `HasDirtyDescendant` in store |
| P4 connect progress | 1 event kind | no | med | async attach + `connect.stage` events (staged, indeterminate) |

Recommended order: **P2 (leaf) → P0 → P1 → P3 → P4**, doing P3 before P4 so the
connect-progress UI has the tabbed home to live in. P2's optional folder roll-up
can follow P4 or ship with the leaf change.

## Decisions (signed off)

- **P0** — Remove Download **recurses** into a selected folder's materialized
  descendants.
- **P2** — pending items show the static "not uploaded" badge across the debounce
  window **and additionally spin** (`isUploading`) during the active snapshot
  push; this adds a `snapshot.started` Go event and an `uploading` item field.
- **P3** — **all four** creation sections become tabs (Token default); the Add
  domain tab is inert with a hint until a repo is attached; Domains list + status
  stay always-visible below.
- **P4** — **staged, indeterminate** progress with stage labels (no
  byte-counted determinate bar); async attach + a `connect.stage` event kind.
