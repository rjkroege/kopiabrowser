# CLI proposal: `kopia-paths` — content/path index over the shared kopia repository

Merges the original `cli-domain-list.md` proposal into this doc: both tasks
("which paths share content" and "which domains/sources have this file") are
queries over the same `(source, path, object_id)` index, built by the same
incremental walk. One binary, one cache, one `index` command, two report
subcommands. `cli-domain-list.md` is now a stub pointing here.

## Prompt preamble

> Repo: `/Users/rjkroege/tools/kopiabrowser`. Use `ugrep` for code search. For
> all Go commands set `GOMODCACHE=/Users/rjkroege/.go-mod`. The kopia library
> lives in the `kopia/` git subtree (branch lineage `better-storj`); never
> modify `fruitbasket-example/`; any change under `kopia/` must be its own
> commit, separate from commits touching the rest of the tree. Read `design.md`
> §4, §5.1, §8, `runbook.md` §0, §1, §8, and `kopia-repo-backed-index.md`
> first. `runbook.md` §1's **"one repository at a time"** matters here: a
> `DomainConfig` records only a *source*, and every domain shares the single
> imported `kopia/config` — so "domain" in this tool means **kopia snapshot
> source** (`user@host:/path`), which a `DomainConfig` maps 1:1 to, not a
> separate repository. `kopia-repo-backed-index.md` is the precedent for the
> incremental-reindex trick this tool reuses (unchanged directory ObjectID ⇒
> skip re-walk of that subtree). This tool is standalone read-only tooling
> (like `tools/kvdump.go`), never part of the FileProvider extension: it opens
> the repository directly via `gokopiafp.OpenRepository` and never touches
> `store.bbolt` or `store/prefetch/`. If your change adds or moves a log,
> store, or debugging tool, update `runbook.md` in the same change.

## Why this is useful

Kopia is content-addressed: identical bytes hash to the same `object.ID` and
are stored once, and every source's snapshots live in the one shared
repository (runbook §1). Two questions fall out of the same fact:

- **Same content, which paths?** — group `DirEntry`s by `ObjectID` to find
  accidental duplication or confirm a rename didn't create new content.
- **Same content, which domains?** — because the repository can accumulate
  snapshots from several sources over time, group by `ObjectID` *and*
  `source` to answer "which domain(s) have this file" and, more usefully,
  "which domains are **missing** a file the others have" — e.g. to confirm a
  migration/replication is complete, or spot a source that fell behind.

Both are the same grouping operation over the same index, scoped differently
— hence one tool.

## 1. How this differs from the naive CLI-only approach

- **Dedup**: `kopia ls -l -r -o <path>` (`kopia/cli/command_ls.go`) does the
  raw collection for one tree — `mode size mtime OID name` per entry, or `-j`
  for JSON lines. Piped through `sort`/`uniq -c` on the OID column it finds
  duplicates in *one* tree, once.
- **Coverage**: the naive equivalent is `kopia snapshot list --json` to
  enumerate sources, then `kopia ls -o -r` once per source and `comm`/`diff`
  the sorted OID lists by hand.
- Neither approach persists anything, joins across sources natively, answers
  prefix-scoped questions, or updates incrementally — every invocation is a
  full re-walk, and cross-source comparison is manual shell-script plumbing.
  This tool keeps `Repo.ReadDir` (the same traversal `kopia ls` uses
  underneath) but adds a persistent, incrementally-updated, queryable index
  shared by both report types.

## 2. Persist into a database

- **SQLite** (`modernc.org/sqlite`, pure Go — no cgo; `mattn/go-sqlite3`'s
  cgo driver is a documented fallback if bulk-insert throughput ever needs
  it).
- Rejected alternative: bbolt (used elsewhere in this repo for
  `store.bbolt`). Fine KV engine, but both report types need `GROUP BY
  object_id` (with or without a `source_id`/`COUNT(DISTINCT source_id)`
  clause) and prefix queries — with bbolt that's hand-rolled secondary
  indexes reimplementing a query planner SQLite already has.
