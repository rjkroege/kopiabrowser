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
	"sort"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// DirReader is the single content-addressed read Rebase needs: list a
// directory's children (each placeholder-compatible DirEntry JSON) given the
// directory's own DirEntry JSON. *Repo satisfies it against real kopia; tests
// substitute an in-memory fake.
type DirReader interface {
	ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error)
}

// RebaseResult reports what changed so the caller can notify FileProvider.
type RebaseResult struct {
	Updated   []string // clean records whose base advanced (→ didUpdate)
	Added     []string // newly registered external items (→ didUpdate)
	Removed   []string // items that vanished upstream (→ didDeleteItems)
	Conflicts []string // dirty items whose path also changed upstream (LWW: kept local)
	// TouchedContainers holds the IDs of directories whose own listing changed
	// (a child was added, removed, or updated) — the set FileProvider's
	// per-container enumerator must be signalEnumerator'd for, or externally
	// added content stays invisible in the live Finder view even though
	// store.bbolt is correct (prompts/044-rebase-does-not-signal-live-enumerator.md).
	// Deduplicated and sorted.
	TouchedContainers []string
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
		if err := rebaseDir(ctx, r, st, store.RootID, newRootJSON, &res); err != nil {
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

	res.TouchedContainers = dedupeSorted(res.TouchedContainers)

	return res, nil
}

// dedupeSorted returns ids deduplicated and sorted; nil if empty.
func dedupeSorted(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}

	seen := make(map[string]bool, len(ids))

	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}

	sort.Strings(out)

	return out
}

// rebaseDir reconciles the registered children of dirID against the new
// snapshot's listing of that directory (newDirJSON).
func rebaseDir(ctx context.Context, r DirReader, st *store.Store, dirID string, newDirJSON []byte, res *RebaseResult) error {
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

	for _, rec := range st.ChildrenOf(dirID) {
		seen[rec.Name] = true

		nc, present := newByName[rec.Name]
		if !present {
			// Vanished upstream. Keep local-only or locally-modified items (LWW);
			// forget a clean base-backed subtree — unless it shelters local content
			// underneath (e.g. a file created inside an otherwise-unmodified
			// directory that another client just deleted): forgetSubtree recurses
			// unconditionally, so forgetting here would destroy that content with
			// no copy left anywhere. Flag a conflict and keep the whole subtree
			// instead.
			if !rec.Dirty && rec.Base != nil {
				if subtreeHasDirtyContent(st, rec.ID) {
					res.Conflicts = append(res.Conflicts, rec.ID)
				} else {
					forgetSubtree(st, rec.ID, res)
					res.TouchedContainers = append(res.TouchedContainers, dirID)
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
			if subtreeHasDirtyContent(st, rec.ID) {
				res.Conflicts = append(res.Conflicts, rec.ID)

				continue
			}

			forgetSubtree(st, rec.ID, res)

			id, rerr := st.Register(dirID, nc)
			if rerr != nil {
				return rerr
			}

			res.Added = append(res.Added, id)
			res.TouchedContainers = append(res.TouchedContainers, dirID)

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
			if err := rebaseDir(ctx, r, st, rec.ID, nc, res); err != nil {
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
		res.TouchedContainers = append(res.TouchedContainers, dirID)
	}

	// New external children not registered and not locally tombstoned.
	tombstoned := st.TombstonesUnder(dirID)

	for name, nc := range newByName {
		if seen[name] || tombstoned[name] {
			continue
		}

		id, rerr := st.Register(dirID, nc)
		if rerr != nil {
			return rerr
		}

		res.Added = append(res.Added, id)
		res.TouchedContainers = append(res.TouchedContainers, dirID)
		// Do not recurse: an unregistered subtree faults fresh from its parent's
		// (now-updated) base when the user first enumerates it.
	}

	return nil
}

// subtreeHasDirtyContent reports whether id, or anything registered under it,
// is a Created or Content-modified record — local bytes that exist only in
// the delta area and have never reached the repository. forgetSubtree deletes
// unconditionally (including delta content), so callers must check this first
// wherever a forget is triggered by an upstream change rather than a local
// delete/rename: forgetting such a subtree would lose the edit permanently.
func subtreeHasDirtyContent(st *store.Store, id string) bool {
	if rec, ok := st.Get(id); ok && rec.Dirty {
		return true
	}

	for _, c := range st.ChildrenOf(id) {
		if subtreeHasDirtyContent(st, c.ID) {
			return true
		}
	}

	return false
}

// forgetSubtree removes a registered subtree bottom-up, recording every ID.
// Precondition: !subtreeHasDirtyContent(st, id) — callers must check first.
func forgetSubtree(st *store.Store, id string, res *RebaseResult) {
	for _, c := range st.ChildrenOf(id) {
		forgetSubtree(st, c.ID, res)
	}

	st.Forget(id) //nolint:errcheck
	res.Removed = append(res.Removed, id)
}
