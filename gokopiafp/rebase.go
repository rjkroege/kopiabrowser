package gokopiafp

// Rebase fast-forwards the store's mutable top onto a newer snapshot of the same
// source — the missing piece that makes files/dirs added by another kopia client
// appear in the live Finder view rather than only under .snapshots/ (design Q3).
//
// It preserves item IDs (FileProvider stability) and local dirty edits
// (last-writer-wins): clean records advance to the new base, new external
// children are registered, clean records that vanished are forgotten, and dirty
// records are kept — reported as conflicts if the same path also changed
// upstream. It is O(changed subtree): kopia is content-addressed, so a directory
// whose ObjectID is unchanged prunes its whole subtree.

import (
	"context"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// DirReader is the content-addressed read Rebase needs: list a directory's
// children (each placeholder-compatible DirEntry JSON) given the directory's
// own DirEntry JSON, plus load a single manifest by ID (for the lineage
// descent check below). *Repo satisfies it against real kopia; tests
// substitute an in-memory fake.
type DirReader interface {
	ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error)
	ManifestLoader
}

// ManifestLoader loads a single manifest by ID, including the lineage Parent
// tag Repo.CreateSnapshot sets (gokopiafp.ManifestInfo.Parent) — the seam
// lineageChecker uses to walk a manifest's ancestry one hop at a time.
type ManifestLoader interface {
	LoadManifestInfo(ctx context.Context, manifestID string) (ManifestInfo, error)
}

// maxLineageDepth bounds lineageChecker's ancestry walk. This only runs on
// the rare path where a tombstoned name reappears upstream, so the cost of a
// deep walk is acceptable; the cap exists to guarantee termination against a
// pathological or corrupted tag chain, not because deep legitimate chains are
// expected.
const maxLineageDepth = 1000

// lineageChecker answers "does candidate (a manifest ID) descend from target
// (another manifest ID)?" by walking candidate's own Parent tag chain
// backward via ld, memoizing lookups within one Rebase call so repeated
// collisions against the same candidate don't re-pay the walk.
//
// "Cannot prove descent" — chain exhausted (reached a manifest with no
// recorded Parent, e.g. one KopiaBrowser didn't create), an ancestor manifest
// failed to load (retention already thinned it), or the depth cap was hit —
// is treated the same as "does not descend": the conservative default
// prompts/047 requires for a stale second writer's manifest to be blocked
// rather than silently trusted.
type lineageChecker struct {
	ctx   context.Context
	ld    ManifestLoader
	cache map[string]string // manifest ID -> its own Parent tag, once resolved
}

func newLineageChecker(ctx context.Context, ld ManifestLoader) *lineageChecker {
	return &lineageChecker{ctx: ctx, ld: ld, cache: map[string]string{}}
}

func (lc *lineageChecker) descendsFrom(candidate, target string) bool {
	if candidate == "" || target == "" {
		return false
	}

	cur := candidate

	for i := 0; i < maxLineageDepth; i++ {
		if cur == target {
			return true
		}

		parent, ok := lc.cache[cur]
		if !ok {
			info, err := lc.ld.LoadManifestInfo(lc.ctx, cur)
			if err != nil {
				return false
			}

			parent = info.Parent
			lc.cache[cur] = parent
		}

		if parent == "" {
			return false
		}

		cur = parent
	}

	return false
}

// RebaseResult reports what changed so the caller can notify FileProvider.
type RebaseResult struct {
	Updated   []string // clean records whose base advanced (→ didUpdate)
	Added     []string // newly registered external items (→ didUpdate)
	Removed   []string // items that vanished upstream (→ didDeleteItems)
	Conflicts []string // dirty items whose path also changed upstream (LWW: kept local)
}

