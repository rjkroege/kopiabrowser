# Proposal: a fake-repo test for interleaved mutation / snapshot / cull sequences

## 1. The coverage gap

`session/session.go`, `session/snapshots.go`, and `session/debounce.go` orchestrate
the interesting lifecycle logic — poll, rebase-to-latest, the working-set change
feed, the debounced auto-snapshot — but the tests that exercise them
(`session_test.go`, `write_test.go`, `snapshots_test.go`, …) all start with:

```go
if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
    t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
}
```

They require a **real on-disk kopia repository** at `/tmp/kopiabrowser-testrepo`
built by `tools/mkrepo.sh`. Consequences:

- **They are skipped by default** (CI without the fixture, a fresh checkout, `go
  test ./...` on a clean box) — so the lines report as covered only when someone
  has run `mkrepo.sh`, and never in the common case.
- **They snapshot into throwaway sources to avoid mutating the shared fixture**,
  so each test does one or two ops and one snapshot. Nothing drives a *long
  interleaved timeline*.
- **Nobody removes a manifest out from under a live session.** Real kopia
  maintenance culls old snapshots and GCs unreferenced content asynchronously.
  The code has whole branches for "a manifest I knew about is gone" that no test
  reaches:
  - `poll()`'s `Removed` branch (`snapshots.go:399`) — prev manifest no longer
    in `current`.
  - `rebaseToLatest()` when our recorded `baseManifest` has been culled
    (`snapshots.go:472`).
  - `ManifestRoot` / `ReadDir` returning an error because the user is browsing
    `.snapshots/<snap>` at the moment it gets culled (`snapshots.go:86`, `:162`)
    — the error-return paths, not the happy path.
  - the `snapshots.changes` working-set feed emitting `Removed` folder IDs.

The goal: a fast, fixture-free, deterministic test that plays a **scripted
timeline of filesystem mutations interleaved with snapshots and simulated
maintenance culls**, and asserts the session survives and reports correctly.

## 2. What has to be mocked — and why the seam is narrow

`Session` holds a concrete `repo *gokopiafp.Repo` (`session.go:59`). Across the
whole package it is used through exactly nine calls:

| Method | Callers | Nature |
|---|---|---|
| `ReadDir(ctx, dirEntryJSON) ([][]byte, error)` | browse, history, rebase, putback | content-addressed **read** |
| `ReadFile(ctx, deJSON, off, buf) (int, error)` | `Read` | content-addressed **read** |
| `ManifestRoot(ctx, manifestID) ([]byte, error)` | `.snapshots` browse | **read** |
| `ListSnapshotManifests(ctx, source) ([]ManifestInfo, error)` | poll, list, anchor | **read** |
| `LatestSnapshot(ctx, source) (ManifestInfo, error)` | rebase, debounce | **read** |
| `Refresh(ctx) error` | poll, rebase | **read** (cache flush) |
| `Close(ctx) error` | teardown | lifecycle |
| `CreateSnapshot(ctx, st, source, trigger, rec) (SnapshotResult, error)` | debounce, `snapshot.create` | **write** |
| `gokopiafp.Rebase(ctx, repo, st, root, id) (RebaseResult, error)` | `rebaseToLatest` | read-only helper |

The key observation that makes this cheap:

> **Everything except `CreateSnapshot` is a read against a content-addressed
> store, and `Rebase` touches the repo through only one method — `ReadDir`
> (`rebase.go:70`).**

Only `CreateSnapshot` needs the real kopia machinery (`r.upload`,
`repo.WriteSession`, `BuildOverlay` — `createsnapshot.go:45-60`). So a fake can
serve the entire read/list/rebase/poll surface with an in-memory model, and the
**real `Rebase` logic runs unchanged against the fake** — we are not
reimplementing rebase, only feeding it fake content.

### The seam

Introduce one interface in package `session` (this is the only production change,
and it is behavior-preserving):

```go
// repoBackend is the slice of *gokopiafp.Repo the session depends on. It exists
// so tests can substitute an in-memory fake; production always uses the real Repo.
type repoBackend interface {
    ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error)
    ReadFile(ctx context.Context, deJSON []byte, offset int64, buf []byte) (int, error)
    ManifestRoot(ctx context.Context, manifestID string) ([]byte, error)
    ListSnapshotManifests(ctx context.Context, source string) ([]gokopiafp.ManifestInfo, error)
    LatestSnapshot(ctx context.Context, source string) (gokopiafp.ManifestInfo, error)
    Refresh(ctx context.Context) error
    CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (gokopiafp.SnapshotResult, error)
    Rebase(ctx context.Context, st *store.Store, newRootJSON []byte, newManifestID string) (gokopiafp.RebaseResult, error)
    Close(ctx context.Context) error
}
```

Then:

