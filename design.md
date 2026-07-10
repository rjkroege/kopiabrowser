# KopiaBrowser: macOS FileProvider app backed by a Kopia repository

Status: **draft for iteration** — open questions are marked ❓ and collected in
[Open questions](#open-questions). Sub-agent prompts are at the end.

## 1. Goal

- A macOS app + FileProvider extension that mounts a Kopia snapshot source as a
  location in Finder.
- Files are materialized ("reified") on demand from the Kopia repository.
- Local edits are captured and turned into new Kopia snapshots, cheaply, by
  reusing Kopia's shallow-restore machinery so unchanged files are never re-hashed.
- Must support Storj-backed repositories (hence the `better-storj` kopia subtree,
  already present at `kopia/`).

## 2. Findings from code survey (grounding facts)

These are verified against the code in this repo and shape the design:

- **fruitbasket-example** implements `NSFileProviderReplicatedExtension`
  (`Extension/Extension.swift`): the contract is `item(for:)`, `fetchContents(for:)`,
  `createItem(basedOn:)`, `modifyItem(_:)`, `deleteItem(identifier:)`,
  `enumerator(for:request:)`, plus enumerators with sync anchors
  (`Extension/Enumerator.swift`). It is layered as: macOS app (domain management) →
  `Extension.framework` (logic, unit-testable) → `Provider` appex stub → talks to
  a toy HTTP `Server`. We replace the `Server`/`DomainService` layer with calls
  into a Go library.
- **Crucial FileProvider fact**: with `NSFileProviderReplicatedExtension`, the
  *system* (fileproviderd) owns and manages the on-disk tree of placeholders and
  materialized files. The extension never writes into that tree directly; it only
  answers metadata/content requests and observes changes. This constrains the
  ".kopia-entry inside in-filesystem placeholders" idea — see §5.
- **Kopia shallow restore** (`fs/localfs/shallowentry.go`, `shallow_fs.go`,
  `snapshot/restore/shallow_fs_output.go`): a placeholder is a file
  `<name>.kopia-entry` whose contents are the JSON encoding of a
  `snapshot.DirEntry` (name, type, mode, size, mtime, owner, **ObjectID**). That
  is the *entire* metadata payload — small, self-contained, trivially storable
  anywhere.
- **Snapshot-time reuse hook** (`snapshot/snapshotfs/upload.go:146` and the
  directory analog): during upload, any `fs.File`/`fs.Directory` that implements
  `snapshot.HasDirEntryOrNil` (`snapshot/manifest.go:150`) and returns a non-nil
  `DirEntry` is **short-circuited**: kopia verifies the ObjectID exists
  (`repo.VerifyObject`) and reuses the entry without reading or hashing content.
  This is the mechanism that makes "snapshot of a mostly-unchanged tree" nearly
  free, and it is *already generic* — it does not require on-disk `.kopia-entry`
  files, only an `fs.Entry` implementation that can produce a `DirEntry`.
- **`fs/virtualfs`** provides an in-memory `fs.Directory`/`fs.Entry`
  implementation we can extend for the delta-overlay filesystem.
- **Repo API surface used by the CLI**: `repo.Connect` / `repo.Open`
  (`repo/open.go:92`), `snapshot.ListSnapshots`, `snapshotfs.SnapshotRoot` /
  `EntryFromDirEntry` for lazy tree walking, `snapshotfs.NewUploader(...).Upload(...)`,
  `restore.Entry` for materialization. All are exported packages; we should not
  need CLI code, only the same libraries the CLI uses.

## 3. Architecture overview

```
┌────────────────────────────────────────────────────────┐
│ KopiaBrowser.app (Swift, minimal UI)                   │
│  - add/remove NSFileProviderDomain                     │
│  - repo connect UI (path/bucket, password → Keychain)  │
├────────────────────────────────────────────────────────┤
│ Provider.appex → KopiaExtension.framework (Swift)      │
│  - NSFileProviderReplicatedExtension impl              │
│  - NSFileProviderEnumerator impls                      │
│  - Item: DirEntry → NSFileProviderItem mapping         │
│        │  C FFI (cgo c-archive, JSON messages)         │
│  ┌─────▼──────────────────────────────────────┐        │
│  │ libkopiafp.a (Go, new code + kopia subtree)│        │
│  │  - repo open/close, snapshot listing       │        │
│  │  - lazy tree walk → DirEntry JSON           │        │
│  │  - content reads (reify, ranged)            │        │
│  │  - delta store + virtualfs overlay          │        │
│  │  - snapshot creation (HasDirEntryOrNil)     │        │
│  └─────────────────────┬──────────────────────┘        │
└────────────────────────┼───────────────────────────────┘
                         ▼
              Kopia repository (filesystem / Storj / …)
```

- New code lives in:
  - `gokopiafp/` — Go library (module) importing `github.com/kopia/kopia` from
    the subtree via a `replace` directive (`replace github.com/kopia/kopia => ../kopia`).
  - `app/` — Xcode project: app target, `Provider` appex stub, `KopiaExtension`
    framework. Modeled on fruitbasket structure but written fresh and minimal;
    `fruitbasket-example/` is never modified.
- Kopia subtree modifications (if needed) stay in `kopia/` and are **always
  committed separately** from main-tree commits.

### ❓ Q1 — Go↔Swift linkage mechanism

- **(a) c-archive (recommended):** build `gokopiafp` with
  `go build -buildmode=c-archive`, link the `.a` into `KopiaExtension.framework`.
  Single process, extension lifecycle managed by the system, no IPC. Costs:
  cgo FFI boilerplate, Go runtime inside a sandboxed appex (known to work, but
  needs the extension's sandbox to allow network for Storj + file access to the
  repo/config), universal (arm64+x86_64?) build handling.
- **(b) Local kopia API server:** run `kopia server` (or embedded Go helper
  process) and have Swift talk HTTP/gRPC, like fruitbasket talks to its toy
  server. Cleaner separation, but the appex must spawn/manage a helper process —
  awkward under appex sandbox/lifecycle rules.
- Proposal: **(a)**. Confirm?

*confirmed* Link a Go library into the Swift app.

### Q2 — FFI shape *(resolved — inventory below)*

**Answer: 4 exported C symbols suffice.** Only one operation moves bulk bytes
Go→Swift (file content reads); everything else is small metadata that rides a
single JSON-multiplexed call. Bulk bytes Swift→Go (new file content in
`createItem`/`modifyItem`) never cross the FFI at all: FileProvider hands the
extension a temporary *file URL*, and Swift just passes that **path** to Go,
which reads the file itself.

The C ABI (all thread-safe; Go's runtime handles concurrent entry):

| # | C entry point | Purpose |
|---|---------------|---------|
| 1 | `char* kfp_call(const char* request_json)` | All metadata/control operations, multiplexed by an `"op"` field (inventory below). Returns response JSON or `{"error":{"code":…,"message":…}}`. |
| 2 | `int64_t kfp_read(uint64_t repo, const char* item_id, int64_t offset, uint8_t* buf, int64_t cap)` | Fill a caller-provided buffer with file content (backs `fetchContents`; ranged-ready for Q6). Returns bytes read, 0 at EOF, negative error code. |
| 3 | `void kfp_free(char* p)` | Release strings returned by `kfp_call`. |
| 4 | `void kfp_set_event_callback(void (*cb)(const char* event_json))` | Registered once at extension startup. Go→Swift notifications: snapshot completed (with updated item versions), external snapshot detected, repo connection lost — Swift reacts with `signalEnumerator`. Avoids a dedicated long-poll thread. |

`kfp_read` takes the **item ID**, not DirEntry JSON: the metadata store lives
in Go (P2), so ID→DirEntry resolution is internal.

Operations multiplexed over `kfp_call` (~13 — this is the real API surface;
each maps 1:1 to a caller):

| Op | Caller (Swift side) |
|----|---------------------|
| `repo.connect` | app UI: create config from storage params (filesystem/Storj) + password |
| `repo.open` → repo handle | extension init |
| `repo.close` | extension `invalidate()` |
| `snapshot.latest` | domain bring-up; app status UI |
| `snapshot.list` | app UI (and later `.snapshots/` history, Q3) |
| `item.get` | `item(for:)` |
| `dir.enumerate` (containerID, pageToken) | `enumerateItems(for:startingAt:)` |
| `changes.since` (syncAnchor) | `enumerateChanges(for:from:)`; also performs the manifest poll (Q4) |
| `item.create` (parentID, metadata, contentPath?) | `createItem` |
| `item.modify` (itemID, changedFields, contentPath?) | `modifyItem` |
| `item.delete` (itemID) | `deleteItem` |
| `snapshot.create` | manual "Snapshot now" + shutdown flush (debounce timer itself lives in Go) |
| `request.cancel` (requestID) | `Progress` cancellation of long `fetchContents`/enumerations |

Growth (thumbnails, trash, partial fetch…) adds ops, not C symbols — the ABI
stays frozen at 4. The alternative (one C function per operation, ~17+ symbols
with per-field marshalling) buys compile-time type safety on the C header only;
the JSON payloads are typed on both real sides anyway (Swift `Codable` structs,
Go structs), so the fine-grained ABI was rejected.



## 4. Domain and data model

- One `NSFileProviderDomain` ↔ one *(repository, snapshot source)* pair.
- **Item identifier** = stable identifier for a path-in-source. Two candidates:
  - **(a) DirEntry ObjectID:** content-derived; changes on every edit → breaks
    FileProvider's requirement that an item's identifier be stable across
    content changes. **Not usable alone.**
  - **(b) Synthetic stable ID (recommended):** extension-assigned UUID per
    logical item, persisted in the extension's metadata store, mapped to
    (current path, current DirEntry). Rename/move keeps the ID.
- **Item version** (`NSFileProviderItemVersion`): contentVersion = DirEntry
  ObjectID bytes; metadataVersion = hash of (mode, mtime, owner, size). Both fit
  the 128-byte limit comfortably.
- **Sync anchor** for the working-set enumerator = latest snapshot manifest ID
  (+ a local delta-generation counter). A new snapshot (made by us or by another
  kopia client) ⇒ new anchor ⇒ system re-enumerates changes.

### ❓ Q3 — Which snapshot does a domain show?

- Proposal: the domain tracks the **latest snapshot of the source** and moves
  forward as new snapshots appear (including snapshots taken by other machines —
  detected by polling `snapshot.ListSnapshots`; kopia has no push notification).
- Historical snapshots: out of scope for v1? Could later be exposed as a
  read-only `.snapshots/<timestamp>/` virtual folder. Decide.

### ❓ Q4 — Polling cadence for external changes

- Kopia repos have no change-notification channel. Proposal: refresh manifest
  list on `enumerateChanges` calls + a timer (e.g. 5 min) while the domain is
  active. Acceptable?

## 5. The `.kopia-entry`-in-placeholder question (from the brief)

The brief asks: *can FileProvider in-filesystem placeholders hold the kopia
`.kopia-entry` metadata?*

- **Direct answer: no, not as on-disk files we write.** Under
  `NSFileProviderReplicatedExtension` the extension does not own the on-disk
  tree; writing `.kopia-entry` files into it is impossible (and would sync back
  as user content). The classic "sparse restore into a backing tree" therefore
  **does not literally apply**.
- **But the *idea* survives fully**, because a `.kopia-entry` is just DirEntry
  JSON and the uploader hook (`HasDirEntryOrNil`) doesn't care where the JSON
  lives:
  - The extension keeps a **metadata store** (proposal: SQLite in the domain's
    App Group container) mapping itemID → (parentID, name, DirEntry JSON,
    dirty-flag, local content location if modified).
  - This store *is* the "backing tree" — a virtual shallow restore. Enumeration
    lazily faults in DirEntries from the snapshot tree
    (`snapshotfs` walk) exactly as `kopia restore --shallow` would have written
    placeholders.
  - Reification = `fetchContents` streams object bytes from the repo (same
    object-read path `restore` uses) into the URL FileProvider hands us.
- **Optional extra** (macOS): `NSFileProviderItemFields.extendedAttributes`
  lets items carry xattrs that the system materializes even on dataless
  placeholder files. We *could* mirror the DirEntry JSON into an xattr
  (e.g. `org.kopia.entry`) so on-disk placeholders are inspectable/debuggable
  and third-party kopia tooling could read them.
  - ❓ Q5: do this? Risks: user/app tampering, xattr sync noise, doubles the
    sources of truth. Proposal: **no for v1**; DB is the sole source of truth;
    revisit if there's a concrete consumer.

## 6. Read path (browse + reify)

- `enumerator(for: containerID)` → Go: walk that directory's DirEntry via
  `snapshotfs.EntryFromDirEntry(repo, de)`, return children as DirEntry JSON;
  Swift maps to `Item`s and records them in the metadata store.
- Pagination: kopia directories are read whole per directory (kopia has
  `fs.Directory.IterateEntries`); page in the Swift layer if a directory is huge.
- `item(for:)` → metadata store lookup (fault from repo if missing).
- `fetchContents(for:)` → Go opens the file object (`repo.OpenObject`) and
  streams to the destination file. Ranged/partial materialization is supported
  by FileProvider on macOS 12.3+ via `fetchPartialContents`; ❓ Q6: support
  partial fetch in v1 or whole-file only? Proposal: whole-file v1, API shaped so
  ranged reads slot in later (the Go read call already takes offset/length).
- Symlinks: DirEntry supports them; map to `.symbolicLink` (fruitbasket shows how).

## 7. Write path (deltas → snapshots)

- FileProvider calls `createItem` / `modifyItem` / `deleteItem` with new
  content at a temporary URL.
- The extension:
  - copies/moves changed content into a **delta content area** (App Group
    container, content-addressed by a quick hash or by itemID+generation),
  - marks the item dirty in the metadata store,
  - returns the updated `Item` immediately (sync is not blocked on kopia upload).
- **Snapshot creation** (the core trick):
  - Go builds an `fs.Directory` tree ("overlay virtualfs", extending
    `fs/virtualfs`):
    - clean entry → a `shallowEntry`-like node implementing
      `snapshot.HasDirEntryOrNil` returning the stored DirEntry ⇒ uploader
      short-circuits, zero I/O, zero hashing;
    - dirty file → an `fs.File` backed by the delta content area;
    - dirty directory (rename/create/delete) → virtual directory listing the
      merged children.
  - `snapshotfs.NewUploader(rep).Upload(ctx, overlayRoot, policyTree, sourceInfo)`
    + `snapshot.SaveSnapshot` — the same path the CLI uses.
  - On success: replace stored DirEntries with the fresh ones from the upload
    result, clear dirty flags, GC delta content, bump sync anchor.
- ❓ Q7 — snapshot cadence: every mutation is too chatty (kopia manifests +
  Storj costs). Proposal: **debounce** — snapshot when the tree has been quiet
  for N seconds (default 30) with a max-latency cap (default 5 min), plus
  snapshot-on-domain-idle/app-quit. Tunables in the app UI. Acceptable defaults?
- ❓ Q8 — conflicts: if a new external snapshot appears while local dirty items
  exist, whose parent do we snapshot against? Proposal v1: last-writer-wins —
  we snapshot our overlay against *our* base and let kopia's snapshot history
  keep both lineages (kopia sources are multi-writer-safe; no data is lost,
  Finder shows our version). Full three-way merge/conflict UI (fruitbasket's
  `Action` target) deferred. OK?
- ❓ Q9 — untracked FileProvider features for v1 scope: trash
  (`.trashContainer`), favoriteRank/tagData persistence, thumbnails, custom
  Finder actions/decorations. Proposal: **all deferred**; v1 = browse, read,
  write, rename, move, delete, with `capabilities` reflecting exactly that.

## 8. Repository access, config, secrets

- Kopia config file + cache directory live in the App Group container so app
  and extension share them (`repo.Connect` writes config; `repo.Open` uses it).
- Repository password: macOS Keychain (app group keychain access), fetched by
  the Swift layer and passed into `repo.Open` through the FFI. Never on disk.
- Storj: supported via the subtree's `better-storj` branch storage backend;
  connection params entered in the app UI, stored in kopia config as usual.
- Concurrency: **one** `repo.Repository` handle per domain inside the extension
  process; kopia's own locking handles multi-client repo access.
- ❓ Q10 — network in appex: the extension entitlements must include outgoing
  network (Storj). Any corporate/proxy constraints to design for? Assume no.

## 9. Testing & debugging strategy

- **Test repo is mandatory tooling, built first** (the brief calls this out):
  - `tools/mkrepo.sh` creates a throwaway **filesystem-backed** kopia repo under
    `/tmp/kopiabrowser-testrepo` (password `test-password`), populates a fixture
    tree (nested dirs, small/large files, symlink, unicode names), takes 2–3
    snapshots with distinct edits between them.
  - Used by: Go unit tests (`gokopiafp`), FFI smoke tests, and manual extension
    debugging (point a domain at it — no Storj needed for dev).
- Go layer: standard `go test` against the test repo; this is where most logic
  (tree walk, overlay, snapshot short-circuit) is verified. Assert the
  short-circuit works by checking upload stats (0 hashed bytes for clean trees).
- Swift layer: `KopiaExtension.framework` is unit-testable (fruitbasket's
  stated reason for the framework split); test Item mapping and enumerator
  paging against a fake FFI.
- End-to-end: manual via Finder + `fileproviderctl` /
  `log stream --predicate 'subsystem contains "fileprovider"'`; scripted checks
  can use `kopia snapshot list`/`kopia diff` against the test repo to verify
  round-trips.
- Build stipulations: `GOMODCACHE=/Users/rjkroege/.go-mod` for all Go
  commands; `ugrep` for code search.

## 10. Open questions

| # | Question | Proposal on the table |
|---|----------|----------------------|
| Q1 | Go↔Swift linkage | c-archive static lib in the appex |
| Q2 | FFI granularity | **Resolved** (§3-Q2): 4 C symbols, ~13 JSON ops over `kfp_call` |
| Q3 | Which snapshot a domain shows; expose history? | Track latest; history deferred |
| Q4 | External-change polling cadence | On enumerate + 5-min timer |
| Q5 | Mirror DirEntry into on-disk xattrs? | No for v1; DB is source of truth |
| Q6 | Partial/ranged content fetch in v1? | Whole-file v1, ranged-ready API |
| Q7 | Snapshot debounce policy | 30 s quiet / 5 min cap |
| Q8 | Concurrent-writer conflict handling | Last-writer-wins v1, merge UI later |
| Q9 | v1 feature cut (trash, thumbnails, actions…) | All deferred |
| Q10 | Appex sandbox/network constraints | Standard entitlements suffice |
| Q11 | Deployment target (macOS 13? 14?) and arch (arm64-only?) | **need your answer** |
| Q12 | Does any of this need kopia-subtree changes? Current read: no — `HasDirEntryOrNil`, `virtualfs`, `restore`, `snapshotfs` suffice. If gaps appear (e.g. exporting a helper), changes go in the subtree, committed separately. | Confirm principle |

## 11. Implementation plan — sub-agent prompts

Each prompt is self-contained, sized for one sub-agent, ordered by dependency.
Common preamble to prepend to every prompt:

> Repo: `/Users/rjkroege/tools/kopiabrowser`. Use `ugrep` for code search. For
> all Go commands set `GOMODCACHE=/Users/rjkroege/.go-mod`. The kopia library
> lives in the `kopia/` git subtree (branch lineage `better-storj`); never
> modify `fruitbasket-example/`; any change under `kopia/` must be its own
> commit, separate from commits touching the rest of the tree. Read `design.md`
> first.

### P0 — Test repository tooling
- Create `tools/mkrepo.sh` (and `tools/rmrepo.sh`) that: creates a
  filesystem-backed kopia repo at `/tmp/kopiabrowser-testrepo/repo` with
  password `test-password`, config at `/tmp/kopiabrowser-testrepo/config`;
  builds the `kopia` binary from the subtree (`go build ./kopia`) or uses
  `go run`; populates `/tmp/kopiabrowser-testrepo/source` with a fixture tree
  (≥3 levels, files 0 B–5 MB, a symlink, unicode filename, ≥50 files); takes
  three snapshots with documented edits between them.
- Deliverables: the scripts, `tools/README.md` describing the fixture and how
  tests consume it. Acceptance: `mkrepo.sh` idempotent; `kopia snapshot list`
  shows 3 manifests.

### P1 — Go core library `gokopiafp` (read side)
- New Go module `gokopiafp/` with `replace github.com/kopia/kopia => ../kopia`.
- Implement, with types designed for later FFI export:
  - `OpenRepository(configPath, password) (Handle, error)`, `Close`.
  - `LatestSnapshot(source) (ManifestID, rootDirEntryJSON, error)` and
    `ListSnapshotManifests`.
  - `ReadDir(handle, dirEntryJSON) ([]DirEntryJSON, error)` via
    `snapshotfs.EntryFromDirEntry` + `IterateEntries`.
  - `ReadFile(handle, dirEntryJSON, offset, length, buf) (n, error)` via
    `repo.OpenObject`.
- DirEntry JSON encoding must be byte-compatible with
  `fs/localfs/shallowentry.go` placeholders.
- Unit tests against the P0 test repo (skip with a clear message if absent).
- Acceptance: `go test ./...` green; no kopia-subtree changes (report if any
  seem needed instead of making them).

### P2 — Delta store + overlay filesystem + snapshot creation (write side)
- In `gokopiafp/`:
  - Metadata/delta store: SQLite (pure-Go driver, e.g. `modernc.org/sqlite` to
    stay cgo-free inside the c-archive) with tables `items(itemID, parentID,
    name, direntry_json, dirty, content_path, generation)`.
  - Overlay `fs.Directory` extending `fs/virtualfs`: clean nodes implement
    `snapshot.HasDirEntryOrNil` returning stored DirEntries; dirty files read
    from `content_path`; structural changes come from the store.
  - `CreateSnapshot(handle, source) (newManifestID, updatedEntries, error)`
    using `snapshotfs.NewUploader` + `snapshot.SaveSnapshot`; afterwards
    refresh stored DirEntries and clear dirty flags.
- Tests: modify 1 of 50 fixture files → snapshot → assert uploader stats show
  ~1 file hashed; `kopia diff` between manifests shows exactly the edit;
  rename/delete/create-dir cases.
- Acceptance: `go test ./...` green; short-circuit behavior asserted, not assumed.

### P3 — C FFI layer and build packaging
- `gokopiafp/ffi/`: the 4 `//export` functions per design §3-Q2 (`kfp_call`,
  `kfp_read`, `kfp_free`, `kfp_set_event_callback`) and the ~13 `kfp_call` ops
  listed there. Stable error envelope `{ "error": { "code":…, "message":… } }`.
- `Makefile` target building `libkopiafp.a` + header for `darwin/arm64` (and
  `darwin/amd64` + `lipo` if Q11 says universal), `-buildmode=c-archive`.
- Smoke test: tiny C or Swift-PM test program that opens the P0 repo, lists
  root, reads one file, byte-compares with the fixture.
- Acceptance: `make libkopiafp.a` from clean checkout; smoke test passes.

### P4 — Xcode project skeleton
- `app/` Xcode project, modeled on fruitbasket's target layout but minimal and
  fresh: `KopiaBrowser` (app), `Provider` (appex stub `main.swift`),
  `KopiaExtension` (framework: extension logic), shared `Common` if needed.
- App Group container; entitlements per fruitbasket's (network client for the
  extension); app UI: connect-to-repo form (config path or Storj params +
  password → Keychain), add/remove domain buttons.
- Link `libkopiafp.a`; Swift `KopiaFFI` wrapper class over the C calls with
  Codable request/response structs; a build phase (or documented `make` step)
  producing the archive before Xcode builds.
- Acceptance: app builds, launches, can add a domain that appears in Finder
  (extension may still return an empty root).

### P5 — Read-only browsing in the extension
- Implement `item(for:)`, `enumerator(for:request:)`, enumerators with initial
  enumeration + paging, `fetchContents(for:)` (whole-file), Item mapping
  (DirEntry → `NSFileProviderItemProtocol`: name, type incl. symlink, size,
  dates, capabilities = read-only set for now), itemVersion from ObjectID.
- Metadata store consumed via FFI (store lives in Go per P2, so Swift stays thin).
- Working-set enumerator + sync anchor = manifest ID; `enumerateChanges`
  re-checks `ListSnapshotManifests` (Q4 cadence).
- Acceptance: against the P0 repo domain — Finder browses the fixture tree,
  opens a file, content matches; new snapshot taken via kopia CLI appears in
  Finder after refresh.

### P6 — Write path in the extension
- Implement `createItem`, `modifyItem` (contents + rename + reparent),
  `deleteItem`; route to Go delta store via FFI; flip capabilities to
  read-write; debounce snapshot trigger (Q7 policy) with a manual "Snapshot
  now" affordance in the app for debugging.
- After each snapshot: push updated itemVersions through
  `NSFileProviderManager.signalEnumerator` / change enumeration.
- Acceptance: edit a file in Finder → within debounce window `kopia snapshot
  list` shows a new manifest and `kopia diff` shows exactly that edit; rename
  and delete round-trip; restart of the extension loses no dirty data.

### P7 — End-to-end hardening & Storj validation
- Scripted e2e check (`tools/e2e.sh`): mkrepo → add domain via app CLI hooks or
  documented manual steps → mutate via `cp`/`mv` in the mounted tree → assert
  repo state via kopia CLI.
- Error-path passes: repo unreachable (Storj offline), wrong password,
  `VerifyObject` failure on a stale DirEntry (force re-hash fallback instead of
  failing the snapshot — add this fallback in `gokopiafp`, not the subtree,
  unless impossible: then subtree change, separate commit).
- Validate against a real Storj-backed repo (credentials supplied at run time,
  never committed).
- Acceptance: e2e script green on filesystem repo; documented manual Storj
  checklist executed once.

## 12. Deliverables recap for this design stage

- This document, iterated with you until the ❓ questions are resolved.
- After sign-off: execute P0→P7, each as a sub-agent run with the preamble
  from §11; kopia-subtree changes (if ever needed) land as separate commits.