// Rebase advances st's mutable top onto newRoot (the source's latest snapshot
// root DirEntry) and records newManifestID as the new base manifest.
// newManifestTime is newManifestID's own StartTime, persisted alongside it
// (store.Store.SetBaseManifestTime) for session.rebaseToLatest's livelock
// guard (prompts/043-rebasetolatest-livelock.md).
func Rebase(ctx context.Context, r DirReader, st *store.Store, newRootJSON []byte, newManifestID string, newManifestTime time.Time) (RebaseResult, error) {
	var res RebaseResult

	root, ok := st.Get(store.RootID)
	if !ok || root.Base == nil {
		return res, errors.New("store has no hydrated root")
	}

	oldRootDE, err := DecodeDirEntry(root.Base)
	if err != nil {
		return res, err
	}

	newRootDE, err := DecodeDirEntry(newRootJSON)
	if err != nil {
		return res, err
	}

	if oldRootDE.ObjectID != newRootDE.ObjectID {
		w := &rebaseWalk{r: r, st: st, newManifestID: newManifestID,
			lc: newLineageChecker(ctx, r), moved: movedByBaseParent(st), res: &res}

		if err := w.rebaseDir(ctx, store.RootID, newRootJSON); err != nil {
			return res, err
		}

		if err := st.AdvanceBase(store.RootID, newRootJSON); err != nil {
			return res, err
		}

		// rebaseDir just did the equivalent of a full ReadDir + registration
		// pass for the root, so it's immediately skip-eligible on the next
		// dir.enumerate too (prompts/005-dir-enumerate-cache.md) — a reconciliation
		// storm landing right after a poll-triggered rebase doesn't re-pay for
		// content the rebase just walked.
		if err := st.MarkEnumerated(store.RootID, newRootDE.ObjectID.String()); err != nil {
			return res, err
		}
	}

	st.SetMeta("baseManifest", newManifestID)
	st.SetBaseManifestTime(newManifestTime)

	return res, nil
}

// rebaseWalk is one Rebase's state, shared by every directory it visits.
type rebaseWalk struct {
	r             DirReader
	st            *store.Store
	newManifestID string
	lc            *lineageChecker
	// moved indexes the Moved records (uncommitted renames and reparents) by
	// their base parent: a Moved record is paired with the upstream entry at
	// its base placement, never by its current name (prompts/155).
	moved map[string][]store.Record
	res   *RebaseResult
}

// movedByBaseParent collects the store's Moved records, keyed by
// BaseParentID. O(delta): they are all in the modified set.
func movedByBaseParent(st *store.Store) map[string][]store.Record {
	out := map[string][]store.Record{}

	for _, rec := range st.ModifiedRecords() {
		if rec.Moved() {
			out[rec.BaseParentID] = append(out[rec.BaseParentID], rec)
		}
	}

	return out
}