1. Change the field to `repo repoBackend` (`session.go:59`).
2. `*gokopiafp.Repo` already satisfies eight of these. Add one thin method so it
   satisfies the ninth, wrapping the existing free function:
   ```go
   func (r *Repo) Rebase(ctx context.Context, st *store.Store, root []byte, id string) (RebaseResult, error) {
       return Rebase(ctx, r, st, root, id) // existing free func, unchanged
   }
   ```
3. Change the one call site `gokopiafp.Rebase(ctx, s.repo, …)` →
   `s.repo.Rebase(ctx, …)` (`snapshots.go:486`).

No production behavior changes. Everything that builds a real session keeps
assigning a `*gokopiafp.Repo`; the field just widens to the interface.

## 3. The fake: an in-memory content-addressed repository

The fake is the "mock repo." It models kopia's essential property — **content
addressing with dedup** — because `Rebase` and putback rely on it (identical
ObjectID ⇒ unchanged subtree ⇒ pruned; `rebase.go` header, `putback.go:81`).

```go
type fakeRepo struct {
    mu    sync.Mutex
    files map[string][]byte             // OID -> file bytes
    dirs  map[string][][]byte           // OID -> child DirEntry JSON blobs
    snaps []gokopiafp.ManifestInfo      // append order == chronological
    // fault injection knobs:
    culled map[string]bool              // manifest IDs a maintenance pass removed
}
```

**Minting ObjectIDs deterministically** gives real dedup. A directory's OID is a
hash of its sorted children's `(name, type, oid)`; a file's OID is a hash of its
bytes. Encode it as a kopia `object.ID` so `DecodeDirEntry` / `ObjectID.String()`
round-trip exactly as production expects:

```go
func oid(h []byte) object.ID { id, _ := object.ParseID(hex.EncodeToString(h)); return id }
```

Read methods are then trivial table lookups over `files`/`dirs`, honoring
`culled` so a browse of a removed manifest returns an error rather than stale
content:

```go
func (f *fakeRepo) ManifestRoot(_ context.Context, id string) ([]byte, error) {
    f.mu.Lock(); defer f.mu.Unlock()
    if f.culled[id] { return nil, errors.Errorf("manifest %q was culled", id) }
    // …return the recorded root DirEntry JSON…
}
func (f *fakeRepo) ListSnapshotManifests(_ context.Context, source string) ([]gokopiafp.ManifestInfo, error) {
    f.mu.Lock(); defer f.mu.Unlock()
    var out []gokopiafp.ManifestInfo
    for _, s := range f.snaps {
        if !f.culled[string(s.ID)] && s.Source == source { out = append(out, s) }
    }
    return out, nil
}
func (f *fakeRepo) Refresh(context.Context) error { return nil } // no cache to flush
func (f *fakeRepo) Rebase(ctx context.Context, st *store.Store, root []byte, id string) (gokopiafp.RebaseResult, error) {
    return gokopiafp.Rebase(ctx, f, st, root, id) // REAL rebase, fake ReadDir
}
```

**`CreateSnapshot` is the one modeled write.** It walks the store's current
mutable top (the same overlay the real uploader would freeze), interns each file
and directory into `files`/`dirs` bottom-up minting OIDs, appends a
`ManifestInfo{ID, Source, StartTime, RootEntry}`, and returns a `SnapshotResult`.
Because OIDs are content hashes, re-snapshotting an unchanged subtree yields the
same OID — so the counters (`CleanReuses` vs `DirtyFileOpens`) and rebase pruning
behave as in production. This is the deliberate fidelity boundary: we model *what
a commit produces* (a manifest over a content-addressed tree), not *how kopia
uploads it*.

> For `Rebase`, the interface it consumes can be narrowed to just
> `interface { ReadDir(context.Context, []byte) ([][]byte, error) }` so the fake
> needn't pretend to be a whole `*Repo`. That is a one-line signature change to
> the existing free function and makes the seam self-documenting.

## 4. Driving the virtual filesystem

The "virtual filesystem" is driven through the **existing op layer** — the same
JSON surface the C ABI exposes — so the test exercises the real dispatch, store,
debounce, and change-feed code. No new production entry points. A tiny timeline
interpreter over the helpers already in `session_test.go` (`call`, `enumerate`):

```go
type step struct {
    op   string // "mkdir","write","rm","mv","snapshot","cull","poll","rebase","assert"
    a, b string // path / dest / manifest-selector, as the op needs
}
```

- `write path content` → `item.create` or `item.modify` with a `writeTemp` file
- `mkdir path` → `item.create type:"d"`
- `rm path` → `item.delete`
- `mv path dest` → `item.modify` with `newName`/`newParentID`
- `snapshot` → `snapshot.create` (or drive the debouncer for the async path)
- `cull sel` → `fake.cull(sel)` (below)
- `poll` / `rebase` → call `s.poll` / `s.rebaseToLatest` and capture the result

A path→itemID resolver walks `enumerate` from `root`, so the script reads in
filesystem terms while the assertions check IDs, dirty flags, versions, and the
drained change feed.

