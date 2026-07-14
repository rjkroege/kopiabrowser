# KopiaBrowser performance-improvement backlog

Candidate improvements identified while diagnosing a stalled upload over a slow
network backend (`rjkroege@adaskin:/a`), where a debounced snapshot hashed 44
files in ~276 s. None of these change behavior on their own; they reduce lock
contention and shorten the upload window. Ordered by effort/risk (cheapest,
safest first). Related invariant is documented in `design.md` §5.2.

**Status (2026-07-14): all three implemented.** #1 as a store guard test; #2 by
moving the CommitSnapshot delta unlink outside the lock (with a reconcile
`cleanup` result); #3 as the content-freeze/captured-generation correctness fix
(#3a) plus the separate read/upload handles (#3b). The subsections below are the
original spec.

## 1. Keep the store-lock-vs-kopia invariant explicit

**Observation.** The store's in-process mutex (`store.Store.mu`) and its bbolt
transactions are never held across a kopia call: the write path stages delta
content with the mutex released, the drain commits bbolt batches with it
released, and the upload overlay reads the store through ordinary
`Get`/`ChildrenOf`/`TombstonesUnder` calls that each lock and unlock. The
`store` package imports kopia only for `EntryType` constants and makes no kopia
calls. This is what keeps a minutes-long `Upload` from blocking
FileProvider-facing store access.

**Proposal.** Pin the invariant so a future change can't silently regress it:

- Documented in `design.md` §5.2 ("Lock discipline").
- Add a guard test asserting the `store` package's only kopia dependency is the
  `snapshot` constants import (e.g. parse its import set, fail on any other
  `github.com/kopia/kopia/...` import), or an equivalent lint check.

**Risk.** None — documentation plus a static assertion.

## 2. Move delta-file deletion out of the `CommitSnapshot` lock

**Observation.** `store.CommitSnapshot` holds `store.Store.mu` across per-item
`os.Remove` of released delta content (O(modified) local filesystem operations,
not kopia). While not a kopia call, it is the one place where non-trivial work
runs under the store mutex, briefly blocking FileProvider store reads right
after a snapshot.

**Proposal.** Under the lock, apply the metadata updates and collect the paths
of delta files to release; perform the `os.Remove` calls after releasing the
mutex. Deleting delta content strictly after the record no longer references it
preserves the crash-safety ordering (KV may lag, never lead — `design.md` §5.1);
a crash between the metadata commit and the unlinks leaves orphaned delta files
that the open-time reconcile pass already handles.

**Risk.** Low. Confirm the reconcile pass still classifies now-unreferenced
delta files as `orphan`/cleanup rather than re-marking them dirty.

## 3. Separate read and upload repository handles

**Observation.** The real cause of the ~276 s upload is not a database lock but
the **single shared kopia repository handle** (`gokopiafp.Repo.rep`).
Reification (`fetchContents`/`fetchPartialContents` → `ReadFile`) and snapshot
creation (`CreateSnapshot` → `WriteSession` → `Upload`) run concurrently on that
one handle, so previews contend with the in-flight upload for the handle and the
backend, stretching the upload window (which in turn widens the debounce
coalescing window that Task A now covers).

**Proposal.** Give the session **two handles**: a dedicated read handle for
reification/enumeration and a separate upload handle for snapshot creation.
Concretely, `gokopiafp.Repo` (or the session) opens the repository twice —
`repOpenRead` for `ReadFile`/`ReadDir`/`ManifestRoot`/`LatestSnapshot` and
`repOpenUpload` for `WriteSession`/`Upload` — so a long upload no longer blocks
or is blocked by content reads. kopia's own repository locking makes concurrent
handles against the same repo safe; the two handles are refreshed/closed
together on `repo.close`.

**Correctness — must be tested.** With independent handles, a file can be
**mutated locally while its upload is in progress**:

- The overlay for a snapshot is built from the store's dirty set at upload start
  (`BuildOverlay`), reading dirty file bytes from the delta content area
  (`<itemID>.<generation>`). If the user edits that same file mid-upload,
  `UpdateContent` writes a **new** generation file and bumps `rec.Generation`; it
  must **not** truncate or overwrite the generation the in-flight upload is
  reading, and the delta GC in `CommitSnapshot` must release only the generation
  that was actually snapshotted — leaving the newer generation intact and the
  record still dirty so the next (coalesced) snapshot captures it.
- Add a test that: starts a snapshot of a dirty file, mutates that same file
  locally before the upload completes, and asserts (a) the completed snapshot
  contains the *pre-edit* content, (b) the record is still dirty afterward with
  the newer generation, (c) the newer delta generation was not deleted by the
  first snapshot's GC, and (d) a following snapshot captures the *post-edit*
  content. This is the concurrency case the shared-handle design never exercised
  because reads and uploads were effectively serialized on one handle.

**Risk.** Medium — introduces genuine read/write concurrency against the delta
store and the repo. The generation-based delta naming already anticipates this
(content is addressed by `itemID.generation`), but the interaction with
`CommitSnapshot`'s GC and the store's dirty bookkeeping must be verified under
the test above before enabling.