// rebaseDir reconciles the registered children of dirID against the new
// snapshot's listing of that directory (newDirJSON).
//
// A Moved record (design.md §5.2) is a local edit, like a Dirty one. Its
// current name says nothing about upstream, so it is skipped where it sits
// now, and its base placement's upstream entry is handled by movedHere when
// the walk reaches its base parent (prompts/155: matching it by its current
// name forgot it when the destination changed upstream, or gave it another
// item's Base when it was renamed onto a deleted base name).
func (w *rebaseWalk) rebaseDir(ctx context.Context, dirID string, newDirJSON []byte) error {
	r, st, res := w.r, w.st, w.res

	newChildren, err := r.ReadDir(ctx, newDirJSON) // kopia read, outside any store lock
	if err != nil {
		return err
	}

	newByName := make(map[string][]byte, len(newChildren))

	for _, c := range newChildren {
		de, derr := DecodeDirEntry(c)
		if derr != nil {
			return derr
		}

		newByName[de.Name] = c
	}

	seen := map[string]bool{}

	// Base names in this directory that belong to a Moved record: the
	// upstream entry there is that record's, handled by movedHere.
	movedBaseNames := map[string]bool{}
	for _, rec := range w.moved[dirID] {
		movedBaseNames[rec.BaseName()] = true
	}

	for _, rec := range st.ChildrenOf(dirID) {
		seen[rec.Name] = true

		// The upstream entry at rec's name isn't rec's own base when rec was
		// moved here, or when rec is local-only (no Base) and sits on a name
		// whose base entry was deleted or moved away locally: a tombstone or
		// a Moved record's base placement. Pairing them by name would give rec
		// that entry's Base and, for a directory, its children (a deleted
		// directory's contents reappearing under a new one of the same name).
		occupant := rec.Moved() ||
			(rec.Base == nil && (movedBaseNames[rec.Name] || w.tombstoned(dirID, rec.Name)))

		if occupant {
			// Kept where it is (LWW). If upstream also has an entry at the
			// name it now occupies, and that entry isn't some Moved record's
			// base, both sides put something here: flag it, unless it's the
			// entry this record replaced locally (delete X, rename Y to X),
			// unchanged upstream.
			if nc, present := newByName[rec.Name]; present && !movedBaseNames[rec.Name] && !w.replacedUnchanged(dirID, rec.Name, nc) {
				res.Conflicts = append(res.Conflicts, rec.ID)
			}

			continue
		}

		nc, present := newByName[rec.Name]
		if !present {
			// Vanished upstream. Keep local-only or content-modified items
			// (ours wins); forget a base-backed subtree whose only local
			// changes are metadata (prompts/126: a metadata-only edit gives
			// way). A subtree sheltering a substantive local edit (a file
			// created inside, or moved into, or edited in a directory another
			// client just deleted) keeps only those edits and the folders on
			// the path to them (prompts/126 decision 2): forgetting it whole
			// would destroy the edit with no copy left anywhere.
			if !rec.Dirty && rec.Base != nil {
				if rec.Substantive() {
					// A Moved record or a graft: the edit is the record itself.
					res.Conflicts = append(res.Conflicts, rec.ID)
				} else if st.SubtreeSubstantive(rec.ID) {
					res.Conflicts = append(res.Conflicts, rec.ID)

					if err := w.keepOnlyEdits(rec); err != nil {
						return err
					}
				} else {
					forgetSubtree(st, rec.ID, res)
				}
			}

			continue
		}

		ncDE, derr := DecodeDirEntry(nc)
		if derr != nil {
			return derr
		}

		// A path that changed kind (file⇄dir) is a remove + add — unless the old
		// entry (or, for a directory, something registered under it) carries
		// local content Kopia has never seen. Forgetting unconditionally here
		// would discard that content outright, so treat it as a conflict and
		// keep the local record instead (LWW).
		if string(ncDE.Type) != rec.Type {
			if st.SubtreeSubstantive(rec.ID) {
				res.Conflicts = append(res.Conflicts, rec.ID)

				continue
			}

			forgetSubtree(st, rec.ID, res)

			id, rerr := st.Register(dirID, nc)
			if rerr != nil {
				return rerr
			}

			res.Added = append(res.Added, id)

			continue
		}

		if rec.Dirty {
			// LWW: keep the local edit; flag a conflict if it also changed upstream.
			if rec.Base != nil {
				if oldDE, e := DecodeDirEntry(rec.Base); e == nil && oldDE.ObjectID != ncDE.ObjectID {
					res.Conflicts = append(res.Conflicts, rec.ID)
				}
			}

			continue
		}

		changed := true
		if rec.Base != nil {
			if oldDE, e := DecodeDirEntry(rec.Base); e == nil {
				changed = oldDE.ObjectID != ncDE.ObjectID
			}
		}

		if !changed {
			continue // identical ObjectID: this item and (for a dir) its subtree are unchanged
		}

		// They changed it: a metadata-only local edit gives way (prompts/126).
		if rec.MetadataOnly() {
			if err := st.DropLocalMetadata(rec.ID); err != nil {
				return err
			}
		}

		// A directory's own AdvanceBase is deferred until after its children are
		// fully reconciled (prompts/042-kopia-paths-diff-pim-divergence-not-staleness.md):
		// rebaseDir's recursive call takes nc directly and never reads rec.ID's own
		// stored Base, so the only thing this ordering changes is when we commit to
		// having finished, not what the recursive call does. If it's interrupted
		// (error, panic, cancellation, crash) partway through registering a
		// directory's new children, rec.Base stays at its old ObjectID, so a later
		// retry's changed check above evaluates true again and reprocesses the whole
		// subtree from scratch — self-healing. Committing AdvanceBase first (the old
		// order) left an interrupted directory's Base already at the new ObjectID, so
		// every future changed check saw false and skipped the subtree forever, with
		// whatever children happened to be registered at interruption time silently
		// stuck incomplete.
		if ncDE.Type == snapshot.EntryTypeDirectory {
			if err := w.rebaseDir(ctx, rec.ID, nc); err != nil {
				return err
			}

			if err := st.AdvanceBase(rec.ID, nc); err != nil {
				return err
			}

			// See the root-level comment in Rebase: this directory was just
			// fully reconciled against ncDE's ObjectID, so it's immediately
			// skip-eligible for the next dir.enumerate too.
			if err := st.MarkEnumerated(rec.ID, ncDE.ObjectID.String()); err != nil {
				return err
			}
		} else {
			if err := st.AdvanceBase(rec.ID, nc); err != nil {
				return err
			}
		}

		res.Updated = append(res.Updated, rec.ID)
	}

	if err := w.movedHere(ctx, dirID, newByName, seen); err != nil {
		return err
	}

	// New external children not registered — unless a locally-deleted-and-
	// committed name is reappearing (prompts/047's lineage descent check,
	// closing the gap [[046-second-writer-resurrects-committed-delete]] found
	// in the older, purge-on-commit design): trust the reappearance only when
	// newManifestID's own lineage proves it was built starting from at or
	// after the delete's own capture manifest — a legitimate downstream
	// recreation. A manifest that can't prove that (a stale second writer's
	// commit, built before it ever saw the delete; or the delete is still
	// only pending locally, never yet uploaded) never gets to silently
	// resurrect the name — it's kept masked and surfaced as a conflict
	// instead (delete-wins), matching how a dirty edit/edit conflict is
	// already surfaced above.
	for name, nc := range newByName {
		if seen[name] {
			continue
		}

		if capturedManifest, itemID, tombstoned := st.TombstoneManifestFor(dirID, name); tombstoned {
			if capturedManifest == "" {
				// Our delete isn't committed yet (prompts/126 decision 3).
				if err := w.pendingDeleteMeetsUpstream(ctx, dirID, name, itemID, nc); err != nil {
					return err
				}

				continue
			}

			if !w.lc.descendsFrom(w.newManifestID, capturedManifest) {
				res.Conflicts = append(res.Conflicts, itemID)
				continue
			}

			if err := st.ClearTombstone(dirID, name); err != nil {
				return err
			}
		}

		id, rerr := st.Register(dirID, nc)
		if rerr != nil {
			return rerr
		}

		res.Added = append(res.Added, id)
		// Do not recurse: an unregistered subtree faults fresh from its parent's
		// (now-updated) base when the user first enumerates it.
	}

	return nil
}