- **One schema serves both report types** — `source_id` is already a column,
  so "duplicates within/across sources" and "coverage across sources" are
  just different `GROUP BY`/`HAVING` clauses over the same table. No path
  strings stored per row (mirrors `design.md` §5.1's `items`/`children`
  split — paths are deep and redundant across siblings, and this matters at
  the row counts in §11):
  ```sql
  CREATE TABLE sources(id INTEGER PRIMARY KEY, source TEXT UNIQUE);
  CREATE TABLE entries(
    id        INTEGER PRIMARY KEY,
    source_id INTEGER NOT NULL REFERENCES sources(id),
    parent_id INTEGER REFERENCES entries(id),  -- NULL = source root
    name      TEXT NOT NULL,
    type      TEXT NOT NULL,   -- file | dir | symlink
    object_id TEXT,
    size      INTEGER
  );
  CREATE UNIQUE INDEX entries_parent_name ON entries(parent_id, name);
  CREATE INDEX entries_object_id ON entries(object_id);
  CREATE TABLE meta(source_id INTEGER PRIMARY KEY, last_manifest_id TEXT);
  ```
- A path is resolved only at query time via `WITH RECURSIVE` over
  `parent_id`, never stored redundantly.

## 3. Efficient incremental local cache (the expensive part)

- **Reuse the trick already implemented in this repo**
  (`kopia-repo-backed-index.md`, `gokopiafp/rebase.go:176`,
  `store.MarkEnumerated`): an unchanged directory `ObjectID` guarantees its
  whole subtree is unchanged. `meta.last_manifest_id` plus each directory's
  indexed `object_id` let a rerun compare the new manifest's root against
  the stored one and recurse only into changed directories. First build is
  O(whole tree) **per source**; every later run is O(changed subtree) **per
  source** — and a single `index` run walks every resolved source in one
  pass, so the coverage report never needs its own separate walk.
- **Stream rows into SQLite as discovered**, in batched transactions
  (thousands of rows/commit, `PRAGMA journal_mode=WAL`) — never accumulate
  an in-memory path→ObjectID map. Grouping/inversion for both report types
  happens in SQL, so peak memory is one batch, not repository size.
- **Build indexes after the initial bulk load**: first full index inserts
  with `entries_object_id`/`entries_parent_name` deferred, then `CREATE
  INDEX` once at the end. Incremental runs keep indexes live since the
  touched-row count is already small.

## 4. `kopia diff` — not reusable as a library

- `kopia diff` (`kopia/cli/command_diff.go`) already does "differences
  between two top-level revisions" and internally short-circuits on equal
  ObjectIDs (`internal/diff/diff.go:76-84`), which looks tempting for both
  per-source incremental reindexing *and* a quick manual coverage check
  between two sources.
- Not usable as a library: its logic lives in `kopia/internal/diff`, which
  Go's `internal/` visibility restricts to importers under
  `github.com/kopia/kopia/...` — `gokopiafp` is a separate module (via the
  `replace` directive) and cannot import it. Its output is human-readable
  text to an `io.Writer`, not structured — no `--json`.
- `gokopiafp/rebase.go` already reimplements the same "equal ObjectID ⇒ skip
  subtree" comparison for a different purpose (rebasing the mutable top).
  This tool's incremental indexer is a third use of that logic — worth a
  shared helper in `gokopiafp` (e.g. `gokopiafp.DiffTree(oldRootJSON,
  newRootJSON, visit)`) rather than three independent copies.

## 5. `--json` output

- Every reporting subcommand takes `--json` (ndjson, one record per line —
  matches the stats log convention, `runbook.md` §5, and `kopia`'s own
  `--json`/`-j`). Human-readable table is the default.

## 6. Queries the index must answer

- **Duplicates** (paths sharing content): `report duplicates [--source ...]
  [--prefix ...] [--min-count N]` — `GROUP BY object_id HAVING COUNT(*) >= N`.
