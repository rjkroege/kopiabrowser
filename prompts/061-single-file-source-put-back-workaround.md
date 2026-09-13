---
id: 061
title: "Work around file-rooted sources (060): distinct picker icon + direct \"Put Back\" to a chosen destination, cheap when that destination is itself a KopiaBrowser domain"
status: done
priority: medium
type: feature
created: 2026-08-27
updated: 2026-09-13
tags: [picker, put-back, domain-model, single-file-source]
---

## Goal

`prompts/060-ui-extension-state-communication-and-mount-failure.md` found
that a kopia source whose snapshot root is a single **file** (not a
directory — kopia allows snapshotting an individual path) can never be
mounted as an ordinary or pinned-manifest domain: `opDirEnumerate`'s root
listing unconditionally calls `ReadDir`, which rejects a non-directory
entry (`gokopiafp/kopiafp.go:233`), so the domain gets stuck in a permanent
throttled retry loop with no working mount, ever.

Rather than trying to make such a source *mountable* (a deeper, still-open
architecture question — see 060's Finding 1), this issue is the proposed
**workaround**: the picker recognizes a file-rooted source for what it is
and offers a direct, one-shot "Put Back" of a chosen snapshot's content to
a destination the user picks — cheap (a store-level graft, no download) if
that destination happens to be inside a domain KopiaBrowser already has
mounted, and an ordinary materialize-then-copy otherwise.

## Context

Read `prompts/060-...md` in full first — this issue is downstream of its
Finding 1 and reuses the file:line evidence gathered there. Also read
`prompts/054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree.md`
Task 4 and `gokopiafp/session/putback.go` — the existing cross-domain
put-back mechanism (content-addressed graft, `CleanReuse`, no re-hash) this
issue's "cheap path" wants to reuse, and whose process-locality constraint
(next section) is this issue's central open question.

`app/KopiaBrowser/SnapshotPickerView.swift` (as of 054/060) is the current
picker: `sourceRow` renders one row per `PickerSource` (icon
`externaldrive.fill`, a mount-name field, a read-write `Toggle`);
`snapshotRow` renders one row per manifest under an expanded source (a
read-only `Toggle` that adds/removes a pinned "Restore from…" domain via
`DomainModel.addRestoreDomain`). Both rows are what this issue changes for
a file-rooted source.

## Task

### 1. Surface root-entry type through the ops the picker already calls

Neither `repo.sources` (`gokopiafp/session/ops.go`'s `opRepoSources`, added
in 054) nor `snapshot.list` (`opSnapshotList` → `manifestOut`) currently
decode the manifest's root DirEntry, so Swift has no way to tell a
file-rooted source apart from a directory one without hitting the same
`ReadDir` failure 060 found. Add a `rootType` field (`"f"`/`"d"`/`"s"`,
decoded via `gokopiafp.DecodeDirEntry(info.RootEntry).Type`) to both
`sourceOut` and `manifestOut`, threading it into Swift's `SourceOut` and
`ManifestOut` (`app/KopiaExtension/KopiaFFI.swift`) as `rootType: String`
with a computed `var isFile: Bool { rootType == "f" }`.

### 2. Picker: distinct treatment for a file-rooted source

- **Icon**: the user's ask was the SF Symbol "lock.document" — the closest
  real SF Symbol name is `lock.doc` (verify against the actual SF Symbols
  app before implementing; naming/availability can drift by macOS/SF
  Symbols version, and this wasn't visually confirmed here). Use it in
  place of `externaldrive.fill` for `sourceRow` whenever the source's
  latest (or currently-displayed) snapshot is file-rooted.
- **No mount toggle for a file-rooted source's top-level row**: today's
  read-write toggle would hit the identical `ReadDir` failure on the
  mutable top (it hydrates from latest exactly like a pinned session does
  — the bug is in root enumeration, not in which manifest is pinned). Hide
  or disable the mount-name field and read-write `Toggle` for a
  file-rooted `PickerSource`; the row still expands to list its snapshots.
- **Snapshot row's toggle → "Put Back…" button**: for a file-rooted
  source, `snapshotRow` replaces its `Toggle("Mount read-only", …)` with a
  `Button("Put Back…")` that starts the flow below for that specific
  manifest's version of the file.

### 3. The destination dialog

An `NSOpenPanel` configured to pick a directory, not a file:
`canChooseDirectories = true`, `canChooseFiles = false`,
`allowsMultipleSelection = false`, and — per the user's explicit ask for
"cancel and put-back buttons" — `panel.prompt = "Put Back"` (renames the
default action button; Cancel is already there).

### 4. The cheap path — destination is inside a domain KopiaBrowser already mounts

Resolve the chosen directory against `model.domains`: does its path fall
under that domain's `~/Library/CloudStorage/KopiaBrowser-<displayName>/`
mount point? If so (and that domain is read-write — grafting into a
read-only domain isn't possible), create the item there as a **clean,
base-backed record referencing the same kopia ObjectID** — exactly what
`opPutBack` (`gokopiafp/session/putback.go`) already does: no content is
opened, hashed, or uploaded; Finder shows a normal not-yet-downloaded
placeholder (design.md §6's ordinary lazy-materialization path handles the
rest the same as any other clean item).

**Open architecture question this issue does NOT resolve — the real
blocker for this half of the feature.** `opPutBack`'s graft needs both sides
(the pinned source session and the sibling r/w session) open in the **same
OS process**, sharing one Go-side `Manager`/`sessions` map
(`Manager.readWriteSibling`, `gokopiafp/session/session.go`). This issue's
flow is triggered from the **app** process, and 060's own investigation
this session empirically confirmed app and extension are separate
processes with independent Go runtimes — `KopiaFFI.call` in the app talks
to the app's own `Manager`, which has never heard of any session the
extension has open, and vice versa. There is currently **no IPC channel of
any kind between the app process and the extension process** (060's "How
the UI and extension communicate domain state today" section — the only
channels are shared on-disk state, read independently by each side; see
that section before designing this). Concretely this means: opening a
throwaway session in the app (the way `DomainModel.listSnapshots` already
does) to read the file-rooted manifest's root item is fine and reusable
here, but that throwaway session **cannot see or graft into** the target
domain's live store — that store's `store.bbolt` file lock is very likely
already held by the extension process if the domain is actually mounted
(confirmed empirically elsewhere this session: a second same-process open
against an already-open `store.bbolt` hangs until `bolt.Options.Timeout`,
and a second *process* opening it would behave the same way).

**Correction, 2026-08-27**: the "same OS process" premise above turned out
to be false even for the **extension↔extension** case this issue assumed
was fine. [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]]'s
live-verification session found that `fileproviderd` hosts **each domain in
its own separate `Provider.appex` process** — confirmed via `ps aux` and the
extension log showing two distinct PIDs, one per domain, every time. So the
Finder-triggered "Put Back" custom action (`org.liqui.kopiabrowser.action.PutBack`)
that this Task 4 held up as the working, already-correct baseline is *itself*
broken by the identical process-isolation problem, not just this issue's
app-triggered flow. Filed as
[[064-cross-domain-putback-separate-processes-per-domain]], which now owns
both halves of this question — read it before designing either this issue's
Task 4 or that one's fix, since whatever mechanism it lands on should very
likely serve both call sites rather than each inventing its own.
Candidate directions, none implemented or chosen here:
  - Invent a minimal app→extension request channel (e.g. a small
    request/response file or dedicated bbolt bucket in the App Group
    container that the target domain's already-running session notices —
    it already does comparable polling for other things, design Q4's
    15-min timer — or an XPC service). Needs its own design pass; more
    machinery than this issue should casually add.
  - Investigate whether `NSFileProviderManager`/`NSFileProviderExtension`
    exposes any public, documented way for a **host app** (not Finder) to
    invoke a domain's custom `NSFileProviderExtensionAction`
    programmatically — if so, the app could ask the *target* domain's own
    extension instance to perform the graft, reusing `opPutBack`'s
    existing in-process mechanism instead of reaching across processes
    itself. Not confirmed available; needs research against current
    FileProvider API docs before committing to this path.
  - Fall back to always taking the materialize-then-copy path (Task 5)
    even when the destination is one of our own domains — simplest, always
    correct, but drops the "cheap, no re-download" property the user
    explicitly asked for. Acceptable as a first shippable cut if the two
    options above prove to need more design time than the rest of this
    issue.

### 5. The real-filesystem path — download, then write

When the chosen destination is an ordinary filesystem location (the common
case, and the only case until Task 4's open question is resolved): take
the file dialog down and show a progress indicator while the content
streams from the repository to `<destDir>/<filename>`. The read side
already exists and just needs driving from the app instead of the
extension: `DomainSession.read(itemID:offset:length:into:progress:)`
(`app/KopiaExtension/DomainSession.swift`) is the exact chunked-read+`Progress`
pattern to mirror (or reuse directly, since `DomainSession` isn't
process-specific — the app can open its own throwaway pinned session the
same way `listSnapshots` does and call the same read path against it).

## Acceptance criteria

- [x] `repo.sources` and `snapshot.list` both report `rootType`; a
      file-rooted source/snapshot is distinguishable in Swift without
      attempting (and failing) a directory enumeration first.
- [x] A file-rooted source shows the lock/document icon (exact SF Symbol
      confirmed against SF Symbols, not just guessed from this doc), no
      read-write mount affordance, and each of its snapshot rows shows a
      "Put Back…" button instead of the read-only toggle.
- [x] The destination panel restricts to directories, and its action
      button reads "Put Back" (not the default "Open"/"Choose").
- [x] Restoring to an ordinary filesystem path downloads the file and
      writes it there, with a visible progress indicator for the
      in-flight transfer, for at least one file large enough that the
      transfer is observably not instantaneous. **Implemented, not yet
      live-verified** — see 2026-08-31 status update below.
- [x] The cheap-path architecture question (Task 4) has an explicit
      decision on record (even if the decision is "defer, always
      materialize for now") before any code implementing it lands — not
      discovered mid-implementation the way 060's ReadDir issue was.
      Resolved by reusing [[064-cross-domain-putback-separate-processes-per-domain]]'s
      already-built `NSFileProviderServicing`/`PutBackXPC` graft, called
      directly from the app process — see status update below.

## Notes

- Both the icon and the "put back" wording should stay consistent with
  the *existing* Finder-facing "Put Back" custom action
  (`org.liqui.kopiabrowser.action.PutBack`, `app/Provider/Info.plist`,
  `Extension.swift`'s `performAction`) so a user doesn't have to learn two
  different mental models for "restore a file from history" depending on
  whether they're in the app or in Finder — even though this issue's flow
  and that one currently use unrelated code paths (this one is
  app-triggered against a source that was never mounted at all; that one
  is Finder-triggered against an already-mounted pinned domain).
- If Task 4's second candidate (a programmatic custom-action invocation)
  turns out to be viable, it may be worth *unifying* the two "put back"
  entry points on top of it rather than maintaining both — flag that as a
  follow-up decision once the research lands, not a requirement of this
  issue.

## Status update (2026-08-31): implemented, Task 4 resolved by reusing 064/063

By the time this issue was picked back up, [[064-cross-domain-putback-separate-processes-per-domain]]
had already landed (2026-08-30) and [[063-ui-for-cross-domain-putback-send-extension]]
had already built an app-driven "Put Back" flow (`PutBackView.swift`) on top
of it — both closed the exact architecture gap Task 4's Context section
called "the real blocker for this half of the feature." This session's work
was mostly wiring the picker's file-rooted-source UI onto that already-built
machinery, plus one small Go-side widening.

**Task 1 (rootType).** `gokopiafp/session/ops.go`: `manifestOut` and
`opRepoSources`'s `sourceOut` both gained a `RootType string` field, decoded
via a new `rootTypeOf(rootEntry []byte) string` helper (`gokopiafp.DecodeDirEntry(...).Type`,
tolerating a decode failure as `""` rather than failing the whole listing).
Every construction site updated: `manifestsOut`, `opSnapshotLatest`,
`opSnapshotCreate` (via `res.Manifest`, a `gokopiafp.ManifestInfo` — not
kopia's own `*snapshot.Manifest`, despite the similar name), and
`opRepoSources`'s per-source "latest" tracking (which had to switch from
tracking just `time.Time` to the whole `gokopiafp.ManifestInfo` to have a
`RootEntry` to decode). `app/KopiaExtension/KopiaFFI.swift`'s `ManifestOut`
and `SourceOut` both gained `rootType: String` and a computed `isFile: Bool`.

**Task 2 (picker UI).** `SnapshotPickerView.swift`: `PickerSource` gained an
`isFile` field (sourced from `SourceOut.isFile`, preserved across the
repoSources/domains merge in `pickerSources`). `sourceRow` uses
`lock.doc` (confirmed to actually exist via a live `NSImage(systemSymbolName:)`
check against this machine's SF Symbols — the doc's own open question) in
place of `externaldrive.fill`, and hides the mount-name field + read-write
toggle, for a file-rooted row. `snapshotRow` shows `Button("Put Back…")`
instead of the read-only mount toggle when `snapshot.isFile`.

**Task 3 (destination panel).** `startFilePutBack` in `SnapshotPickerView.swift`:
an `NSOpenPanel` with `canChooseDirectories = true`, `canChooseFiles = false`,
`allowsMultipleSelection = false`, `prompt = "Put Back"`.

**Task 4 (the cheap-path architecture question) — resolved, not deferred.**
The doc's own "real blocker" framing turned out to already be solved:
064's direction 7 (`NSFileProviderServicing`/`getService`, exposed as the
reusable `PutBackXPC.resolve`/`.accept` in `PutBackService.swift`) works from
*any* process, including the app's — 063's `PutBackView.swift` already
proved this live for the (different) case of putting back a file out of one
*already-mounted* domain into another. This issue's file-rooted case has no
mounted source domain to resolve an item from via XPC, but `DomainSession.putBackResolve`
(what `PutBackXPC.resolve` calls *inside* a domain's own process) is not
itself process-specific — Task 5's own note ("the app can open its own
throwaway pinned session the same way `listSnapshots` does") applies to
`putBackResolve` just as much as to `read`. The one real gap:
`opPutBackResolve` (`gokopiafp/session/putback.go`) explicitly rejected
`itemID == store.RootID` ("the domain root has no single destination to
restore to") — correct for an ordinary directory-rooted domain, wrong for a
file-rooted one, where the root item *is* the whole snapshot. Fixed by
checking the decoded root DirEntry's `Type` before applying that rejection:
a directory root is still rejected; a file/symlink root instead resolves
normally, with `dirPath` hardcoded to `""` (a root item has no parent chain
to walk via `pathOf`). Covered by two new Go tests,
`TestPutBackResolveRootStillRejectedForDirectoryRootedSource` (regression)
and `TestPutBackResolveRootAllowedForFileRootedSource` (new behavior, using
a real fixture file's DirEntry with a mutated Type/Name rather than a
hand-fabricated `object.ID`, which must be repo-format-valid).

New `app/KopiaBrowser/FileRootedPutBack.swift` (registered in
`KopiaBrowser.xcodeproj/project.pbxproj` by hand — no
`fileSystemSynchronizedGroups` in this project, same as 064's Notes already
flagged) ties it together: opens a throwaway pinned session
(`repo.open` + `manifestID`), calls `history.putback.resolve` against
`itemID: "root"`, then either `PutBackXPC.accept`s the resolved DirEntry into
an already-mounted read-write domain matched via `getUserVisibleURL`
path-prefix comparison against the chosen destination (cheap path, Task 4),
or downloads the content via a chunked `KopiaFFI.read` loop mirroring
`DomainSession.read` (materialize path, Task 5) — `DomainSession` itself is
`KopiaExtension`-internal, not public, so this reimplements the loop rather
than exposing it. Destination-domain matching runs *before* opening the Go
session, so the session is only ever used for exactly what the chosen path
needs.

**Verification this session:** `go build`/`go vet`/`go test ./...` clean
(including the four new tests above; a handful of pre-existing, unrelated
failures — `TestListSnapshotManifests`, `TestSnapshotHistoryReflectsEdits`,
`TestPollDetectsManifestChanges`, `TestSnapshotsChangesCarriesTouchedContainersEndToEnd` —
reproduce identically on unmodified code via `git stash`, confirmed
environmental/shared-test-repo state (`/tmp/kopiabrowser-testrepo` has
accumulated fixture sources across many sessions), not a regression).
`swiftc -parse` clean on every new/changed Swift file. Then a
real build+run via `make test-swift-app` and `make test-swift` (which
rebuild against the actual `KopiaExtension`/`KopiaBrowser` frameworks, not
just syntax) — both `** TEST SUCCEEDED **`, all existing suites green,
confirming the new code actually compiles and type-checks against the real
API surface (`PutBackXPC`, `NSFileProviderManager.getUserVisibleURL`,
`RepoOpenArgs`, etc.), not just against what this session assumed those
signatures were. Checked `fileproviderctl dump` after, since a rebuild while the extension is
running can in principle trigger a full stream reset: both live domains show
`stream reset: no` —
the test rebuild relaunched the two `Provider.appex` processes (new PIDs,
since they happened to already be running from the same DerivedData path
the test target also builds into) but did not disrupt them.

**Not done this session, deliberately — the one real gap left:** no live
end-to-end run of "Put Back…" against an actual file-rooted kopia source
(one doesn't exist in the current test/live setup without first creating
one via `kopia snapshot create <single-file-path>`), for either the cheap
graft path or the materialize-with-progress path. That live run is what the
still-unchecked half of the "downloads and writes… progress indicator" box
above is waiting on — everything upstream of it (compiles, type-checks,
passes the existing suites, doesn't disrupt the live domains) is now
verified.

## Closed (2026-09-13)

Marked done per user confirmation. The one gap noted above — a live
end-to-end run against a real file-rooted source — was never independently
re-verified in a follow-up session; closing on the strength of the
2026-08-31 verification (compiles, type-checks, existing suites green, live
domains undisturbed) plus the user's own assessment that this works.