// movedHere handles the Moved records whose base placement is in dirID: the
// upstream entry at that placement is theirs (marked seen, so it isn't
// registered as a new external child, nor flagged through the tombstone the
// move left behind). The record stays where it was moved (LWW):
//   - gone upstream: kept, conflict;
//   - unchanged upstream: nothing to do;
//   - changed upstream: conflict. If its content is clean and its kind
//     unchanged, its Base advances in place (AdvanceMovedBase) so the next
//     commit doesn't revert the other client's edit; a directory is
//     reconciled first, like any changed directory.
func (w *rebaseWalk) movedHere(ctx context.Context, dirID string, newByName map[string][]byte, seen map[string]bool) error {
	st, res := w.st, w.res

	for _, rec := range w.moved[dirID] {
		name := rec.BaseName()
		seen[name] = true

		nc, present := newByName[name]
		if !present {
			res.Conflicts = append(res.Conflicts, rec.ID)
			continue
		}

		ncDE, err := DecodeDirEntry(nc)
		if err != nil {
			return err
		}

		oldDE, err := DecodeDirEntry(rec.Base)
		if err != nil {
			return err
		}

		if oldDE.ObjectID == ncDE.ObjectID {
			continue
		}

		res.Conflicts = append(res.Conflicts, rec.ID)

		if rec.Dirty || string(ncDE.Type) != rec.Type {
			continue // local content wins, or the kind changed: keep local
		}

		if ncDE.Type == snapshot.EntryTypeDirectory {
			if err := w.rebaseDir(ctx, rec.ID, nc); err != nil {
				return err
			}

			if err := st.AdvanceMovedBase(rec.ID, nc); err != nil {
				return err
			}

			if err := st.MarkEnumerated(rec.ID, ncDE.ObjectID.String()); err != nil {
				return err
			}
		} else if err := st.AdvanceMovedBase(rec.ID, nc); err != nil {
			return err
		}

		res.Updated = append(res.Updated, rec.ID)
	}

	return nil
}