- **Coverage** (domains sharing/missing content): `report coverage
  [--by content|path] [--only-partial] [--missing-from <source>]
  [--prefix ...]`:
  - `--by content` (default): group by `object_id`, compare the resulting
    `source_id` set against all resolved sources.
  - `--by path`: group by resolved path string instead — catches "same path,
    different content across sources," which `--by content` can't see.
  - `--only-partial`: object/path present in some but not all resolved
    sources.
  - `--missing-from <source>`: object/path present in any *other* resolved
    source but absent from `<source>` — the direct "what didn't this domain
    get" query.
- **List by prefix, with elsewhere-stored flag**: `ls --prefix <path>
  [--source ...]` — resolve the prefix to an `entries.id` by walking named
  children from the source root (point lookups on `entries_parent_name`,
  O(depth)), then `WITH RECURSIVE` from that id (O(subtree size), not
  O(total rows) — why paths aren't stored as flat strings: a prefix query is
  a subtree walk from a resolved ancestor, not a `LIKE 'prefix%'` scan). Each
  result gets an indexed `object_id` lookup reporting whether other
  `(source, path)` rows share it, and if so which sources — the dedup and
  coverage answers for a single file, together.

**Open question carried over from the original coverage proposal**: could
the same source ever be imported into two different `DomainConfig`s (allowed
today — a `DomainConfig` is just a display name + source + read-only flag
over the one shared repo), making "domain" and "source" not quite 1:1?
Recommendation: keep `source` as the grouping key (repo-level truth, works
without a running app/`UserDefaults`); resolve domain *display names* only
for presentation, via an optional `--app-group <id>` flag that's a no-op if
the container isn't present.

## 7. Prefix inference from the FileProvider mount

- If `--prefix`/`--source` are omitted and CWD is under
  `~/Library/CloudStorage/KopiaBrowser-<name>/...` (per `runbook.md` and
  `fetchPartialContents.md`), infer:
  - `<name>` → domain display name → `source`, via the same app-group
    `UserDefaults` lookup `runbook.md` §1 documents.
  - the path remainder after `KopiaBrowser-<name>/` → `--prefix`.
  - `.../.snapshots/<ts>/...` → also infer `--manifest <ts>` (stretch goal).