## 5. Simulating asynchronous maintenance culling

Culling is the point of the exercise. `fakeRepo.cull` removes manifests (and,
optionally, GCs blobs no longer referenced by any surviving manifest, to force
the "browse a vanished snapshot" error path):

```go
func (f *fakeRepo) cull(keepLast int) []string {
    f.mu.Lock(); defer f.mu.Unlock()
    var removed []string
    for i := 0; i < len(f.snaps)-keepLast; i++ {
        id := string(f.snaps[i].ID)
        if !f.culled[id] { f.culled[id] = true; removed = append(removed, id) }
    }
    return removed // optionally also delete now-unreferenced OIDs from files/dirs
}
```

Two variants, in order of value:

1. **Deterministic** — call `cull` at scripted points in the timeline. Fully
   reproducible; this is where the assertions live.
2. **Concurrent** — run `cull` from a goroutine between ops under `go test
   -race`. The fake's mutex plus the session's own locking are the thing under
   test; this catches races in the poll/rebase/change-feed interaction. Keep it a
   separate, smaller test so failures stay diagnosable.

### Invariants to assert after culls

- **`poll` reports culled manifests as `Removed`**, `Count` drops, and the
  cached `manifestSet` meta advances (`snapshots.go:399`, `:422`).
- **`.snapshots` browse of a culled folder returns `CodeOpFailed`, not a panic**,
  and the surviving folders still enumerate.
- **`rebaseToLatest` succeeds when older bases are culled but the latest
  survives**, and **returns an error (surfaced, not fatal) when the recorded
  `baseManifest` itself was culled** — the branch at `snapshots.go:482`.
- **The mutable top is untouched by history culling.** Live items keep their IDs;
  dirty edits stay dirty with their `local:` version; a file created-but-not-yet-
  snapshotted is unaffected. Culling history must never perturb the tip.
- **Item IDs are stable across the entire timeline** (FileProvider's contract),
  including across snapshot→rebase cycles.
- **The working-set change feed drains coherently**: items a rebase forgot appear
  in `itemDel`; advanced/added items in `itemUpd` (`session.go:81-86`).

## 6. Test skeleton

```go
func TestInterleavedMutationsSnapshotsAndCulling(t *testing.T) {
    m := NewManager()
    s := newFakeSession(t, m)          // builds a Session with fakeRepo + real store
    fake := s.repo.(*fakeRepo)

    timeline := []step{
        {op: "write", a: "notes.txt", b: "v1"},
        {op: "mkdir", a: "docs"},
        {op: "write", a: "docs/spec.txt", b: "draft"},
        {op: "snapshot"},                     // manifest #1
        {op: "write", a: "notes.txt", b: "v2"},
        {op: "rm",    a: "docs/spec.txt"},
        {op: "snapshot"},                     // manifest #2
        {op: "cull",  a: "keepLast=1"},       // async maintenance drops #1
        {op: "poll"},                         // expect Removed=[#1]
        {op: "rebase"},                        // base==#2 still present → no-op/clean
        {op: "assert", a: "notes.txt dirty=false version=repo"},
        {op: "assert", a: "docs/spec.txt absent"},
    }
    runTimeline(t, m, s, fake, timeline)
}
```

`newFakeSession` is the only new harness piece: construct a `Session` with a
fresh in-memory-backed `store.Store` (as `retargetSession` already does), assign
`s.repo = newFakeRepo()`, seed one base manifest so `baseManifest` meta is set,
and install a manual debouncer (`newDebouncer(time.Hour, time.Hour, …)`) so
snapshots fire only when the script says so — or a short one for the async test.

## 7. What this does *not* test (kept honest)

The fake models a manifest over a content-addressed tree; it does **not** run the
real kopia uploader, blob packing, encryption, or GC. So it does not verify:

- that `CreateSnapshot` produces a repo real kopia can re-open,
- actual `BuildOverlay` / `WriteSession` behavior,
- real maintenance's reference-counting correctness.

Those stay the job of the existing fixture-backed integration tests
(`gokopiafp/createsnapshot_test.go`, `session/*_test.go` against `mkrepo.sh`).
This proposal targets a different layer — the **session orchestration** — and
buys deterministic, CI-runnable coverage of exactly the interleaved-lifecycle and
cull-tolerance paths that layer owns and that the integration tests skip.

## 8. Sequencing

1. Land the seam (§2): the `repoBackend` interface, the `Rebase` wrapper method,
   the one call-site change. Behavior-preserving; existing tests stay green.
2. Add `fakeRepo` + `newFakeSession` + the timeline interpreter (§3–4).
3. Add `TestInterleavedMutationsSnapshotsAndCulling` (§6) and the assertions
   (§5). Then the `-race` concurrent-cull variant.

Step 1 is the only production edit and is small; the rest is test-only.