// keepOnlyEdits handles a base-backed directory another client deleted
// that shelters substantive local edits (prompts/126 decision 2): it keeps
// those edits and the folders on the path to them, and nothing else of the
// deleted directory. A substantive record is kept whole (its own subtree is
// ours); a folder on the path to one becomes local (Store.Detach), so the
// commit lists only its registered children; everything else registered is
// forgotten.
func (w *rebaseWalk) keepOnlyEdits(rec store.Record) error {
	st, res := w.st, w.res

	if rec.Substantive() {
		return nil
	}

	if !st.SubtreeSubstantive(rec.ID) {
		forgetSubtree(st, rec.ID, res)
		return nil
	}

	if rec.Base != nil {
		if err := st.Detach(rec.ID); err != nil {
			return err
		}

		res.Updated = append(res.Updated, rec.ID)
	}

	for _, c := range st.ChildrenOf(rec.ID) {
		if err := w.keepOnlyEdits(c); err != nil {
			return err
		}
	}

	return nil
}

// pendingDeleteMeetsUpstream handles an upstream entry nc at dirID/name
// where our own delete (tombstone itemID) isn't committed yet (prompts/126
// decision 3). If they didn't change the entry since our base, our delete
// stands. If they did, what they changed comes back: a file (or an entry
// whose kind changed) whole, a directory as a local folder holding only the
// entries they added or changed, on their paths.
func (w *rebaseWalk) pendingDeleteMeetsUpstream(ctx context.Context, dirID, name, itemID string, nc []byte) error {
	st, res := w.st, w.res

	ts, ok := st.Get(itemID)
	if !ok || ts.Base == nil {
		return nil
	}

	oldDE, err := DecodeDirEntry(ts.Base)
	if err != nil {
		return err
	}

	ncDE, err := DecodeDirEntry(nc)
	if err != nil {
		return err
	}

	if oldDE.ObjectID == ncDE.ObjectID {
		return nil // unchanged upstream: our delete stands
	}

	res.Conflicts = append(res.Conflicts, itemID)

	if ncDE.Type != snapshot.EntryTypeDirectory || oldDE.Type != snapshot.EntryTypeDirectory {
		if err := st.ClearTombstone(dirID, name); err != nil {
			return err
		}

		id, err := st.Register(dirID, nc)
		if err != nil {
			return err
		}

		res.Added = append(res.Added, id)

		return nil
	}

	id, err := st.ReviveTombstoneDetached(dirID, name)
	if err != nil {
		return err
	}

	res.Added = append(res.Added, id)

	_, err = w.bringBackChanged(ctx, id, ts.Base, nc)

	return err
}

