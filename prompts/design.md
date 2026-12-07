# KopiaBrowser: macOS FileProvider app backed by a Kopia repository

Status: **all design questions resolved** (Q1–Q12; see the
[question table](#10-open-questions--resolutions) for the decisions). Sub-agent
prompts P0–P8 at the end are ready to execute. One interpretation to veto:
Q11's "macOS 25" is recorded as **macOS 26 "Tahoe"** (Apple skipped 16–25).

## 0. Nomenclature

These words have one meaning each, here and in every `prompts/` doc.
Code identifiers keep their historical names (`source`, `domainID`,
`DomainConfig`, `subpath`); the third column maps them.

| Term | Meaning | In code / kopia |
|------|---------|-----------------|
| **repo** | The single kopia repository the app is attached to. | `repo.Repository`, `Repo` |
| **kTLD** (kopia top-level domain) | One snapshot source inside the repo, e.g. `rjkroege@adaskin:/a` or `rjkroege@adaskin:/Users/rjkroege/wrks/bahhumbug` in `kopia snapshot list`. A repo holds many kTLDs. | kopia *source*; `source` parameter, `snapshot.SourceInfo` |
| **snapshot** | One immutable (r/o) manifest of a kTLD. A kTLD has many. | `snapshot.Manifest`, manifest ID |
| **mutable top** | Per kTLD: its latest snapshot plus the local edits not yet committed. It becomes a new snapshot when a **commit** happens. | store `baseManifest` + dirty records; `CreateSnapshot` |
| **commit** | Turning a mutable top into a new snapshot of its kTLD. | `snapshot.create`, debounce, `CreateSnapshot` |
| **mount** | One KopiaBrowser UI mount action. It mounts either the whole kTLD or one kTLD/subpath, r/w or r/o. | add-domain in the app |
| **subdomain** | The subtree of the repo's file tree that one Provider.appex process provides: what one mount produces. Each subdomain is one `NSFileProviderDomain` and runs in its own appex process. A kTLD/subpath mount is a subdomain; a whole-kTLD mount is the subdomain whose subpath is the kTLD root. | `NSFileProviderDomain`, domain ID, `DomainConfig` entry, `subpath` meta (empty = whole kTLD) |
| **r/w subdomain** | A subdomain that edits its kTLD's mutable top and commits. | read-write domain |
| **r/o subdomain** | A subdomain that never commits: read-only mode, or pinned to one snapshot ("Restore from…", prompts/054). | `readOnly`, pinned manifest |

Rules:
- The r/w subdomains of one kTLD must be **disjoint**: no two may overlap,
  and a whole-kTLD r/w mount excludes every other r/w mount of that kTLD
  (prompts/091). They all edit **one** mutable top and commit into one
  shared snapshot lineage.
- r/o subdomains are unrestricted: any number, overlapping anything,
  including a r/w subdomain of the same path. The overlap check applies
  only between subdomains that commit (`DomainModel.canMountSubpath`,
  prompts/125).
- "FP domain" means Apple's `NSFileProviderDomain` object when the API
  itself is the point. Avoid bare "domain" (ambiguous between kTLD and
  subdomain), "source" in prose (say kTLD), and "slice" (say subdomain).

## 1. Goal

- A macOS app + FileProvider extension that mounts a kTLD (or a subpath
  of one) from a kopia repo as a location in Finder.
- Files are materialized ("reified") on demand from the Kopia repository.
- Local edits are captured and turned into new Kopia snapshots, cheaply, by
  reusing Kopia's shallow-restore machinery so unchanged files are never re-hashed.
- Must support Storj-backed repositories. Storj, `cdnread`, the in-memory
  config and extended metadata come from the kopia fork
  `github.com/rjkroege/kopia` (`main`), used as a Go module (prompts/112).
- Items keep their metadata through the mount: POSIX mode, extended
  attributes (Finder tags included), BSD file flags and birth time are stored
  in kopia and come back when an item is downloaded again (prompts/112).

## 2. Findings from code survey (grounding facts)

These are verified against the code in this repo and shape the design:

- **fruitbasket-example** implements `NSFileProviderReplicatedExtension`
  (`Extension/Extension.swift`): the contract is `item(for:)`, `fetchContents(for:)`,
  `createItem(basedOn:)`, `modifyItem(_:)`, `deleteItem(identifier:)`,
  `enumerator(for:request:)`, plus enumerators with sync anchors
  (`Extension/Enumerator.swift`). It is layered as: macOS app (FP domain management) →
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
│  │ libkopiafp.a (Go, new code + kopia fork)   │        │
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
  - `gokopiafp/` — Go library (module) importing `github.com/kopia/kopia`,
    replaced by the fork: `replace github.com/kopia/kopia =>
    github.com/rjkroege/kopia <pseudo-version of main>`. There is no vendored
    copy in this repo (prompts/112).
  - `app/` — Xcode project: app target, `Provider` appex stub, `KopiaExtension`
    framework. Modeled on fruitbasket structure but written fresh and minimal;
    `fruitbasket-example/` is never modified.
- Kopia changes land in the fork repository (`~/tools/_builds/kopia`), never
  here; this repo only moves the pin. **Every kopia change is discussed with
  the user before it is made** (Q12).

### ❓ Q1 — Go↔Swift linkage mechanism

- **(a) c-archive (recommended):** build `gokopiafp` with
  `go build -buildmode=c-archive`, link the `.a` into `KopiaExtension.framework`.
  Single process, extension lifecycle managed by the system, no IPC. Costs:
  cgo FFI boilerplate, Go runtime inside a sandboxed appex (known to work, but
  needs the extension's sandbox to allow network for Storj + file access to the
  repo/config). Build is arm64-only per Q11 — no universal-binary handling.
- **(b) Local kopia API server:** run `kopia server` (or embedded Go helper
  process) and have Swift talk HTTP/gRPC, like fruitbasket talks to its toy
  server. Cleaner separation, but the appex must spawn/manage a helper process —
  awkward under appex sandbox/lifecycle rules.
- Proposal: **(a)**. Confirm?
- **Revised 2026-11-06 (prompts/124):** on macOS, (a) stays the linkage,
  but r/w sessions run in **one helper process, KopiaWriter**, not in each
  appex. Each r/w subdomain has its own Provider.appex process, and two
  subdomains of one kTLD committing at overlapping times lost edits (124:
  the read-latest → splice → save window isn't atomic across processes).
  KopiaWriter (`app/Writer`, embedded at
  `Contents/Library/LoginItems/KopiaWriter.app`) is a launch agent the app
  registers with `SMAppService.agent`; launchd starts it on the first Mach
  lookup of `L3UL39T9CD.org.liqui.kopiabrowser.writer`. It links the same
  `KopiaExtension.framework` (so the same c-archive), hosts one
  `session.Manager` for every Provider, reads the repository record from
  the Keychain itself, and orders commits of one kTLD with a per-kTLD lock
  (`gokopiafp.lockSourceCommit`). Provider.appex sends it the same JSON
  `kfp_call` requests over XPC (`KopiaExtension/WriterClient.swift`);
  content is handed over by `clonefile` into the App Group container.
  The "awkward under appex lifecycle" objection to (b) doesn't apply: the
  appex doesn't spawn or manage it, launchd does.
  **Without the writer every mount is read-only**: the Provider falls back
  to the in-process archive with `readOnly` forced. iOS (no launch agents)
  keeps (a) in-process, with one r/w subdomain per kTLD.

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

Operations multiplexed over `kfp_call` (~15 — this is the real API surface;
each maps 1:1 to a caller):

| Op | Caller (Swift side) |
|----|---------------------|
| `repo.connect` | app UI: create config from storage params (filesystem/Storj) + password |
| `repo.open` → repo handle | extension init (carries per-subdomain options, e.g. read-only mode, Q8) |
| `repo.poll` | Finder "Fetch now" custom action + app Refresh button (Q4) |
| `repo.close` | extension `invalidate()` for an in-process session; KopiaWriter exit (prompts/156) |
| `repo.detach` / `repo.closeDomain` | `invalidate()` of a writer session / the app after removing a domain (prompts/156) |
| `snapshot.latest` | subdomain bring-up; app status UI |
| `snapshot.list` | app UI (and later `.snapshots/` history, Q3) |
| `item.get` | `item(for:)` |
| `dir.enumerate` (containerID, pageToken) | `enumerateItems(for:startingAt:)` |
| `changes.since` (syncAnchor) | `enumerateChanges(for:from:)`; also performs the manifest poll (Q4) |
| `item.create` (parentID, metadata, contentPath?) | `createItem` |
| `item.modify` (itemID, changedFields, contentPath?) | `modifyItem` |
| `item.delete` (itemID) | `deleteItem` |
| `snapshot.create` | manual "Snapshot now" + shutdown flush (debounce timer itself lives in Go) |
| `package.materialize` (itemID, destPath) | `fetchContents` for a package — writes its whole tree as a directory (prompts/074) |
| `request.cancel` (requestID) | `Progress` cancellation of long `fetchContents`/enumerations |
| `stats.get` | app UI statistics summary (§9.1) |

Growth (thumbnails, trash, partial fetch…) adds ops, not C symbols — the ABI
stays frozen at 4. The alternative (one C function per operation, ~17+ symbols
with per-field marshalling) buys compile-time type safety on the C header only;
the JSON payloads are typed on both real sides anyway (Swift `Codable` structs,
Go structs), so the fine-grained ABI was rejected.



## 4. Subdomain and data model

- One subdomain = one `NSFileProviderDomain` = one Provider.appex process
  ↔ one *(repo, kTLD, subpath)* triple; an empty subpath is the whole
  kTLD (§0). The original design had only whole-kTLD subdomains;
  subpath subdomains came with prompts/091.
- **One mutable top per kTLD, shared by its r/w subdomains.** Each r/w
  subdomain keeps its own store for its own subtree. A commit from a
  subpath subdomain splices its subtree into the kTLD's current latest
  tree and saves the whole tree as the next snapshot, so every
  subdomain of the kTLD sees one lineage (prompts/091, 092). Commits from
  different subdomains are not ordered against each other, so
  overlapping commits can drop one subdomain's edits from the latest
  snapshot (prompts/124, open).
- **Item identifier** = stable identifier for a path-in-kTLD. Two candidates:
  - **(a) DirEntry ObjectID:** content-derived; changes on every edit → breaks
    FileProvider's requirement that an item's identifier be stable across
    content changes. **Not usable alone.**
  - **(b) Synthetic stable ID (recommended):** extension-assigned UUID per
    logical item, persisted in the extension's metadata store, mapped to
    (current path, current DirEntry). Rename/move keeps the ID.
  - Historical items under `.snapshots/` (Q3) are immutable, so they don't need
    synthetic IDs: use a **derived ID** `hash(manifestID, path)` — stable
    forever, no store row required.
- **Item version** (`NSFileProviderItemVersion`): contentVersion = DirEntry
  ObjectID bytes; metadataVersion = hash of (mode, mtime, owner, size). Both fit
  the 128-byte limit comfortably.
- **Sync anchor** for the working-set enumerator = latest snapshot manifest ID
  (+ a local delta-generation counter). A new snapshot (made by us or by another
  kopia client) ⇒ new anchor ⇒ system re-enumerates changes.
  In code it is the store's `changeGen` counter alone. It never goes
  backwards: Go persists each new value before returning it, and when the
  session won't open, `currentSyncAnchor` answers the highest anchor this
  process handed out for the domain, else nil (prompts/147, 121 item 3).

### Q3 — Which snapshot does a subdomain show? *(resolved)*

- A r/w subdomain shows its part of the kTLD's **mutable top** (§0): the
  most recent snapshot of the kTLD plus local not-yet-committed edits.
  - **Fast-forward on refresh (followup):** the mutable top is hydrated once at
    open, so a snapshot created by *another* kopia client does not automatically
    show its new/changed/deleted files in the live view — only under
    `.snapshots/`. On every working-set refresh, `gokopiafp.Rebase`
    (`session.rebaseToLatest`) advances the mutable top onto the kTLD's latest
    snapshot when it has moved past our base: clean records advance to the new
    base, new external children register, vanished clean records are forgotten,
    and local edits are merged per item (prompts/126: content edits kept,
    metadata-only edits give way, deletes against edits bring back only the
    edited items; `conflict.detected` names each item both sides changed).
    Every commit runs the same rebase first (rebase before commit, prompts/126),
    so a commit starts from the latest, not from the last poll. The changed/added/removed item
    IDs ride the working-set change feed (didUpdate / didDeleteItems), so external
    changes appear in the live Finder view. It is O(changed subtree): kopia is
    content-addressed, so an unchanged directory ObjectID prunes its whole
    subtree. This completes the external-change detection deferred at P6.
- **`.snapshots/<timestamp>/` is a requirement** (not deferred): a virtual,
  strictly read-only directory under the subdomain root exposing every
  retained historical snapshot of the kTLD.
  - Folder names: UTC RFC3339 of the manifest start time, with a manifest-ID
    suffix on the rare timestamp collision.
  - Every new snapshot — whether made by us from local deltas or externally by
    another kopia client — appears in `.snapshots/` on the next poll/refresh.
  - **Kopia snapshot thinning** (retention policy) deletes old manifests: each
    poll diffs the manifest set against the previous poll and reports removed
    manifests as deletions of their `.snapshots/<ts>` subtree through change
    enumeration, so their placeholders vanish from Finder.
  - Historical items: derived IDs (§4), capabilities limited to
    `allowsReading` + `allowsContentEnumerating`, never dirty-tracked.
  - `.snapshots` is virtual and lives outside the delta store: the
    snapshot-upload overlay never includes it, so it can never leak back into
    the repository.
- Deletion recovery follows from this (see Q9): no trash; users copy files back
  out of `.snapshots/<older>/`.

### Q4 — Polling cadence for external changes *(resolved)*

- Kopia repos have no change-notification channel. Poll the manifest list every
  **15 minutes** while the subdomain is active (5 min judged too chatty), plus
  opportunistically on `enumerateChanges`.
- **"Fetch now" affordance in Finder** for the impatient: a FileProvider custom
  action on the subdomain (pattern in fruitbasket's `Extension+CustomAction.swift`)
  that triggers an immediate `repo.poll` and signals the enumerators. Mirrored
  by a Refresh button in the app UI.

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
  - The extension keeps a **metadata store** (bbolt, in the subdomain's App Group
    container — design in §5.1) mapping itemID → (parentID, name, DirEntry
    JSON, dirty-flag, local content location if modified).
  - This store *is* the "backing tree" — a virtual shallow restore. Enumeration
    lazily faults in DirEntries from the snapshot tree
    (`snapshotfs` walk) exactly as `kopia restore --shallow` would have written
    placeholders.
  - Reification = `fetchContents` streams object bytes from the repo (same
    object-read path `restore` uses) into the URL FileProvider hands us.
- **Q5 *(revised 2026-10-29, prompts/112)*: item metadata round-trips
  through kopia.** The original answer ("no xattrs: painful from Go, a second
  source of truth") is replaced. The fork stores extended metadata in
  `snapshot.DirEntry.Attributes` (`fs.ExtendedAttributes`: xattrs, BSD
  flags, birth time, ACL) and does the reading and writing itself, so:
  - The store stays the sole source of truth. A clean record's metadata is
    `Base.Attributes` and `Base.Mode`; a locally edited record holds its own
    until the next snapshot folds it into `Base`. Nothing is mirrored into
    on-disk placeholders.
  - fileproviderd sees the metadata through the item: `extendedAttributes`
    (Finder tags arrive this way, plus `tagData` if fileproviderd sends it)
    and `fileSystemFlags` (from the mode). Both ways: what fileproviderd sends
    on `createItem`/`modifyItem` is stored, and `item(for:)` echoes it back.
  - The overlay nodes report metadata to the uploader the same way kopia's
    own placeholder entries do: `ExtendedAttributes` returns the stored
    attributes, filtered by the policy (see prompts/112 for why returning
    `nil` would erase them).
  - A package's mark (`Record.PackageType`) is stored in the snapshot as a
    private xattr on the package directory, so it survives a rebuilt store
    (remount, another Mac).
  - **Limits** (measured live 2026-10-31, prompts/112 "Task 9 live"):
    - Each xattr value is capped at 8 KiB by the fork; larger ones, e.g. big
      resource forks, are dropped.
    - On a plain file, fileproviderd reports only syncable xattrs: a Finder
      tag arrives (as `tagData`), a custom `org.example.*` xattr does not.
      The `#S` sync suffix on a name works (`org.example.fp120#S` arrives).
      **A syncable name that is also `XATTR_FLAG_NO_EXPORT` never arrives**
      on its own (prompts/164 decision 22, guest macOS 27.2): flags 0x9
      (`xattr_flags_from_name`), which covers
      `com.apple.metadata:kMDItemWhereFroms` and `kMDItemFinderComment`,
      though `xattr_preserve_for_intent(SYNC)` passes them, set at create or
      after, string or binary plist. Nor does fileproviderd write such a
      name to disk when `item(for:)` reports it. **Listing a name under
      `NSExtensionFileProviderAdditionalSyncableExtendedAttributes`** in
      Provider's Info.plist (NSFileProviderItem.h) makes it sync both ways,
      for any name, flagged or not (prompts/169 guest experiment,
      2026-11-11). Provider lists WhereFroms and FinderComment, so a "Where
      from" or Finder comment set in the mount is stored, and one from a
      snapshot shows on the mounted file. `Item.fileProviderSyncs` (and
      fpaudit's copy) counts the listed names as synced and any other
      NO_EXPORT name as not synced, so a modify never erases a name
      fileproviderd doesn't send (169). Listed names count toward the
      ~32 KiB per-item syncable cap.
    - Inside a package, fileproviderd reports no xattr change at all, not
      even a tag. The package's xattrs are read from disk (`importTree`)
      when the package is created or its contents change, and are complete
      then.
    - Permissions: FileProvider carries only the owner's rwx. kopia keeps
      the full mode. In the mount, an item that came from a snapshot shows
      only its owner bits (`0644` shows as `-rw-------`); a locally created
      one shows its real mode until the mount is removed; eviction keeps the
      inode, and so the mode. A `chmod` stores the owner's bits and zeroes
      group, other and the special bits, so `chmod 755` stores `0700`
      (prompts/117). A chmod that leaves the owner's bits alone may send no
      event, and `chmod 000` can't be stored (the old mode stays). A file's
      `fileSystemFlags` follow the stored owner bits, r included: a `chmod
      200` file is answered not readable, and it still evicts, materializes
      and takes appends (prompts/170, guest 2026-11-16). Directories are
      always answered rwx, whatever kopia holds, so fileproviderd can
      manage their children.
    - The `.hidden` and `.pathExtensionHidden` flags (Finder's "Hide
      extension", `chflags hidden`) aren't stored: an item from a snapshot
      never has them (prompts/170).
    - Ownership: a `chgrp` on the mount sends no event and isn't stored. A
      file `chown`ed away from the user can't be read by fileproviderd, so it
      stops syncing until it's given back (prompts/117).
    - Private xattrs (`org.liqui.kopiabrowser.*`, e.g. the package mark) are
      stored in kopia but never shown to fileproviderd or written to disk.
    - BSD flags and birth time: fileproviderd never reports them. They are
      stored only for files inside a package, read from disk when the
      package is created or its contents change, and restored when it is
      materialized (prompts/113). A plain file's come only from a snapshot
      made outside the mount.
    - Quarantine (prompts/118, measured live 2026-11-04). By default the
      sandbox tags every file the Provider creates with
      `com.apple.quarantine = 0086;<time>;Provider;` and refuses to remove
      or overwrite it (EPERM). fileproviderd drops it from the top-level
      item it imports but keeps it on a package's descendants, so
      materialized package contents were all quarantined.
      **`Provider.appex` therefore carries the sandbox exception
      `com.apple.security.temporary-exception.sbpl = (allow qtn-user)`
      plus `com.apple.security.files.user-selected.executable`** (the
      iCloud Drive extension has both; the app-sandbox profile
      `application.sb` never grants `qtn-user`). With both, files are
      created untagged; `qtn-user` alone leaves `0082;…;Provider;`,
      `user-selected.executable` alone leaves `0086;…;Provider;`. **macOS Developer ID only:** iOS and a store build need
      their own answer (README "Platform-specific: the quarantine
      exception"). Even with it, writing a quarantine is refused, so one
      stored on a file inside a package doesn't come back (restore logs a
      warning). A plain file's stored quarantine reaches fileproviderd
      through `extendedAttributes`, so it should be unaffected (not checked
      live).
    - Hard links (prompts/116; verified live 2026-11-01 with `ln` and a local
      `git clone`): fileproviderd sends no `createItem` for a new hard link to
      a clean file, so only the first name is stored and snapshotted, and
      unmount deletes the other names with no check. A link to a dirty file,
      or from outside the mount, is split into two files and stored.
      FileProvider has no link-count
      field (`fileSystemFlags` is only owner rwx, hidden, and extension
      hidden). The SDK documents that eviction of a file with several links
      fails with `EMLINK`. iCloud Drive behaves the same way (the user's
      tests: no upload, the source and its folder not evictable). The usual cause is `git clone` from a local path, which
      hard-links `.git/objects`. Use `git clone --no-hardlinks` or a
      `file://` URL inside a mount; `cmd/linkaudit` finds affected trees
      (runbook §2 "Hard links inside the mount"). Kopia cannot hold the link
      structure either: `snapshot.DirEntry` has no inode or link count, so
      linked names restore as independent files (the user's test, 2026-10-31).

### 5.1 Metadata store: bbolt + asynchronous write queue

Guiding assumption: **minimize latency on the FileProvider-facing path; do all
durable work asynchronously.**

- The store lives in **Go** (per the Q2 resolution — Swift stays thin, so MMKV
  on the Swift side is moot). The access pattern is strict key-value (itemID →
  record, parentID → child IDs), so a relational engine buys nothing.
- **Engine: bbolt** (`go.etcd.io/bbolt`): pure Go (safe inside the c-archive),
  memory-mapped B+tree with excellent uncontended read performance, single
  writer — which the write-queue design embraces rather than fights.
- **bbolt is canonical; memory holds only what must be there.** FileProvider
  requires stable item IDs for everything it has ever enumerated, so on a
  large archive the store converges toward the whole tree (millions of
  records). Nothing is hydrated wholesale at open; memory is
  O(un-snapshotted delta + un-drained writes), independent of store size:
  - **pending-write overlay** — records/index entries mutated but not yet
    drained; shadows bbolt on reads; swept as drain batches commit;
  - **modified set** — IDs of records that change the base snapshot (dirty /
    tombstone / created / moved), persisted as the `modified` bucket and
    loaded at open in one small range scan. This keeps overlay construction,
    `DirtyCount`, and tombstone lookups O(delta) instead of O(store);
  - **meta** — a handful of keys, cached whole.
- Buckets: `items` (itemID → record JSON), `children`
  (parentID␀name → itemID; persisted because with lazy reads it can no
  longer be derived by scanning — written in the same drain batch as its
  record so the two stay transactionally consistent), `modified` (the set
  above), `meta` (sync anchor, base manifest ID, ID-allocation counter).
- **Read path**: pending-write overlay first, then a bbolt point read (mmap;
  microseconds — the OS page cache is the LRU, no bespoke cache layer).
- **Write path**: mutations update the overlay, and return to FileProvider
  immediately. A drain goroutine coalesces outstanding overlay entries into
  batched bbolt transactions (one fsync per batch, not per mutation) and
  sweeps entries the batch covered.
- **Crash safety / reconciliation**: dirty *content* is always placed in the
  delta content area (named `itemID.generation`) **before** the queue append,
  so the KV store may lag but never leads. On subdomain start, a reconcile pass
  scans the delta area and re-marks as dirty any content file the store doesn't
  know about. Worst case after a crash: re-upload of a few already-written
  files — never data loss.
- Queue depth and drain latency are reported through the statistics subsystem
  (§9.1).

### 5.2 States of a stored record

Every item Finder can see (other than the synthetic `.snapshots/` history, which
has **no** record — see Q3) is one `store.Record`. Its state is a combination of
`Base` (the base-snapshot DirEntry, or nil for locally-created items), `Dirty`,
`Tombstone`, and where it sits now (`ParentID`/`Name`) versus where it sat in the
base (`BaseParentID` + the name inside `Base`). `Record.Modified()` is true when
the record changes anything relative to the base — content, existence, or
placement — and exactly the modified records form the upload overlay and the
`modified` bucket.

| State | Shape | In `modified`? | Finder | Content source |
|-------|-------|:--:|--------|----------------|
| **Clean (registered)** | `Base≠nil`, `Dirty=false`, `Tombstone=false`, placement == base placement | no | `isUploaded=true` | repository (reify) |
| **Created** | `Base=nil`, `Dirty=true`; files carry `ContentFile` (`gen 1`), dirs don't | yes | `isUploaded=false` | delta area |
| **Content-modified** | `Base≠nil`, `Dirty=true`, `ContentFile` set, `Generation` bumped | yes | `isUploaded=false` | delta area |
| **Moved / renamed** | `Base≠nil`, `Dirty=false`, placement ≠ base placement | yes (placement) | `isUploaded=true` | repository |
| **Tombstone** | `Tombstone=true` at the base placement, masking a removed/renamed-away base entry | yes | not shown | — |
| **Uploading** *(transient view)* | any **Created/Content-modified** record while a push is in flight (`s.uploading`); **not** a stored field | — | `isUploading=true` (spinner) | delta area |

Transitions:

- **Enumeration** faults base children in via `Register` → **Clean**.
- **`item.create`** → **Created**; **`item.modify`** with content → **Content-modified**;
  **`item.modify`** with a rename/reparent → **Moved/renamed** (and a **Tombstone**
  is planted at the old base placement if the record still occupied it).
- **`item.modify` with a date alone** (`touch -t`: `.contentModificationDate`
  without `.contents`, fields=192) stores it as local metadata
  (`Record.MetaModTime`, `Store.SetModTime`), like a chmod: metadata-modified,
  not dirty, content version unchanged; the next commit writes the date
  (prompts/143). Fields we don't store (`creationDate`, `lastUsedDate`,
  `favoriteRank`, `typeAndCreator`, hidden) are answered as stored;
  `stillPendingFields` is always empty, never a partial set, which would ask
  fileproviderd to retry (164 decision 5).
- **Reimport** (`createItem` with `.mayAlreadyExist`, 164 decision 6): the
  item is first matched, cheapest checks first, to the record it may
  already be: same parent, name and type; a file also needs the same size
  and mtime (to the second) as a **Clean** record; a directory matches on
  name and type (its children come one by one). A match answers that
  record's ID and version and stores nothing. No match and no contents (a
  dataless file) answers a nil item, as the header asks (prompts/154);
  otherwise it is an ordinary create. A symlink matches a Clean record
  with the same target (prompts/154 live check: one that never matched
  collided on every retry). Packages never match. A record that isn't
  Clean (local, not yet uploaded) collides until its upload lands, then
  matches on fileproviderd's next retry. No content hashing. `.deletionConflicted` re-creates get a new ID like
  any create: item IDs are never reused (decision 7).
  A move must keep invariant I2: one under the item itself or a descendant,
  under a file, or under a deleted directory is refused (`refused` →
  `.cannotSynchronize`, prompts/153; deleting the root is `refused` →
  `.deletionRejected`).
- **Rename onto a held name** (prompts/158, decision 23): fileproviderd
  coalesces a swap through a temporary name into "rename A onto B's name"
  while B still holds it, and doesn't resolve a `.filenameCollision` itself
  (it retried forever, guest macOS 27.2). So the rename succeeds and B is
  **parked**: moved to a hidden `.kopiabrowser-parked-<id>-<name>` in the same
  directory, `Record.ParkedFrom` set. A parked item is left out of snapshots
  and of the working-set feed. Its own next rename ends the parking. At the
  start of every commit, items still parked are released (`UnparkAll`): they
  keep the temporary name, go into that commit, are reported through the
  working set, and Swift logs `PARKED ITEM NEVER RENAMED` at `.error`.
- **`item.delete`** → **Tombstone** for a base-backed record, or the record is
  removed outright for a local-only one. Deleting an item the store doesn't
  hold (never known, already removed, or a tombstone) succeeds, as the
  `deleteItem` header asks (`store.ErrUnknownItem`, prompts/148). A recursive
  delete purges registered descendants and reports them as `didDeleteItems`
  on the next working-set feed (the header: "the provider should take care
  of reporting the deletion of all the deleted items through the working
  set"); a package's descendants are never reported. A delete whose
  `baseVersion` is out of date is refused (`refused` → `.deletionRejected`
  with the current item, so fileproviderd puts it back): a plain file, not
  edited locally, whose content version a rebase changed after the version
  fileproviderd deletes (164 decision 8). A date alone on a plain folder is
  not stored (prompts/126 decision 4).
- **Snapshot commit** (`CommitSnapshot`, after a successful upload): every
  Created / Content-modified / Moved record gets a fresh `Base` at its current
  placement, `Dirty` clears, and its delta content is released → back to
  **Clean**; **Tombstones** are deleted. This clean transition is what the
  working-set change feed re-reports so the "waiting to upload" badge clears.
- **Rebase** (`gokopiafp.Rebase`, Q3) onto another writer's snapshot: a
  **Clean** record advances to the new base, or is forgotten when it
  vanished upstream; **Created**, **Content-modified** and **Moved/renamed**
  records are local edits and are kept (Q8). A **Metadata-modified** record
  whose only change is metadata gives way: it takes the upstream entry, or is
  forgotten with it. Under a folder deleted upstream only the local edits and
  the folders on their path come back (those folders become local,
  `Store.Detach`); under a local delete not yet committed, only what changed
  upstream comes back (prompts/126 decisions 2 and 3). A **Moved/renamed** record
  is paired with the upstream entry at its *base* placement, never by its
  current name (prompts/155): gone upstream → kept, `conflict.detected`;
  changed upstream → `conflict.detected`, and if its content is clean its
  `Base` advances in place (a directory is reconciled first), so it stays
  Moved and the next commit keeps the other writer's edit at the new place.
  The upstream entry at the name it now occupies isn't its own. Likewise a
  local-only record on a name whose base entry was deleted or moved away
  locally (a tombstone) never takes that entry's `Base` or children. A
  clean directory that vanished upstream is kept, with a conflict, while
  anything registered under it is modified (`Store.SubtreeModified`), so a
  record moved into it isn't lost.
- **Crash reconcile** (open): delta content newer than the KV state re-marks the
  record **Content-modified**; content with no known record is left as an
  `orphan` for manual recovery; content whose record is already clean at that
  generation (a completed snapshot whose delta unlink was interrupted) is dropped
  (`cleanup`).

**Pending working-set changes across a close (prompts/160, 147 stage 1).** The
transitions above that fileproviderd must hear about (clean transitions,
rebase additions and removals) wait in the session's in-memory sets until the
next `workingset.changes`. `Session.close` (any close: writer exit, domain
removal, reconfiguration, idle close, an in-appex r/o session's invalidate)
writes those sets, after the close-time flush has marked its own clean
transitions, to the meta key `pendingWorkingSet`, in the same drain batch as
`lastGracefulCloseAt`. The next open merges them back (removed beats updated),
clears the key, and answers `pendingChanges: true`, on which the Provider
signals the working set. An adopted session answers `pendingChanges` from its
in-memory sets. Each reply drains at most the observer's
`suggestedBatchSize` IDs (removed, then updated, sorted) and sets `more`
while any stay pending, so Swift finishes with `moreComing` (prompts/161;
the header calls one finish a batch and caps it at 100x that size). A crash still loses them, and so does a reply that never
reaches fileproviderd (prompts/162). Both are counted, not prevented
(`session/feedmeasure.go`): Swift passes the `from` anchor, and a request
from an anchor older than the newest reply built is a lost reply (the header:
fileproviderd asks only from the last requested or returned anchor), answered
with a `gap`; meta `feedOwed` tracks what the pending sets hold (and how much
a rebase marked), and an open after a non-graceful exit reports it as
`feedLostAtCrash`. Whether to build 147's change journal is decided from
those counts.

**Session lifetime in KopiaWriter (prompts/156).** A writer session outlives
its Provider: `invalidate()` sends `repo.detach`, not `repo.close`, and the
next Provider adopts the session. The writer closes it on domain removal (the
app sends `repo.closeDomain` after the removal, before deleting the state
directory, so the flush lands first), on a repo.open with a different
configuration, on exit (SIGTERM), and when no Provider has held it for 30
minutes and it has nothing to commit (uncommitted edits or an upload keep it
open; records stuck failing commit don't).

**Close ordering (prompts/152).** Every close first removes the session from
the Manager's handle table, so a later request gets `bad-handle`; then waits
(up to 15 s) for the requests already running on it, counted in
`withSession`/`Read`; then flushes the debounce, persists the pending sets
and closes the store. A request still running after the wait, or holding a
stale session, meets a closed store: `store.Lookup` and the mutations answer
`store.ErrClosed`, never "no such record", and the ops answer `op-failed`
(Swift: `.serverUnreachable`). Only a real absence is `not-found`
(`.noSuchItem`, which makes fileproviderd delete the item's disk copy), and
only a real absence makes `item.delete` report success.

A request whose session was closed under it gets `bad-handle` (or
`kfp_read` -2). Swift answers `.serverUnreachable`, never
`.notAuthenticated`, and drops the cached session if that handle, on that
transport, is still the cached one, so the retry opens a fresh session
(prompts/167). A `repo.open` that adopts the open session counts as in
flight from the moment it picks the session under `Manager.mu`. A close
running at the same time therefore waits for the adopt's answer. If the
close removed the session meanwhile, the open waits for that close and then
opens a new session instead of answering the closed handle (prompts/168).

**Packages (prompts/074).** fileproviderd may treat a bundle directory (seen
live: an old-style `.nib` written by `git clone`) as one document-like item:
`createItem`/`modifyItem` arrive once, with a contents URL that is the whole
bundle, and the bundle's children are never created, enumerated or fetched
individually. Which directories are packages is fileproviderd's call (a
`.xcodeproj` in the same clone came through as a plain folder), so the signal
is the request itself: a directory create *with* contents is a package. The
store keeps it as an ordinary directory tree (snapshots stay browsable),
with `Record.PackageType` (a UTType identifier) on the root. The item reports
that type as its contentType with file-like capabilities; answering with
`.folder` is an `itemKindMismatch`. The content version is `pkg:<generation>`.
A local contents modify bumps the generation (`MarkPackage`), and so does a
rebase that brings a different tree (`Store.AdvanceBase`, prompts/157): any
change inside a package changes its directory ObjectID, so the root alone
tells. A commit doesn't, so the version fileproviderd got for a local edit
stands (as with files, prompts/050).
A contents modify and `package.materialize` are ordered by one session lock
(`Session.muPackage`), so a fetch returns one generation's tree with that
generation's version (prompts/149).
Descendants never reach the working-set change feed; a change inside is
reported as the package. Records faulted in from a snapshot stay plain
directories.

**Editing a file while its snapshot is uploading.** An upload can run for minutes
while the FileProvider path keeps mutating the same file. `BuildOverlay` freezes
each dirty file's content — hard-linking the delta file into a staging dir and
recording the captured generation — so the uploader reads the pre-edit bytes even
after a concurrent `UpdateContent` unlinks/replaces the delta file. `CommitSnapshot`
compares each item's current generation with the captured one: if it advanced
(edited mid-upload) the item stays **Content-modified** with the newer generation
(captured next snapshot) instead of being marked clean, so the mid-upload edit is
never lost. This is the correctness half of running reification and uploads on
separate repository handles (perf-improvement #3).

**Lock discipline (store vs. kopia).** The store's in-process mutex and its bbolt
transactions are only ever held across in-memory map operations and local point
reads/writes — **never** across a kopia call. The write path stages delta content
(`writeContent`) and the drain commits bbolt batches with the mutex released, and
the upload overlay reads the store through ordinary `Get`/`ChildrenOf` calls that
each lock and unlock, so a minutes-long `Upload` never blocks FileProvider-facing
store access. The only long-held lock is bbolt's OS **file** lock, held for the
subdomain's lifetime by the process running its session: KopiaWriter whenever it's
reachable (r/w, r/o and pinned alike), Provider.appex only for the in-process
read-only fallback. It is not on any request path. Because of it, external
inspection can't read a live store: `kvdump` (read-only) waits 3 s for a shared
lock and exits with `timeout`, without disturbing the domain. To read a live store,
clone it (`cp -c`, clonefile(2), atomic) and open the clone (runbook §4).

## 6. Read path (browse + reify)

- `enumerator(for: containerID)` → Go: walk that directory's DirEntry via
  `snapshotfs.EntryFromDirEntry(repo, de)`, return children as DirEntry JSON;
  Swift maps to `Item`s and records them in the metadata store.
  - A container that doesn't exist (or is deleted) fails with `noSuchItem`.
    A file, symlink or package lists nothing, without an error:
    fileproviderd also opens enumerators on documents, and a package is one
    (prompts/150).
- Pagination: kopia directories are read whole per directory (kopia has
  `fs.Directory.IterateEntries`); page in the Swift layer if a directory is huge.
  One `DirectoryEnumerator` fetches the list once and sorts it by name
  (UTF-8 bytes, Go's order), so one instance lists each child once. A page is
  the last name sent (prompts/164 decision 16; it was an offset, prompts/150),
  so a new instance resumed from a saved page continues after that name: a
  create or delete sorting before it neither repeats nor skips a child. A
  page we don't recognise starts over (pinned in `EnumeratorTests`).
  `enumerateChanges` on a directory answers "no changes, same anchor"
  (prompts/164 decision 17): changes reach fileproviderd through the working set only.
- `item(for:)` → metadata store lookup (fault from repo if missing).
- `fetchContents(for:)` → Go opens the file object (`repo.OpenObject`) and
  streams to the destination file.
- **Q6 *(resolved)*: partial/ranged fetch is a v1 requirement.** A core use
  case is viewing and interacting with a large archive of digital media assets;
  materializing whole files on every preview would be unacceptable. Implement
  `NSFileProviderPartialContentFetching` (`fetchPartialContents`,
  macOS 12.3+). The repo side is cheap: kopia's `object.Reader` is seekable, so
  only the content blocks covering the requested range are fetched and
  decrypted; `kfp_read` is already ranged. Needs macOS ≥ 12.3 — comfortably
  satisfied by Q11's macOS 26 target.
- **Holes (prompts/180).** A kopia snapshot has no holes: a sparse file's holes
  come back as zeros. The prefetch cache doesn't write all-zero 64 KiB
  blocks; it punches them as holes (`F_PUNCHHOLE`), and the APFS clone
  handed to `fetchContents` shares those extents. So a whole-file download
  (a coordinated read, a package such as a `.utm`, Download Now) of a sparse
  VM image lands sparse. `fetchPartialContents` is different: fileproviderd
  treats a hole in the returned file as not provided and asks again, so
  the clone for a partial fetch gets real zeros over the range it reports.
  A file materialized range by range (a plain `read` of a dataless file)
  therefore ends up fully allocated. The byte cap still counts region bytes,
  not allocated blocks.
- Symlinks: DirEntry supports them; map to `.symbolicLink` (fruitbasket shows how).
  A committed symlink's target is read from the repository for every item
  answer. If that read fails, the op answers `op-failed` (retried), never the
  symlink without `symlinkTargetPath` (the prompts/065 failure); the
  working-set feed leaves it out and keeps it owed (prompts/164 decision 21).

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
  - The post-upload commit reconciles only the items actually present in the
    uploaded manifest. An item created or renamed *after* the overlay was frozen
    isn't in that manifest; it is **skipped and left dirty** for the next
    snapshot, never treated as a fatal error. Aborting the whole commit on such a
    straggler was the stuck-badge bug: one file added as a snapshot started left
    every pending item dirty forever.
  - **The upload runs asynchronously** on the debouncer's goroutine; mutations
    and polling continue against the store meanwhile. An upload can take minutes
    over a slow network, so any snapshot that becomes due while one is in flight
    is **coalesced** into a single follow-up that the completing goroutine
    re-arms — otherwise mutations made during the in-flight window would sit
    un-snapshotted until the next edit or a restart (`session/debounce.go`).
  - **Bounded teardown.** Every upload is scoped to a session-lifetime context.
    An upload can block on a stalled repo backend, and the close-time flush waits
    for it; `close()` therefore cancels that context after a grace period
    (`snapshotCloseGrace`) so teardown always returns instead of hanging (a
    wedged upload previously left a zombie extension holding the subdomain).
    Abandoning a slow quit-time flush is safe: dirty content is durable in the
    delta area and re-snapshotted on the next open. Frozen content is hard-linked
    into a per-snapshot `staging/` dir; a run killed mid-upload leaves that dir
    behind, so it is swept at the next open (`SweepStaging`).
- **Q7 *(resolved)* — snapshot cadence**: debounce accepted — snapshot when the
  tree has been quiet for 30 s, max-latency cap 5 min, plus
  snapshot-on-subdomain-idle/app-quit; tunables in the app UI. **Requirement:
  statistics logging** around every snapshot push (and the rest of the
  pipeline) — designed in §9.1 — both for offline analysis during development
  and to feed a later-stage UI summary.
- **Q8 *(resolved, revised by prompts/126)* — conflicts**: per-item merge.
  Every commit rebases onto the kTLD's latest first, so another repo client's
  snapshot (another Mac, the kopia CLI, declutter) stays in the latest tree.
  Item rules (user decisions, 2026-12-07): content changed on both sides keeps
  ours; a metadata-only edit gives way; they deleted a folder we edited in →
  only our edited items come back; we deleted a folder they edited in → only
  their edited items come back; a folder's date alone is never a change.
  kopia has no compare-and-swap, so a commit can be overtaken while it
  uploads: it then merges the overtaking manifest three-way (`merge3`,
  B = the latest it rebased onto) into one more manifest, at most 3 rounds,
  and emits `commit.overtaken` if still overtaken. History keeps every
  manifest. (Until 2026-12-07 this was last-writer-wins over the whole tree:
  our commit, built on our base, dropped the other client's changes from the
  latest; that rolled declutter's all-music layout back on 2026-12-06.) Two
  r/w subdomains of one kTLD on one Mac are additionally serialized by the
  per-kTLD commit lock (prompts/124). Additional requirements:
  - **Conflict notices surfaced to the UI**: Go emits one `conflict.detected`
    event per item (`item`) or path (`path`, from a merge) both sides changed
    (Q2 callback) → app UI notice; also recorded in the statistics log.
  - **Read-only mode**: per-subdomain toggle in the app UI, passed as an option on
    `repo.open`; Go rejects all mutating ops and Swift advertises read-only
    capabilities. (Useful generally, and the safe answer for
    browse-only/media-archive subdomains.)
  - **Test framework requirement**: conflict detection and merge behavior must be
    verified under *asynchronous mutation* — a harness that mutates the repo
    via the kopia CLI concurrently with dirty local state (P8).
  - **kTLD gone (prompts/075, decided 2026-11-05)**: when every snapshot of
    a live r/w subdomain's kTLD has been deleted, the mount keeps
    committing, and its next snapshot recreates the kTLD from the mount's
    tree (the mount is the backup; edits are never held back). The new
    snapshot's lineage-parent tag names the deleted manifest. The app lists
    the subdomain as unavailable until then. Retention and maintenance removing
    snapshots is a normal event, so a pinned or live subdomain without its
    backing content is a state the app shows with a Remove action, not an
    error.
    Once maintenance has collected the deleted snapshots' contents, no
    commit can succeed (unchanged files point at collected objects), so
    the subdomain's commits are blocked instead of retried (decided
    2026-11-05, prompts/075 E2); only files already on the Mac survive.
  - Full three-way merge/conflict UI (fruitbasket's `Action` target) deferred.
- **Q9 *(resolved)* — feature cut**:
  - **No trash of our own.** `deleteItem` deletes and `.trashContainer`
    enumerates empty. A new domain is added with `supportsSyncingTrash =
    false` (prompts/172), so fileproviderd doesn't ask for the trash
    container. r/w items advertise `.allowsTrashing` (prompts/185): without
    it Finder offers only "Delete Immediately". With both, Finder's Move to
    Trash sends a `deleteItem` (recursive for a directory) and puts the item
    in the user's `~/.Trash`; the next commit drops it. This works only for
    a downloaded item: for a dataless one Finder offers "deleted
    immediately" instead (185, accepted; README Limitations). Read-only and pinned
    domains advertise no trashing. The flag is set only when a domain is
    added, so a domain added before 172 gets it after a remove and re-add;
    the capability needs no re-add. Recovery story
    (updated by [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]],
    which removed the `.snapshots/<ts>/` subtree entirely): "Restore from…"
    mounts the snapshot from before the deletion as its own separate,
    ephemeral r/o subdomain; copy the file out, or use "Put Back" to graft
    it into the live r/w subdomain by reference (no re-upload).
  - Finder decorations deferred; custom actions limited to the one "Fetch now"
    action required by Q4.
  - **Finder tags (prompts/112):** tags are part of the item's metadata (Q5)
    and are stored in the snapshot, so they roam with it. They arrive as the
    `com.apple.metadata:_kMDItemUserTags` xattr and/or
    `NSFileProviderItemFields.tagData`, and must be echoed back by
    `item(for:)` or Finder forgets them. **favoriteRank** stays declined
    (Finder tolerates that).
    - **Two encodings (prompts/159).** fileproviderd sends `tagData` as an
      NSKeyedArchiver plist `{v: 1, t: [[name, color], …]}` (guest macOS
      27.2); the xattr is a binary plist array of `"name\ncolor"` strings.
      kopia stores the xattr's encoding (`Item.tagXattr`), so a restore
      outside the mount carries tags Finder reads. `tagData` out is the
      stored xattr's bytes, which the header documents as valid input; a tag
      stored in the archive before 159 reads back converted and is rewritten
      on the item's next metadata change. Old snapshots keep the archive.
  - **Thumbnails (follow-on work):** without `fetchThumbnails`, Finder derives
    thumbnails by materializing content — acceptable in v1 because partial
    fetch (Q6) keeps that cheap for media formats whose preview data sits near
    the file head. Follow-on: implement
    `NSFileProviderThumbnailing.fetchThumbnails(for:requestedSize:)` with a
    thumbnail cache in the App Group container, generating via ranged reads
    (EXIF/embedded previews) so a thumbnail never forces a full-asset
    download from Storj.

## 8. Repository access, config, secrets

- Kopia config file + cache directory live in the App Group container so app
  and extension share them (`repo.Connect` writes config; `repo.Open` uses it).
- **Design constraint for any future cache (added 2026-09-14, from live
  data — [[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]/[[006-item-get-dominates-storm-call-volume]]):**
  `Provider.appex` is not a resident process. `com.apple.runningboard`
  reclaims and cold-restarts it roughly every 60–120s under sustained
  backlog-draining load (confirmed live, `log show` evidence in 087),
  wiping any purely in-memory state on every cycle. **A cache that only
  lives in process memory would be invalidated by the extension's own
  restart cadence before it could pay for itself** — this isn't a
  hypothetical, it's the actual observed lifecycle under the load
  conditions a cache would exist to help with. Any new cache aimed at
  cutting request latency or repo round trips must persist to the App
  Group container (alongside the existing `kopia/` config+cache,
  `credentials/`, and each subdomain's `store/` directory), not assume
  in-process memory survives between requests. `dir.enumerate`'s existing
  cache ([[005-dir-enumerate-cache]]) already follows this by accident of
  design: its `EnumeratedObjectID` marker lives in `store.bbolt` (on disk,
  in the container), not a Go-side map, which is exactly why it survives a
  relaunch instead of going cold every ~90 seconds like an in-memory cache
  would.
- Repository password: fetched by the Swift layer and passed into `repo.Open`
  through the FFI.
  - **Keychain only (implemented, prompts/013, 095, 096):** the whole connection —
    kopia's `storage` section, including the cloud credentials, and the password —
    is one JSON record in the data-protection keychain, shared app↔extension through
    a `keychain-access-groups` entitlement and synchronised through iCloud Keychain by
    default (class `AfterFirstUnlock`, so the background extension can read it while
    the screen is locked). **There is no config file and no credentials file on
    disk:** the Swift side passes the Go side an in-memory `config` (storage + a
    device-local caching section) and the kopia fork opens the repository from it
    (`repo.OpenWithLocalConfig`). On macOS an App Group is *not* usable as a keychain
    access group without the entitlement (SecItem\* returns `errSecMissingEntitlement`
    -34018, verified in P5), so a build without it cannot hold a repository.
  - **Scope of the first version:** `cdnread` and plain S3 with static keys only;
    role / session-token / web-identity / path-valued configurations are refused
    (`RepositoryPolicy`). `hostname`/`username` and mounts are per device and do not
    sync; a new Mac attaches the repository and the user mounts what they want, so
    the cost of a new device is predictable. Operational detail: runbook §8.1.
- Storj: supported via the fork's Storj storage backend;
  connection params entered in the app UI, stored in kopia config as usual.
- Concurrency: **two** `repo.Repository` handles per subdomain inside the extension
  process — one for reads (reification, enumeration, history, polling) and one
  for snapshot uploads — so a minutes-long upload doesn't contend with content
  reification (perf-improvement #3). kopia's own locking handles multi-client
  access, including these two in-process handles. The read handle is refreshed
  after each upload so listing/history/conflict detection see the new manifest.
  Both handles are refreshed at the start of every commit (under the kTLD's
  commit lock, the only place the upload handle is used): after a rebase onto
  another client's snapshot the overlay names objects only that client wrote,
  and a stale upload handle failed every commit with "object not found"
  (prompts/165).
- **Q10 *(resolved)*** — extension entitlements include outgoing network
  (Storj); no proxy requirements beyond what Go networking already supports
  (`HTTPS_PROXY` et al. via `net/http` defaults). Nothing extra to design.

## 9. Testing, debugging & observability

### 9.1 Statistics logging (requirement from Q7)

- A `stats` package in `gokopiafp` collects counters and timings across the
  pipeline:
  - snapshot: trigger reason (debounce/cap/manual/quit), duration, files
    hashed vs short-circuited, bytes hashed vs reused, manifest ID, errors;
  - content: fetch count, whole vs ranged, bytes served, latency percentiles;
  - store: write-queue depth, drain batch sizes, reconcile results;
  - sync: poll results (new/removed manifests), conflicts detected.
- Two consumers, both designed in from the start:
  1. **Offline analysis** (for us, now): events appended as JSON-lines to
     `stats/events.ndjson` in the subdomain's App Group container, size-rotated —
     `jq`-friendly; viewer script in `runbook.md`.
  2. **UI summary** (later stage): a `stats.get` op over `kfp_call` returns the
     current aggregate snapshot for an app-UI dashboard; the op ships in v1
     even though the UI panel comes later.

### 9.2 Runbook

- `runbook.md` at the repo root documents the operational surface: how to view
  extension logs, inspect the App Group container, dump the bbolt store and
  write queue, read the stats log, and reset a subdomain. Script tooling lives in
  `tools/` (e.g. `tools/kvdump.go`, `tools/logs.sh`, `tools/container.sh`).
- Every implementation prompt that adds a log, store, or tool must update
  `runbook.md` in the same change (stipulated in the §11 preamble).

### 9.3 Testing strategy

- **Test repo is mandatory tooling, built first** (the brief calls this out):
  - `tools/mkrepo.sh` creates a throwaway **filesystem-backed** kopia repo under
    `/tmp/kopiabrowser-testrepo` (password `test-password`), populates a fixture
    tree (nested dirs, small/large files, symlink, unicode names), takes 2–3
    snapshots with distinct edits between them.
  - Used by: Go unit tests (`gokopiafp`), FFI smoke tests, and manual extension
    debugging (point a subdomain at it — no Storj needed for dev).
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

## 10. Open questions — resolutions

| # | Question | Status |
|---|----------|--------|
| Q1 | Go↔Swift linkage | **Resolved**: c-archive Go library linked into the app/extension; **revised 2026-11-06**: on macOS r/w sessions run in the KopiaWriter launch agent (same archive), r/o without it (prompts/124) |
| Q2 | FFI granularity | **Resolved** (§3-Q2): 4 C symbols, ~15 JSON ops over `kfp_call` |
| Q3 | Snapshot exposure | **Resolved**: mutable top = latest + local mods; `.snapshots/<ts>/` r/o history required; thinning ⇒ subtree deletions |
| Q4 | External-change polling | **Resolved**: 15-min timer + "Fetch now" Finder custom action |
| Q5 | Item metadata (xattrs, tags, mode) | **Revised** (prompts/112): round-trips through kopia via the fork's `DirEntry.Attributes`; store stays the sole source of truth; limits in §5 |
| Q6 | Partial/ranged fetch | **Resolved**: required in v1 (media-archive use case) |
| Q7 | Snapshot debounce policy | **Resolved**: 30 s quiet / 5 min cap; statistics logging required (§9.1) |
| Q8 | Conflict handling | **Resolved** (revised by prompts/126): rebase before commit + per-item merge + three-way merge of an overtaking manifest + UI conflict notices + per-subdomain read-only mode + async-mutation test framework |
| Q9 | Feature cut | **Resolved**: no trash (recover via "Restore from…" a pinned-manifest r/o subdomain, [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]] — superseded the original `.snapshots/` recovery story); Finder tags round-trip as item metadata (Q5, prompts/112); thumbnails are documented follow-on work |
| Q10 | Appex network/proxy | **Resolved**: standard Go networking suffices |
| Q11 | Deployment target and arch | **Resolved**: **arm64 only**; deployment target **macOS 26 "Tahoe" and later** (stated as "macOS 25+" — Apple's numbering jumped 15→26 for the 2025 release; flag if macOS 15 Sequoia was meant). Comfortably above the 12.3 partial-fetch floor |
| Q12 | Kopia changes | **Revised** (prompts/112): kopia is the fork `github.com/rjkroege/kopia` used as a module, so kopia changes are possible — they land in the fork repo and this repo moves the pin. Still prefer solving in `gokopiafp`; **a kopia change is proposed and discussed with the user before it is made**, never done unilaterally |

## 11. Implementation plan — sub-agent prompts

Each prompt is self-contained, sized for one sub-agent, ordered by dependency.
Common preamble to prepend to every prompt:

> Repo: `/Users/rjkroege/tools/kopiabrowser`. Use `ugrep` for code search. For
> all Go commands set `GOMODCACHE=/Users/rjkroege/.go-mod`. The kopia library
> is the fork `github.com/rjkroege/kopia` (a Go module, see §3); never
> modify `fruitbasket-example/`; do not change kopia without discussing it
> with the user first (Q12). Read `design.md`
> first. If your change adds or moves a log, store, stat, or debugging tool,
> update `runbook.md` (and any script it references) in the same change.

### P0 — Test repository tooling
- Create `tools/mkrepo.sh` (and `tools/rmrepo.sh`) that: creates a
  filesystem-backed kopia repo at `/tmp/kopiabrowser-testrepo/repo` with
  password `test-password`, config at `/tmp/kopiabrowser-testrepo/config`;
  builds the `kopia` binary from the subtree (`go build ./kopia`) or uses
  `go run`; populates `/tmp/kopiabrowser-testrepo/source` with a fixture tree
  (≥3 levels, files 0 B–5 MB, a symlink, unicode filename, ≥50 files, plus one
  ≥50 MB "media asset" file to exercise ranged reads); takes three snapshots
  with documented edits between them.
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
    `repo.OpenObject` + `Seek` — include a test reading interior ranges of the
    50 MB fixture file and asserting byte equality without full materialization.
- DirEntry JSON encoding must be byte-compatible with
  `fs/localfs/shallowentry.go` placeholders.
- Unit tests against the P0 test repo (skip with a clear message if absent).
- Acceptance: `go test ./...` green; no kopia-subtree changes (report if any
  seem needed instead of making them).

### P2 — Delta store + overlay filesystem + snapshot creation (write side)
- In `gokopiafp/`:
  - Metadata/delta store per design §5.1: **bbolt** (`go.etcd.io/bbolt`),
    buckets `items` / `children` / `modified` / `meta`; bbolt canonical, no
    wholesale hydration — memory holds the pending-write overlay and the
    modified set only; mutations return after updating the overlay; a drain
    goroutine batches outstanding entries into bbolt transactions. Startup
    reconcile pass over the delta content area (`itemID.generation` naming)
    re-marks orphaned dirty content. Scale test: open time and heap must stay
    flat with ~100k registered items.
  - Overlay `fs.Directory` extending `fs/virtualfs`: clean nodes implement
    `snapshot.HasDirEntryOrNil` returning stored DirEntries; dirty files read
    from `content_path`; structural changes come from the store; `.snapshots`
    never appears in the overlay.
  - `CreateSnapshot(handle, source) (newManifestID, updatedEntries, error)`
    using `snapshotfs.NewUploader` + `snapshot.SaveSnapshot`; afterwards
    refresh stored DirEntries, clear dirty flags, GC delta content.
  - `stats` package per §9.1: counters/timers + ndjson event log + aggregate
    query (backs the `stats.get` op); instrument store and snapshot paths.
- Tests: modify 1 of 50 fixture files → snapshot → assert uploader stats show
  ~1 file hashed; `kopia diff` between manifests shows exactly the edit;
  rename/delete/create-dir cases; kill-and-reconcile test (enqueue, drop the
  drain, reopen store, assert dirty state recovered).
- Update `runbook.md`: bbolt/store layout, `tools/kvdump.go`, stats log format.
- Acceptance: `go test ./...` green; short-circuit behavior asserted, not assumed.

### P3 — C FFI layer and build packaging
- `gokopiafp/ffi/`: the 4 `//export` functions per design §3-Q2 (`kfp_call`,
  `kfp_read`, `kfp_free`, `kfp_set_event_callback`) and the ~15 `kfp_call` ops
  listed there. Stable error envelope `{ "error": { "code":…, "message":… } }`.
- `Makefile` target building `libkopiafp.a` + header for `darwin/arm64` only
  (Q11), `-buildmode=c-archive`.
- Smoke test: tiny C or Swift-PM test program that opens the P0 repo, lists
  root, reads one file, byte-compares with the fixture.
- Acceptance: `make libkopiafp.a` from clean checkout; smoke test passes.

### P4 — Xcode project skeleton
- `app/` Xcode project, modeled on fruitbasket's target layout but minimal and
  fresh: `KopiaBrowser` (app), `Provider` (appex stub `main.swift`),
  `KopiaExtension` (framework: extension logic), shared `Common` if needed.
- Deployment target macOS 26, architecture arm64 only (Q11) — no Rosetta/
  universal handling anywhere in the build.
- App Group container; entitlements per fruitbasket's (network client for the
  extension); app UI: connect-to-repo form (config path or Storj params +
  password → Keychain), add/remove subdomain buttons, per-subdomain read-only
  checkbox (Q8), Refresh and "Snapshot now" buttons (wired in later prompts).
- Link `libkopiafp.a`; Swift `KopiaFFI` wrapper class over the C calls with
  Codable request/response structs; a build phase (or documented `make` step)
  producing the archive before Xcode builds.
- Acceptance: app builds, launches, can add a subdomain that appears in Finder
  (extension may still return an empty root).

### P5 — Read-only browsing in the extension
- Implement `item(for:)`, `enumerator(for:request:)`, enumerators with initial
  enumeration + paging, `fetchContents(for:)` (whole-file streaming) **and**
  `fetchPartialContents` (`NSFileProviderPartialContentFetching`, Q6) backed by
  ranged `kfp_read`; Item mapping (DirEntry → `NSFileProviderItemProtocol`:
  name, type incl. symlink, size, dates, capabilities = read-only set for
  now), itemVersion from ObjectID.
- Metadata store consumed via FFI (store lives in Go per P2, so Swift stays thin).
- Working-set enumerator + sync anchor = manifest ID.
- Acceptance: against the P0 repo subdomain — Finder browses the fixture tree,
  opens a file, content matches; Quick Look on the 50 MB fixture asset does
  not fully materialize it (verify via stats log: ranged reads only).

### P6 — History (`.snapshots/`), polling & fetch-now  *(done)*
- Virtual read-only `.snapshots/<RFC3339-timestamp>/` tree per design Q3.
  Item IDs are **reversible** `snap:<manifestID>:<base64url(path)>` rather than
  an opaque hash — this satisfies the "stable, no store row" intent AND lets a
  historical item resolve cold (from its ID alone, after a restart), which a
  bare hash cannot. Collision-suffixed timestamp folder names, read-only
  capabilities, synthetic (never in the delta store → excluded from uploads).
- Manifest polling (Q4): 15-min timer + Finder "Fetch Now" custom action +
  app Refresh, all via `signalEnumerator(.workingSet)`. The **working-set
  change feed** is the propagation channel: `enumerateChanges` diffs the live
  repo against a persisted **reported set** (what the system's view reflects,
  in the store — NOT live-at-anchor, or a deletion between anchor sample and
  change enumeration would be invisible), reporting `didUpdate` for new
  manifest folders and `didDeleteItems` for thinned ones.
- **Manifest-cache refresh:** a kopia repository handle caches the manifest set
  at open; the session calls `Repository.Refresh` before every listing so
  CLI/other-client snapshots become visible. (This, not the working set, was
  the crux of live propagation.)
- Acceptance **(verified via `tools/testsnap.sh accept`)**: CLI-created
  snapshot appears in `.snapshots/` after Refresh; CLI-deleted manifest's
  folder disappears; historical files read-only; cold historical reads work.
  Propagation is a few seconds behind the signal (system working-set sync
  cadence), not instant.

### P7 — Write path in the extension  *(done)*
- `createItem`, `modifyItem` (contents + rename + reparent), `deleteItem`
  (real delete — no trash, Q9) route to the Go delta store via FFI. Mutable-top
  items advertise read-write capabilities; history and r/o subdomains stay
  read-only.
- **Debounce lives in Go** (`session/debounce.go`, per the Q2 op table): each
  mutation `schedule()`s a snapshot; it fires after 30 s quiet, capped at
  5 min, plus a synchronous flush on session close and a re-arm at open if the
  store reopens dirty (crash recovery). Manual trigger: a Finder **"Snapshot
  Now"** custom action (`snapshot.create`) — the app-UI button can't reach the
  extension's session cross-process, so it points users at that action.
- **Read-only mode** (Q8): mutating ops rejected in Go (`CodeReadOnly`) and
  read-only capabilities in Swift. A refused `createItem`/`modifyItem` is
  `.cannotSynchronize` (keeps the local change, shows an error, no retry);
  a refused `deleteItem` is `.deletionRejected` (the item comes back).
  Never `.noSuchItem` (prompts/135).
- **Mode changes** (prompts/135): the store records the mode its items were
  last reported in (`capsMode` meta; missing = r/w). A session that opens
  in the other mode (writer off, or back) returns `capsResync`; the
  Provider signals the working set, and the feed re-reports every
  registered item, one `suggestedBatchSize` batch per call (1000 when
  none is passed) with `moreComing`, before recording the new mode. It
  shares the reply's page with the ordinary feed (prompts/161). Back
  in r/w, the Provider also calls `signalErrorResolved` for
  `.cannotSynchronize`, so writes refused while r/o upload.
  A domain configured r/w waits about 30 s for the KopiaWriter at session
  open (`WriterRetryPolicy`) before falling back to in-process r/o, so a
  slow writer start doesn't flip the mount. While such a forced-r/o
  session is open, the Provider tries the writer every 30 s; when it
  answers, the forced sessions close and reopen r/w through it. Each
  session keeps the transport it was opened with, so configured-r/o and
  pinned sessions stay in-process until they close (prompts/135 "Review
  fixes"). Every item gets the capabilities of the session that answered
  it (`Extension.makeItem(_:from:)`), never of a second `session()` call,
  so items always match the mode `capsMode` records (prompts/146).
- **Conflict detection** (Q8): originally LWW (commit against our base, emit
  `conflict.detected` if the latest had moved). Replaced by prompts/126: the
  commit rebases onto the latest and reports conflicts per item.
- On `snapshot.completed`, signal the working set so the newly-clean items pick
  up their kopia content versions and the snapshot appears under `.snapshots/`.
- Acceptance **(verified)**: `tools/testsnap.sh write-accept` edits/creates/
  deletes in the mounted subdomain → after the debounce window a new manifest
  exists and `kopia diff` shows exactly those three changes. Go tests cover the
  debounce (coalesce / max-latency cap / flush-on-close), read-only rejection,
  writes-into-`.snapshots` rejection, and conflict detection.

### P8 — End-to-end hardening, conflict framework & arbitrary-repo config  *(done)*
- **`tools/e2e.sh`** gate: Go suites + live history-propagation
  (`testsnap.sh accept`) + live write path (`testsnap.sh write-accept`), fixture
  restored afterward. Verified green (`3 passed, 0 failed`).
- **Async-mutation conflict framework** (Q8): `TestConcurrentWriterConflict` —
  a writer advances the kTLD while the session holds dirty edits; since
  prompts/126 it asserts the per-item merge: `conflict.detected` naming the
  file both changed, ours kept for it, the other writer's other change in the
  latest, and its snapshot still in history.
- **Error paths** (`errorpath_test.go` + `session.openErrorCode`): wrong
  password → `bad-password`, missing repo → `repo-not-found`, offline backend
  (Storj) → `repo-unreachable`, mapped to `notAuthenticated` /
  `serverUnreachable` in the extension. (The `VerifyObject`-on-GC'd-object
  re-hash fallback from the original plan is moot: a clean base file's content
  exists only as that object, so if maintenance removed a still-referenced one
  the data is already gone — we surface a clear error instead. No subtree
  change was needed anywhere in P0–P8.)
- **Arbitrary-repo configuration (replaces the filesystem-only connect):** the
  tool imports a kopia config the user built with the CLI — any backend,
  including Storj. The app copies the config into the App Group container and
  redirects its cache there (the sandboxed extension only reads the container);
  the storage section is backend-agnostic so nothing else changes. UI section
  *"Use an existing kopia config"* + `--import-descriptor` scripting hook.
  **Verified** by creating a second filesystem repo via the CLI and importing
  it — the subdomain browsed its distinct content and history. Storj works by the
  same path (network entitlement present); the user supplies the config at run
  time. Instructions: runbook §8.
- Acceptance: e2e green; conflict framework green; config-import validated
  end-to-end; runbook updated.

## 12. Deliverables recap for this design stage

- This document — **all questions Q1–Q12 resolved**; §10 records the decisions.
- `runbook.md` — operational/debugging runbook, kept current by every
  implementation prompt.
- After sign-off: execute P0→P8, each as a sub-agent run with the preamble
  from §11; kopia changes (if ever needed) are discussed first and land in the fork (Q12).