- For `report coverage`, running from inside a mounted domain with no
  `--missing-from` given defaults it to the inferred source ("is *this*
  domain missing anything the others have") — the natural question to ask
  from inside a mount.
- Explicit flags always override inference; a CWD outside any
  `KopiaBrowser-*` path with no `--source` given is an error, not a silent
  guess.

## 8. Example invocations (for review)

```sh
# first full build / incremental catch-up — walks every resolved source once
kopia-paths index --config "$CONTAINER/kopia/config"

# duplicate content anywhere in the repo
kopia-paths report duplicates

# duplicate content under one prefix, JSON
kopia-paths report duplicates --source "user@host:/data" --prefix docs/notes --json

# which domains have full coverage, which are missing files
kopia-paths report coverage --only-partial --json

# what did this specific source not get, compared to the others
kopia-paths report coverage --missing-from "user@host:/data"

# list files under a prefix + whether/where each is stored elsewhere
kopia-paths ls --source "user@host:/data" --prefix media/

# same, but CWD is inside the live mount — source/prefix inferred
cd ~/Library/CloudStorage/KopiaBrowser-Media/docs/notes && kopia-paths ls

# from inside a mount: is *this* domain missing anything the others have
cd ~/Library/CloudStorage/KopiaBrowser-Media && kopia-paths report coverage --only-partial

# cache housekeeping
kopia-paths cache path --config "$CONTAINER/kopia/config"
kopia-paths cache purge --config "$CONTAINER/kopia/config"
```

## 9. Command location

- **Built at `gokopiafp/cmd/kopia-paths/` — not `tools/cmd/kopia-paths` as
  originally sketched here.** `tools/cmd/...` sits outside the module rooted
  at `gokopiafp/go.mod`, so `cd gokopiafp && go build ./../tools/cmd/kopia-paths`
  (the Makefile pattern this doc and `cli.md` item 4 originally proposed)
  doesn't build — Go doesn't let a module reach outside its own root by
  relative path. `gokopiafp/cmd/kvdump` already establishes the real
  convention for standalone tools in this repo (`runbook.md` §4); this tool
  follows it: `go run ./cmd/kopia-paths ...` from within `gokopiafp/`. A
  single binary (the merge drops the separate `kopia-domains` tool from the
  earlier draft).

## 10. Cache location and purge

- `~/Library/Caches/org.liqui.kopiabrowser/tools/kopia-paths/<repo-id>.sqlite3`
  — `~/Library/Caches` because this is OS/user-purgeable scratch, matching
  what the cache is: fully rebuildable from the repository, never a source
  of truth. Deliberately not the App Group container — this tool runs
  standalone, unsandboxed, from Terminal.
- `<repo-id>` = a short hash of `repo.Repository.UniqueID()`
  (`kopia/repo/repository.go:339`), not the config file path — because
  runbook §1's "switch repository" flow overwrites the config file in place,
  and keying on `UniqueID()` means a switch starts a fresh cache instead of
  silently serving stale results from the old repo. Small addition needed in
  `gokopiafp`: expose `Repo.UniqueID(ctx) ([]byte, error)`.
- Purge: `kopia-paths cache purge` (this repo) or `--all` (whole
  `tools/kopia-paths/` cache directory). Also a plain `rm -rf` away — no
  hidden state elsewhere; the next `index` run rebuilds from scratch.
- **Explicit non-goal: the FileProvider extension never reads or writes this
  cache.** Populated only by an explicit, user-invoked `kopia-paths index`
  run — never by `Extension`/`Provider`/`session.Session` — keeping this
  tool decoupled from the live extension's lock discipline (`design.md`
  §5.1) and from `store.bbolt`'s OS file lock (why `kvdump` already can't
  touch a live domain's store, per `runbook.md` §4).

## 11. Scaling: billions of records

- **Insert**:
  - First build: O(total objects across all resolved sources); unavoidable
    once, but shared between both report types (one walk, not two).
  - Incremental: O(changed subtree) per source via §3's ObjectID-skip.
  - Throughput: batched transactions (thousands of rows/commit, WAL mode),
    indexes built after the initial bulk load — a naive one-row-per-commit
    insert is dominated by fsync overhead and would be orders of magnitude
    slower at this scale.
  - Storage: no per-row path strings (§2) keeps row size small and roughly
    constant (~40–80 bytes) regardless of tree depth or source count — a
    flat-path schema grows with depth × fan-out × source count and would
    dominate storage at billions of rows.
- **Report**:
  - Point/range queries (prefix subtree, single-object lookup, single-path
    coverage check) are O(log n + result size) via the `parent_id`/
    `object_id` indexes — fast regardless of table size.
  - A full **unscoped** `report duplicates` or `report coverage` (whole
    repo, no `--prefix`) is a `GROUP BY` over the entire `object_id` index,
    plus (for coverage) a `COUNT(DISTINCT source_id)` per group — at
    billions of rows this is a real batch operation (minutes, not seconds).
    Precompute it: a `dup_groups(object_id, count)` and a
    `coverage(object_id, source_count)` summary table, both refreshed as
    part of `index` and recomputed only for `object_id`s touched by that
    run's delta — so unscoped reports become plain reads of an
    already-materialized table, not a live billions-row scan.

## Non-goals

- Not a general dedup/GC tool, and not a repair/sync tool — kopia already
  dedupes storage; this only *reports*, it changes nothing in the repository
  and never copies content between sources.
- Not wired into the extension or the FFI surface; standalone debugging
  tooling like the rest of `tools/`.