// bringBackChanged registers under localDirID (a local folder) the entries
// of upstream directory tJSON that differ from our base's bJSON: added or
// changed files whole, changed subdirectories as local folders holding only
// their own changes. It reports whether it registered anything; a
// subdirectory left empty is not kept.
func (w *rebaseWalk) bringBackChanged(ctx context.Context, localDirID string, bJSON, tJSON []byte) (bool, error) {
	st, res := w.st, w.res

	bKids, err := w.r.ReadDir(ctx, bJSON)
	if err != nil {
		return false, err
	}

	tKids, err := w.r.ReadDir(ctx, tJSON)
	if err != nil {
		return false, err
	}

	bByName := make(map[string]*snapshot.DirEntry, len(bKids))

	for _, c := range bKids {
		de, derr := DecodeDirEntry(c)
		if derr != nil {
			return false, derr
		}

		bByName[de.Name] = de
	}

	kept := false

	for _, tc := range tKids {
		tde, derr := DecodeDirEntry(tc)
		if derr != nil {
			return false, derr
		}

		bde, inB := bByName[tde.Name]
		if inB && bde.ObjectID == tde.ObjectID {
			continue
		}

		if inB && bde.Type == snapshot.EntryTypeDirectory && tde.Type == snapshot.EntryTypeDirectory {
			sub, cerr := st.CreateLocalDir(localDirID, tde.Name, uint32(tde.Permissions), tde.ModTime.ToTime())
			if cerr != nil {
				return false, cerr
			}

			bJSONSub, eerr := EncodeDirEntry(bde)
			if eerr != nil {
				return false, eerr
			}

			subKept, berr := w.bringBackChanged(ctx, sub, bJSONSub, tc)
			if berr != nil {
				return false, berr
			}

			if !subKept {
				if ferr := st.Forget(sub); ferr != nil {
					return false, ferr
				}

				continue
			}

			res.Added = append(res.Added, sub)
			kept = true

			continue
		}

		id, rerr := st.Register(localDirID, tc)
		if rerr != nil {
			return false, rerr
		}

		res.Added = append(res.Added, id)
		kept = true
	}

	return kept, nil
}

// tombstoned reports whether dirID/name holds a tombstone (a local delete or
// a rename away, pending or captured).
func (w *rebaseWalk) tombstoned(dirID, name string) bool {
	_, _, ok := w.st.TombstoneManifestFor(dirID, name)
	return ok
}

// replacedUnchanged reports whether upstream entry nc at dirID/name is the
// base entry a local delete tombstoned there (a record then renamed or moved
// onto the name), with the same ObjectID: the local replacement wins with
// nothing upstream lost.
func (w *rebaseWalk) replacedUnchanged(dirID, name string, nc []byte) bool {
	_, tombID, ok := w.st.TombstoneManifestFor(dirID, name)
	if !ok {
		return false
	}

	ts, ok := w.st.Get(tombID)
	if !ok || ts.Base == nil {
		return false
	}

	oldDE, err := DecodeDirEntry(ts.Base)
	if err != nil {
		return false
	}

	ncDE, err := DecodeDirEntry(nc)
	if err != nil {
		return false
	}

	return oldDE.ObjectID == ncDE.ObjectID
}

// subtreeHasLocalEdits reports whether id, or anything registered under it,
// changes the base (store.Record.Modified): a Created or Content-modified
// record (local bytes only in the delta area), a metadata edit, or a Moved
// record (prompts/155). forgetSubtree deletes unconditionally (including
// delta content), so callers must check this first wherever a forget is
// triggered by an upstream change rather than a local delete/rename:
// forgetting such a subtree would lose the edit permanently.
func subtreeHasLocalEdits(st *store.Store, id string) bool {
	return st.SubtreeModified(id)
}

// forgetSubtree removes a registered subtree bottom-up, recording every ID.
// Precondition: !subtreeHasLocalEdits(st, id) — callers must check first.
func forgetSubtree(st *store.Store, id string, res *RebaseResult) {
	for _, c := range st.ChildrenOf(id) {
		forgetSubtree(st, c.ID, res)
	}

	st.Forget(id) //nolint:errcheck
	res.Removed = append(res.Removed, id)
}
