---
id: 017
title: "Separate read and upload repository handles"
status: done
priority: medium
type: refactor
created: 2026-07-14
updated: 2026-08-12
tags: [performance, repository, concurrency]
---

## Goal

Stop content reification and snapshot creation from contending for the same
single shared kopia repository handle, which stretches the upload window
(and widens the debounce coalescing window).

## Context

The real cause of a ~276 s upload over a slow network backend was not a
database lock but the **single shared kopia repository handle**
(`gokopiafp.Repo.rep`). Reification (`fetchContents`/`fetchPartialContents`
→ `ReadFile`) and snapshot creation (`CreateSnapshot` → `WriteSession` →
`Upload`) ran concurrently on that one handle, so previews contended with
the in-flight upload for the handle and the backend.

## Task

Give the session **two handles**: a dedicated read handle for
reification/enumeration (`ReadFile`/`ReadDir`/`ManifestRoot`/
`LatestSnapshot`) and a separate upload handle for snapshot creation
(`WriteSession`/`Upload`) — `repOpenRead`/`repOpenUpload`. kopia's own
repository locking makes concurrent handles against the same repo safe; the
two handles are refreshed/closed together on `repo.close`.

**Correctness (the part that had to be tested):** with independent handles,
a file can be mutated locally while its upload is in progress. `UpdateContent`
must write a **new** generation file without truncating/overwriting the
generation the in-flight upload is reading, and delta GC in `CommitSnapshot`
must release only the generation actually snapshotted — leaving the newer
generation intact and the record still dirty so the next (coalesced)
snapshot captures it.

## Acceptance criteria

- Implemented as "the content-freeze/captured-generation correctness fix
  (#3a) plus the separate read/upload handles (#3b)".
- A test starts a snapshot of a dirty file, mutates that same file locally
  before the upload completes, and asserts: (a) the completed snapshot
  contains the pre-edit content, (b) the record is still dirty afterward
  with the newer generation, (c) the newer delta generation was not deleted
  by the first snapshot's GC, (d) a following snapshot captures the
  post-edit content.

## Notes

Assessed medium risk (genuine read/write concurrency against the delta
store and the repo) — the generation-based delta naming already anticipates
this (content addressed by `itemID.generation`). Implemented and shipped
2026-07-14, alongside [[015-store-lock-invariant-explicit]] and
[[016-delta-file-deletion-outside-lock]].
