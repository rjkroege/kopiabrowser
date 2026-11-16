---
id: 072
title: "Toggling a source to read-write silently lets KopiaBrowser start adding snapshots to it, with no user edits required — needs a first-mount confirmation dialog"
status: backlog
priority: medium
type: feature
created: 2026-08-31
updated: 2026-11-16
tags: [ui, snapshotpickerview, domainmodel, confirmation, data-safety]
related: [173, 092]
---

## Goal

Before a source's read-write toggle actually mounts it (`SnapshotPickerView`'s
`readWriteBinding`, which calls `DomainModel.addDomain(..., readOnly: false)`),
show a confirmation dialog explaining that this lets KopiaBrowser add new
snapshots to that source — including possibly with no user file edits at
all, just from mounting it. This is not about preventing the behavior (we
want to keep supporting read-write mounts of any known source, including
ones not originated by this machine) — it's about informed consent before
the first one for a given source.

## Context

Found live 2026-08-31 during [[project_046_second_writer_resurrection]]'s
cleanup: after production "a"/"Pictures" were restored following the 046
replication, the user briefly toggled the wrong option in the source
picker — a plain read-write mount of `user2@host2:/Users/user2/Pictures`
(a source pinned read-only to a specific historical manifest until then,
not owned by this machine at all) instead of the intended "Restore from…"
read-only pin. It was unmounted again within the same session, no file was
ever touched in Finder.

That was still enough to commit a real new snapshot for that source
(`dab5e3e5...`, `kb.parent`-tagged — confirming it was written by
KopiaBrowser's own commit path, not any process on user2's end):
`fileCount:0`, a handful of directories touched, no actual content changes.
Mechanism: `Session.doSnapshot` only skips when `DirtyCount() == 0`
(`gokopiafp/session/debounce.go:286`), but simply mounting a fresh r/w
domain is enough to dirty the store on its own (a `.Trash` folder is created
per domain, and 047 Part A's ancestor-`Base`-refresh walks every ancestor
directory on every commit) — no user edit required. `flushAndClose` on
unmount then took that dirty state and committed it for real.

**Consequence in this specific case, assessed harmless** (the user's own
call): this pushed the source's kopia retention rotation
(`latest-2`/`monthly-2`/`annual-2` per its `retentionReason` tags) and
caused an older pinned manifest
(`4720ec1114048839b48a2d7c15552aa3`, "Dec 25, 2024 13:22") to fall out of
the keep window and be expired by kopia's normal automatic retention —
confirmed gone via `kopia manifest show` (`not found`), not just missing
from the app's picker list. Harmless here because the underlying photo
library is independently backed up elsewhere; **not guaranteed harmless in
general** — this is a real, general risk: mounting *any* source read-write,
even briefly and even one you don't own, can silently mutate its snapshot
history and, as a knock-on effect, cause kopia's own retention policy to
expire an older manifest nobody chose to delete.

## Task

- Add a confirmation dialog, shown the first time a given source's
  read-write toggle would actually call `addDomain(..., readOnly: false)`
  (`SnapshotPickerView.readWriteBinding`,
  `app/KopiaBrowser/SnapshotPickerView.swift:260-272`) and no such domain
  already exists for it. Wording should make clear: mounting read-write lets
  KopiaBrowser add new snapshots to this source, that this can happen even
  without editing any files (Finder/FileProvider bookkeeping alone can dirty
  it), and that this affects the source's real snapshot history in the
  shared repository, not a local copy.
- Read-only mounts (plain or pinned/"Restore from…") never write and should
  not be gated by this dialog — only the r/w toggle path.
- Decide scope of "first mount": per source (asked again only if the same
  source is later removed and re-added?), or a one-time app-level
  acknowledgment covering all sources. Prefer per-source, matching how the
  underlying risk (retention disruption) is per-source.
- Cancel must leave the toggle off and not call `addDomain` at all — no
  partial mount.

## Acceptance criteria

- [ ] Toggling a source's read-write switch on, when no r/w domain already
      exists for that source, shows a confirmation dialog before
      `addDomain` is called.
- [ ] Declining leaves the source unmounted and the toggle in its prior
      (off) state.
- [ ] Confirming proceeds exactly as today.
- [ ] Read-only and pinned/"Restore from…" mounts are unaffected (no
      dialog).

## Notes

Related but distinct from [[071-domainmodel-stale-toggle-state]] (that one
is about the toggle's *displayed* state going stale, not about what
mounting actually does) and from
[[070-remove-domain-id-leaves-stale-domainconfig]] (config drift, not
repository-content drift). This issue is the first one in the tracker about
a read-write mount's side effects on the *target source's own* snapshot/
retention history, as opposed to KopiaBrowser's local bookkeeping.

## Update 2026-11-12

- Stays backlog, medium (user). The dialog is wanted regardless of the mount-alone commit: any small change (tag, autosave, stray drag) in a r/w mount of a source this Mac doesn't own adds a snapshot and advances kopia retention.
- Mount-alone mechanism may be gone: the trash is now fileproviderd's container (answered empty, `fpdb.TrashID`), no `.Trash` record is created in the store, and `.DS_Store` never reaches the extension. 173 part 1 checks it live. Word the dialog after that: only claim "even without editing files" if 173 shows it still happens.
- Code moved (092 picker rework): `readWriteBinding` is now `app/KopiaBrowser/SnapshotPickerView.swift:541`, the toggle at :461; the `:260-272` reference above is stale.

## Update 2026-11-16: a mount alone no longer commits (173 part 1)

Guest, macOS 27.2, build of main with 172 (`supportsSyncingTrash = false`):
- KopiaTest was attached fresh (r/w, "session opened … via KopiaWriter") at 05:11. Its folders were listed and `README.txt` read, with no edits.
- At 05:18:40, past the 5 min debounce maximum, `kopia snapshot list --all` showed only the fixture's three 05:11:18 snapshots. fpstate: store 0 dirty, backlog 0.

So the mount-alone commit is gone. When the dialog is written, it should not claim "even without editing files". It should say that any change (a tag, an autosave, a stray drag) adds a snapshot to a source this Mac may not own. 072 stays open for the dialog itself (user, 2026-11-12).
