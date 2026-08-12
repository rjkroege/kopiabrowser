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
  [--prefix ...] [--min-count N] [--all]` — `GROUP BY object_id HAVING COUNT(*)
  >= N`. Scope defaults to one source/prefix (explicit or, per §7,
  CWD-inferred): an unscoped `GROUP BY` over the whole repository is a real
  cost at scale (§11), so it's opt-in only, via `--all`, which is mutually
  exclusive with `--source`/`--prefix`. With neither an explicit/inferred
  scope nor `--all`, the command refuses to guess and errors instead.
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
  [--source ...] [-w]` — resolve the prefix to an `entries.id` by walking
  named children from the source root (point lookups on
  `entries_parent_name`, O(depth)), then `WITH RECURSIVE` from that id
  (O(subtree size), not O(total rows) — why paths aren't stored as flat
  strings: a prefix query is a subtree walk from a resolved ancestor, not a
  `LIKE 'prefix%'` scan). Each result gets an indexed `object_id` lookup
  reporting whether other `(source, path)` rows share it, and if so which
  sources — the dedup and coverage answers for a single file, together.
  Table output shows just a count (`also in N place(s)`) by default; `-w`
  spells out where instead, **grouped by source set** (revised 2026-08-10):
  starting from every listed file, partition them by the deduplicated,
  sorted list of *source names* (not full `(source, path)` places — those
  necessarily differ per file even within one shared source, since each
  entry's own path is excluded from its own elsewhere list) their content
  also exists in; print each group's member files once, followed by its
  shared source list (`found in: ...`), until every file has been placed in
  a group. A file with no duplicates anywhere still gets its own group, just
  without a `found in:` block. (An earlier version of `-w` tried to collapse
  only when *every* listed file shared the exact same `(source, path)` set —
  reachable only for a single-file listing in practice, since two distinct
  files can never produce identical `(source, path)` sets. The source-set
  grouping above replaced it.)
  - **"Elsewhere"/`found in:` never means "here," only "also here" — a
    recurring point of confusion worth spelling out.** The exclusion in
    `Ls` (`pathsindex/ls.go`) is scoped to the listed row's own exact
    `(source, path)`, not its whole source:
    ```go
    filtered := elsewhere[:0]
    for _, e := range elsewhere {
        if e.Source == opts.Source && e.Path == path {
            continue // exclude the file itself from its own "elsewhere" list
        }
        filtered = append(filtered, e)
    }
    ```
    So a file's *own* source will never appear in its own `found in:` list
    for being itself — but it *will* appear if a second, different-path
    copy of that same content also exists elsewhere within that same
    source. Seeing `-w` list only other sources (never the source you're
    currently browsing) for a given file is expected, not a bug; it only
    means that file's content has no second copy elsewhere *within* its
    own source, not that the source is being excluded wholesale.
- **Canonical-location check** (`cli-paths-queries.md` item 2): `ls --canon
  <prefix> [-v|--invert-match] FILE...` — "given files inside a live mount,
  is there another copy in the right place." Each `FILE` is a live-mount
  path (absolute, or relative to CWD), resolved to its `(source,
  source-relative path)` the same way §7's mount inference resolves CWD,
  but per argument rather than off CWD, and hard-erroring (not falling back)
  if an argument isn't under any mount — unlike CWD inference, there's no
  sensible fallback for an unresolvable `FILE`. `<prefix>` is either
  source-relative (used as-is against each `FILE`'s own resolved source) or
  an absolute mount path (resolved the same way as a `FILE` argument, and
  required to name the *same* source as the `FILE` it's checked against —
  cross-source canonical placement isn't a question this tool answers).
  Output is `FILE<TAB>path(s) relative to <prefix>` for each `FILE` whose
  content exists somewhere under `<prefix>` in its own source — including
  `FILE`'s own location if it's already there, since that's the positive
  answer ("already in the right place"), unlike `-w`'s elsewhere listing
  which excludes the query's own path. `-v`/`--invert-match` flips this to
  print only the `FILE` arguments *without* a copy under `<prefix>` — the
  "needs to be filed" list. `--canon` is mutually exclusive with
  `--source`/`--prefix`/`-w` (it's a different operating mode, not a
  listing filter); `-v` without `--canon` is an error.
- **NUL-separated output** (`cli-paths-queries.md` item 4): `ls -0` (any
  mode except `--json`/`-w`) terminates each output record with `\0` instead
  of `\n`, matching `xargs -0`/`find -print0`'s convention — mount paths can
  legally contain characters (newlines, etc.) that break newline-delimited
  parsing. Typical use: `kopia-paths ls --canon moviez -0 -v *.mkv | xargs
  -0 ...`. Mutually exclusive with `--json` (already newline-delimited
  ndjson) and `-w` (grouped, header-bearing output, not a flat record list).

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
    `UserDefaults` lookup `runbook.md` §1 documents. **As built**: the
    domains array lives at key `"domains"` in the App Group's preferences
    plist (`~/Library/Group Containers/<appGroupID>/Library/Preferences/<appGroupID>.plist`,
    `SharedConstants.swift`'s `Shared.appGroupID`), stored as `Data` holding
    the JSON `DomainConfig.saveAll` wrote. Read via `plutil -extract domains
    raw -o -` (prints that key's value alone, base64-encoded per `man
    plutil`'s "RAW VALUES", macOS 12+) rather than converting the *whole*
    plist to JSON — `plutil -convert json` on this file fails outright
    ("Invalid object in plist for JSON format") because JSON has no native
    representation for the sibling Data value. Base64-decode, then
    `json.Unmarshal` into `[]domainConfig` matching `DomainConfig`'s fields.
  - the path remainder after `KopiaBrowser-<name>/` → `--prefix`.
  - `.../.snapshots/<ts>/...` → also infer `--manifest <ts>` (stretch goal;
    **not implemented** — no `--manifest` flag exists yet on any subcommand).
- For `report coverage`, running from inside a mounted domain with no
  `--missing-from` given defaults it to the inferred source ("is *this*
  domain missing anything the others have") — the natural question to ask
  from inside a mount.
- Explicit flags always override inference; a CWD outside any
  `KopiaBrowser-*` path with no `--source` given is an error, not a silent
  guess. **As built**: inference triggers only when *both* `--source` and
  `--prefix` (`--prefix`/`--missing-from` for `report coverage`) are empty —
  a partial override (e.g. `--source` given but not `--prefix`) skips
  inference entirely rather than mixing an explicit source with an inferred
  prefix from whatever mount CWD happens to be under.

## 8. Example invocations (for review)

```sh
# first full build / incremental catch-up — walks every resolved source once
kopia-paths index --config "$CONTAINER/kopia/config"

# duplicate content anywhere in the repo (opt-in: real cost at scale, §11)
kopia-paths report duplicates --all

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

## 12. Authentication management

Two phases, because the *source* of the repository password differs before
and after KopiaBrowser ships a self-contained "production" release
(`documents/more-issues.md` issue 4).

### Phase 1 (now): reuse a pre-existing system `kopia` install's persisted auth

- **Assumption**: the machine running `kopia-paths` already has a working
  `kopia` CLI install (this repo's own dev convention — the
  `reference_kopia_cli_location` memory: `/usr/local/bin/kopia` for the
  production repo) that was connected via `kopia repository connect` at some
  point, with that CLI's default credential persistence left on. On macOS
  the defaults are `--persist-credentials=true` and `--use-keychain=true`
  (`kopia/cli/app.go`'s `passwordPersistenceStrategy`, `kopia/cli/password_darwin.go`)
  — i.e. the password already lives in the macOS Keychain, keyed off the
  exact `--config` path used at connect time.
- **Not importable directly**: the code that reads it,
  `kopia/internal/passwordpersist` (`Keyring()`/`File()`/`Multiple`
  strategies), sits under `internal/`, so Go restricts it to importers whose
  import path starts with `github.com/kopia/kopia/...` — `gokopiafp` is a
  separate module (via the `replace` directive) and cannot import it, the
  same constraint §4 already ran into with `kopia/internal/diff`.
- **Work item**: reimplement, as simply as possible, only the two private
  helpers needed to reproduce the *read* side of kopia's default
  `Multiple{Keyring(), File()}` strategy — not persistence, deletion, or
  prompting, since `kopia-paths` never writes credentials:
  - `keyringItemID(configPath)` — `fmt.Sprintf("%s-%x", filepath.Base(configPath),
    sha256(configPath)[:8])`, copied from `passwordpersist_keyring.go`'s
    private `getKeyringItemID`.
  - `keyringUsername()` — `os/user.Current().Username` (the Windows
    domain-prefix stripping the original has is omitted: this tool is
    macOS-only per `design.md`).
  - Look up via `github.com/zalando/go-keyring` (already resolvable — a
    transitive dependency of `kopia` today, present in `go.sum`):
    `keyring.Get(keyringItemID(configPath), keyringUsername())`.
  - File fallback: read `<configPath>.kopia-password`, base64-decode —
    mirrors `passwordpersist_file.go`, for a repo connected with
    `--use-keychain=false`.
- **Wiring**: a third tier in `resolvePassword`, tried after the existing
  `--password` flag and `KOPIA_PASSWORD` env var. `--config`'s value becomes
  a required input to `resolvePassword` (it wasn't before), since the
  keyring item ID is derived from the exact config path.
- **Explicit non-goal for phase 1**: no writing, no invoking `kopia
  repository connect`, no interactive password prompt — `kopia-paths` stays
  read-only auth-wise, consistent with its existing "standalone, read-only
  tooling" charter (prompt preamble, `## Non-goals` below).

### Phase 2 (later): switch to KopiaBrowser's own auth once a production release exists

- **Trigger**: `documents/more-issues.md` issue 4's "production" release —
  KopiaBrowser brought up on a machine with **no** pre-existing `kopia`
  install, storing its own repository password via
  `app/*/CredentialStore.swift`, eventually backed by the shared
  app↔extension Keychain (issue 4 part A) rather than the P5 dev-store file.
- At that point `kopia-paths` gains a new password source: read from
  KopiaBrowser's own `CredentialStore` — its Keychain entry if issue 4 part A
  has landed, or its `credentials/<b64-account>` dev-store file otherwise
  (both already documented in `design.md` §8).
- **This is a deliberate, accepted dependency on KopiaBrowser
  infrastructure** — normally out of bounds for this standalone tool (the
  prompt preamble's "never part of the FileProvider extension" is about
  runtime coupling, not this) — because by the time this phase lands,
  `kopia-paths` *itself* ships inside the KopiaBrowser app bundle rather than
  as independent `tools/`-style tooling. Taking a build-time dependency on
  code that ships in the same bundle isn't the layering violation it would
  be for a truly standalone tool.
- Not scoped further here: exact lookup order (the phase 1 system-kopia
  lookup probably stays as a fallback, for pointing the bundled tool at a
  repository outside KopiaBrowser's own management) is a phase 2 design
  decision, not a phase 1 one.

## Non-goals

- Not a general dedup/GC tool, and not a repair/sync tool — kopia already
  dedupes storage; this only *reports*, it changes nothing in the repository
  and never copies content between sources.
- Not wired into the extension or the FFI surface; standalone debugging
  tooling like the rest of `tools/`.

## Implementation status

Built in `gokopiafp/pathsindex/` (query/index engine) and
`gokopiafp/cmd/kopia-paths/` (CLI) — **not** `tools/cmd/kopia-paths` as §9
originally sketched; see §9's note on why that path doesn't build. Test
coverage: `pathsindex` 81.8%, `cmd/kopia-paths` 76.2% (both include a
real-repo integration test against `tools/mkrepo.sh`'s fixture, not just
fakes).

| # | Item | Status | Where |
|---|------|--------|-------|
| §1 | Comparison vs. `kopia ls` | n/a (analysis only) | — |
| §2 | SQLite schema (`sources`/`entries`/`meta`) | **Done** | `pathsindex/schema.go` |
| §3 | Incremental indexing (ObjectID-skip, batched tx) | **Done**, including sources whose snapshot root is a single file/symlink (kopia allows snapshotting a file directly, not just a directory tree) — `IndexSourceWithProgress` records the root entry itself and skips `walkChildren` for it, since `repo.ReadDir` rejects non-directory entries; a root that changes from a directory to a file also purges its now-stale indexed children | `pathsindex/index.go` |
| §4 | `kopia diff` reuse analysis | n/a (design decision: don't) | — |
| §5 | `--json` output | **Done** | `cmd/kopia-paths/cmd_report.go`, `cmd_ls.go` |
| §6 | `report duplicates` | **Done**; scoped to one source/prefix by default (explicit or inferred) since 2026-08-10, with `--all` as the explicit opt-in for a whole-repository report — an unscoped report was the CLI default before, which doesn't hold up at real repository scale (`cli-paths-queries.md` item 1) | `pathsindex/duplicates.go`, `cmd/kopia-paths/cmd_report.go` |
| §6 | `report coverage` (`--by`, `--only-partial`, `--missing-from`) | **Done** | `pathsindex/coverage.go` |
| §6 | `ls --prefix` + "stored elsewhere" | **Done**, plus `-w` (2026-08-10, `cli-paths-queries.md` item 3) to spell out every place instead of just a count, grouping listed files by shared source set (revised same day after the exact-`(source,path)` version turned out to only ever collapse a single-file listing), and `ls --canon <prefix> [-v] FILE...` (2026-08-10, item 2) for "is there another copy of this file in the right place" against explicit file arguments rather than a `--prefix`-scoped listing | `pathsindex/ls.go`, `pathsindex/canon.go`, `cmd/kopia-paths/cmd_ls.go`, `cmd/kopia-paths/infer.go` (`resolveArgToSourcePath`) |
| §6 | domain-vs-source open question | Resolved as design decision (group by `source`); the `--app-group` display-name flag it proposed was **not** built | — |
| §6 | `ls -0` NUL-separated output | **Done** (2026-08-12, `cli-paths-queries.md` item 4); rejects combination with `--json`/`-w` | `cmd/kopia-paths/cmd_ls.go` |
| §7 | CWD/FileProvider-mount prefix inference | **Done**, for `ls`, `report duplicates`, and `report coverage`'s `--missing-from`; the `.snapshots/<ts>/` → `--manifest` stretch goal is still not implemented. Source/prefix inference alone wasn't enough to make §8's bare `cd <mount> && kopia-paths ls` example actually work: `resolveCache` still required an explicit `--cache`/`--config` even inside a recognized mount. Fixed by having `resolveCache` fall back to the sole cache file under `pathsindex.DefaultCacheDir()` when both are omitted and exactly one repository has ever been indexed on the machine (report/ls never need the live repository, only its already-built cache); 0 or 2+ candidates still requires an explicit flag rather than guessing | `cmd/kopia-paths/infer.go`, `cmd/kopia-paths/main.go` (`resolveCache`, `defaultCacheCandidates`) |
| §8 | Example invocations | All work, including the two that depend on §7 | — |
| §9 | Command location | **Done**, at the corrected path | `gokopiafp/cmd/kopia-paths/` |
| §10 | Cache location, `cache path`/`cache purge` | **Done** | `pathsindex/cache.go`, `cmd_cache.go` |
| §11 | Batched incremental insert | **Done** (one transaction per `IndexSource` call; not the thousands-of-rows-per-commit tuning described, but correct) | `pathsindex/index.go` |
| §11 | Precomputed `dup_groups`/`coverage` summary tables | **Not implemented** — unscoped reports do a live scan each call; fine at test-repo scale, would need this at billions-of-rows scale | — |
| — | `index` progress reporting | **Done** — `pathsindex.IndexSourceWithProgress` reports a `Stats` snapshot as directories are walked/skipped/touched; `kopia-paths index` renders it as a live bubbletea display (spinner, indeterminate sweep bar, walked/skipped/touched counts, per-source checkmarks, ctrl+c/q to stop watching) when stdout is a terminal, or throttled plain-text lines to stderr otherwise. The bar is an indeterminate sweep tied to the same tick that animates the spinner, not a walked-vs-skipped proportion — that proportion was tried and rejected as degenerate (pinned at 100% on a first full build, 0% on a fully-cached rerun, since there's no known total to size a real fraction against). `IndexSource` itself is unchanged (delegates with a nil callback) | `pathsindex/index.go`, `cmd/kopia-paths/cmd_index.go`, `cmd/kopia-paths/progress_tui.go` |
| §12 | Phase 1: reuse system `kopia` install's persisted auth (Keychain + file fallback, reimplemented) | **Done** | `cmd/kopia-paths/systemauth.go`, `cmd/kopia-paths/main.go` (`resolvePassword`) |
| §12 | Phase 2: read KopiaBrowser's own `CredentialStore` once a production release exists | **Not implemented** — blocked on `documents/more-issues.md` issue 4 (production release / Keychain-sharing work), not yet started | — |

Everything under "Not implemented" was an explicit scope cut for the first
pass (core index + both reports + CLI), not an oversight — see the
conversation that produced this build for the trade-off discussion.
