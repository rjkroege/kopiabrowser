package gokopiafp

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/upload"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// SnapshotResult reports a completed snapshot.
type SnapshotResult struct {
	Manifest ManifestInfo
	Counters OverlayCounters
	Expired  int // manifests deleted by retention policy application
	// Committed is false when nothing was saved: after rebasing onto the
	// source's latest nothing was left to commit (prompts/126). Manifest is
	// then the latest.
	Committed bool
	// Rebase is the commit-time rebase onto the source's latest
	// (prompts/126), nil when the base was already the latest. The caller
	// reports its changes to the working-set feed.
	Rebase *RebaseResult
	// Overtaken lists manifests another client saved while this commit
	// uploaded that are still not merged after the merge rounds
	// (prompts/126 stage 2): the latest may then be theirs, not ours.
	Overtaken []string
	// MergeConflicts lists the paths where merging an overtaking manifest
	// met a change on both sides (prompts/126 stage 2; ours kept for
	// content).
	MergeConflicts []string
}

// afterOverlayHook, if non-nil, runs after the overlay is built (content frozen)
// and before the upload starts. Tests use it to inject a concurrent local edit
// and prove the snapshot captured the frozen pre-edit content. Always nil in
// production.
var afterOverlayHook func()

// afterLatestHook, if non-nil, runs in a subpath commit right after the
// kTLD's current latest snapshot has been read and before the splice is
// built on it, with the committing store's subpath. Tests use it to park one
// subdomain's commit on a stale latest while a sibling subdomain commits
// (prompts/124 A1). Always nil in production.
var afterLatestHook func(subpath string)

// sourceCommitLocks holds one mutex per kTLD (source string), so commits of
// one kTLD from different stores in this process never overlap
// (prompts/124). A subpath commit reads the kTLD's latest snapshot, splices
// its own subtree into it, and saves the result; two of those interleaved
// make the later save drop the earlier one's edits. With the one writer
// process (KopiaWriter) every r/w subdomain on this Mac commits here, so
// this lock is what makes their commits sequential.
var sourceCommitLocks sync.Map // source -> *sync.Mutex

func lockSourceCommit(source string) (unlock func()) {
	v, _ := sourceCommitLocks.LoadOrStore(source, &sync.Mutex{})
	mu := v.(*sync.Mutex) //nolint:forcetypeassert
	mu.Lock()

	return mu.Unlock
}

// CreateSnapshot uploads the store's current state (base snapshot merged
// with local deltas) as a new snapshot of source, then commits the result
// back into the store: modified items get their fresh DirEntries, dirty
// flags clear, tombstones and delta content are released (prompts/design.md §7).
// trigger is recorded in the statistics log (§9.1).
func (r *Repo) CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (SnapshotResult, error) {
	return r.CreateSnapshotHolding(ctx, st, source, trigger, rec, nil)
}

// CreateSnapshotHolding is CreateSnapshot leaving the items in held (item
// IDs: files, or directories such as packages) at their last committed
// version: the snapshot has the version the previous one had, or nothing
// for an item never committed, and the items stay modified for a later
// snapshot (prompts/181).
func (r *Repo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (SnapshotResult, error) {
	// Held for the whole commit: from reading the latest snapshot through
	// SaveSnapshot, the merge of an overtaking manifest and the store commit.
	defer lockSourceCommit(source)()

	return r.createSnapshotLocked(ctx, st, source, trigger, rec, held)
}

// createSnapshotLocked is CreateSnapshotHolding for a caller holding the
// source's commit lock. Tests call it directly to play a commit from another
// Mac, which no lock in this process holds back.
func (r *Repo) createSnapshotLocked(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (SnapshotResult, error) {
	start := time.Now()

	// Captured before the upload so the manifest this call produces is tagged
	// with the exact base it was built from — the lineage chain
	// prompts/047's rebaseDir descent check walks to tell a name's legitimate
	// downstream recreation apart from a stale second writer's manifest that
	// never saw the delete at all.
	parentManifest := st.GetMeta("baseManifest")

	si, err := snapshot.ParseSourceInfo(source, "", "")
	if err != nil {
		return SnapshotResult{}, errors.Wrapf(err, "parsing source %q", source)
	}

	excluded := HeldSubtree(st, held)

	// Another client may have written since either handle last looked: a
	// sibling subdomain in another process (prompts/092), or another Mac or
	// the kopia CLI whose snapshot this store has rebased onto (prompts/165).
	// The overlay's clean entries then name objects only that client wrote,
	// and the uploader's VerifyObject on a stale upload handle fails with
	// "object not found" on every commit until the session reopens. So both
	// handles are refreshed before every commit, whole-kTLD and subpath
	// alike. The upload handle is used only inside CreateSnapshot, which
	// holds the kTLD's commit lock, so no upload is in flight on it here.
	if rerr := r.read.Refresh(ctx); rerr != nil {
		return SnapshotResult{}, errors.Wrap(rerr, "refreshing read handle before commit")
	}

	if rerr := r.upload.Refresh(ctx); rerr != nil {
		return SnapshotResult{}, errors.Wrap(rerr, "refreshing upload handle before commit")
	}

	// prompts/126: start from the source's latest, not from our base, so
	// another client's snapshot stays in the latest tree. Our edits are
	// kept per item (Rebase), theirs everywhere else.
	cr, err := r.rebaseBeforeCommit(ctx, st, source, trigger, rec)
	if err != nil {
		return SnapshotResult{}, err
	}

	if cr.Result != nil {
		parentManifest = st.GetMeta("baseManifest")
		excluded = HeldSubtree(st, held)

		if st.DirtyCount() == 0 {
			// Every local change gave way to theirs, or was already in the
			// latest: nothing to save.
			log.Printf("[snapshot] nothing left to commit after rebasing onto %s (trigger=%s)", cr.Latest.ID, trigger)

			return SnapshotResult{
				Manifest: ManifestInfo{
					ID:        cr.Latest.ID,
					Source:    cr.Latest.Source,
					StartTime: cr.Latest.StartTime,
					RootEntry: cr.Root,
				},
				Rebase: cr.Result,
			}, nil
		}
	}

	for _, rec := range st.ModifiedRecords() {
		if excluded[rec.ID] {
			continue
		}

		log.Printf("[snapshot] modified going into upload (trigger=%s): id=%q type=%q parent=%q name=%q dirty=%v tombstone=%v",
			trigger, rec.ID, rec.Type, rec.ParentID, rec.Name, rec.Dirty, rec.Tombstone)
	}

	if len(held) > 0 {
		log.Printf("[snapshot] held at their committed version (trigger=%s): items=%v, %d modified records", trigger, sortedIDs(held), len(excluded))
	}

	root, ov, err := buildOverlay(r.upload, st, held, excluded)
	if err != nil {
		return SnapshotResult{}, err
	}

	// The staging dir holds hard links pinning the frozen dirty content for the
	// duration of the upload; release them once the snapshot is done.
	defer os.RemoveAll(ov.StageDir) //nolint:errcheck

	// prompts/091: a domain scoped to a subtree of source (st.GetMeta("subpath"),
	// set at repo.open) commits into the *same shared lineage* as every other
	// domain of source, not an independent one — so its own overlay (rooted at
	// the subpath, from BuildOverlay above) must be grafted back into the
	// source's current whole tree before upload, not uploaded on its own.
	// "Current" is re-fetched fresh here, not st's own possibly-stale
	// baseManifest, because a sibling slice may have committed since this
	// session last synced (Task 4's mechanism writeup).
	uploadRoot := root

	subpath := st.GetMeta("subpath")
	if subpath != "" {
		rootDir, ok := root.(*overlayDir)
		if !ok {
			return SnapshotResult{}, errors.New("subpath splice: BuildOverlay returned an unexpected root type")
		}

		// Both handles were refreshed at the top of CreateSnapshot, so
		// "current" includes a sibling slice's commit from another process
		// and the splice can read its directories (prompts/092, 165).
		current, cerr := r.LatestSnapshot(ctx, source)
		if cerr != nil {
			return SnapshotResult{}, errors.Wrap(cerr, "resolving current source root for subpath splice")
		}

		if afterLatestHook != nil {
			afterLatestHook(subpath)
		}

		// Invariant (prompts/092): refuse — before uploading anything — a slice
		// whose store root is the whole source's root object (see
		// CheckSliceRootNotWholeSource). Not a heuristic on contents.
		if rootRec, ok := st.Get(store.RootID); ok {
			if ierr := CheckSliceRootNotWholeSource(ctx, r, parentManifest, rootRec.Base, subpath); ierr != nil {
				return SnapshotResult{}, ierr
			}
		}

		spliced, serr := buildSpliceRoot(ctx, rootDir.ov, current.RootEntry, subpath, root)
		if serr != nil {
			return SnapshotResult{}, errors.Wrap(serr, "splicing subpath into shared lineage")
		}

		uploadRoot = spliced
	}

	if afterOverlayHook != nil {
		afterOverlayHook()
	}

	man, expired, err := r.saveRoot(ctx, si, uploadRoot, parentManifest)
	if err != nil {
		rec.Record(stats.SnapshotEvent{Trigger: trigger, Err: err.Error()})
		return SnapshotResult{}, err
	}

	manRootJSON, err := EncodeDirEntry(man.RootEntry)
	if err != nil {
		return SnapshotResult{}, err
	}

	// storeRootJSON is what this domain's own store.RootID should now hold as
	// its Base — for a subpath domain that's the subpath's own subtree
	// *within* the just-uploaded (whole-source) manifest, not the manifest's
	// raw root, matching hydrate's same convention (session.go's opRepoOpen).
	// Resolved through the upload handle: it already has the new content: the
	// read handle hasn't refreshed yet at this point.
	storeRootJSON := manRootJSON
	if subpath != "" {
		storeRootJSON, err = descendPathWith(ctx, r.upload, manRootJSON, subpath)
		if err != nil {
			return SnapshotResult{}, errors.Wrap(err, "resolving subpath within freshly uploaded manifest")
		}
	}

	skipped, err := r.commitSnapshotToStore(ctx, st, man, storeRootJSON, ov.Captured, ov.CapturedMeta, excluded)
	if err != nil {
		return SnapshotResult{}, err
	}

	// The read handle cached its manifest/index set at open and doesn't know
	// about the snapshot the upload handle just wrote. Refresh it so history
	// and polling (both on the read handle) see the new manifest, and so the
	// next commit's rebase doesn't read a stale "latest" that lags our own
	// base.
	if rerr := r.read.Refresh(ctx); rerr != nil {
		return SnapshotResult{}, errors.Wrap(rerr, "refreshing read handle after snapshot")
	}

	// prompts/126 stage 2: another client may have saved while we
	// uploaded. Merge it into one more manifest, so the latest has both.
	mo, err := r.mergeOvertakers(ctx, st, si, source, subpath, cr.Latest, man, trigger, rec)
	if err != nil {
		return SnapshotResult{}, err
	}

	if mo.Manifest != nil {
		man = mo.Manifest
		storeRootJSON = mo.StoreRoot
		expired += mo.Expired

		if cr.Result == nil {
			cr.Result = &RebaseResult{}
		}

		cr.Result.Updated = append(cr.Result.Updated, mo.Rebase.Updated...)
		cr.Result.Added = append(cr.Result.Added, mo.Rebase.Added...)
		cr.Result.Removed = append(cr.Result.Removed, mo.Rebase.Removed...)
		cr.Result.Conflicts = append(cr.Result.Conflicts, mo.Rebase.Conflicts...)
	}

	rec.Record(stats.SnapshotEvent{
		Trigger:     trigger,
		Manifest:    string(man.ID),
		DurationMs:  time.Since(start).Milliseconds(),
		FilesReused: ov.Counters.CleanReuses,
		FilesHashed: ov.Counters.DirtyFileOpens,
		CleanOpens:  ov.Counters.CleanFileOpens,
		Skipped:     skipped,
		Expired:     expired,
	})

	return SnapshotResult{
		Manifest: ManifestInfo{
			ID:        string(man.ID),
			Source:    man.Source.String(),
			StartTime: man.StartTime.ToTime(),
			RootEntry: storeRootJSON,
		},
		Counters:       *ov.Counters,
		Expired:        expired,
		Committed:      true,
		Rebase:         cr.Result,
		Overtaken:      mo.Still,
		MergeConflicts: mo.Conflicts,
	}, nil
}

// saveRoot uploads root as a new snapshot of si tagged with parent (the
// lineage tag, when not empty), and applies the source's retention policy,
// as kopia's own `snapshot create` does, so KopiaBrowser-made snapshots are
// thinned like CLI-made ones. It returns the manifest and how many
// manifests retention expired.
func (r *Repo) saveRoot(ctx context.Context, si snapshot.SourceInfo, root fs.Directory, parent string) (*snapshot.Manifest, int, error) {
	var (
		man     *snapshot.Manifest
		expired int
	)

	err := repo.WriteSession(ctx, r.upload, repo.WriteSessionOptions{Purpose: "kopiabrowser snapshot"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			policyTree, perr := policy.TreeForSource(ctx, w, si)
			if perr != nil {
				return errors.Wrap(perr, "loading policy tree")
			}

			man, perr = upload.NewUploader(w).Upload(ctx, root, policyTree, si)
			if perr != nil {
				return errors.Wrap(perr, "uploading")
			}

			if parent != "" {
				if man.Tags == nil {
					man.Tags = map[string]string{}
				}

				man.Tags[tagLineageParent] = parent
			}

			if _, perr = snapshot.SaveSnapshot(ctx, w, man); perr != nil {
				return errors.Wrap(perr, "saving snapshot manifest")
			}

			expiredIDs, perr := policy.ApplyRetentionPolicy(ctx, w, si, true)
			if perr != nil {
				return errors.Wrap(perr, "applying retention policy")
			}

			expired = len(expiredIDs)

			return nil
		})

	return man, expired, err
}

// sortedIDs is m's keys, sorted, for logs.
func sortedIDs(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

// errNotInUploadedTree marks a modified item (or an ancestor directory) that
// isn't in the just-uploaded manifest because it was created or renamed after
// the overlay was frozen.
var errNotInUploadedTree = errors.New("not present in the uploaded tree")

// StuckRecordThreshold is how long a record may keep failing "not found
// among siblings" at commit time before it's treated as permanently stuck
// rather than a normal transient create/rename race
// (prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md).
// Comfortably longer than any legitimate transient race this skip logic was
// originally designed for (those resolve within a cycle or two).
const StuckRecordThreshold = 1 * time.Hour

// logCommitSkip records a commit-time skip for rec via st.MarkCommitSkipped
// and logs the appropriate line: a one-time verbose diagnostic the first
// time this record skips (evidence for prompts/088's still-open "why these
// specifically never resolve" question), a loud, distinctly greppable line
// once it's been stuck longer than StuckRecordThreshold, or the routine skip
// line otherwise. reason describes the specific skip; siblings is the
// resolved-parent's children map that failed to contain rec.Name (nil for
// the ancestor-not-in-tree case, where there is no siblings map at all) —
// only its key names are logged, on first occurrence, to avoid log spam.
func logCommitSkip(st *store.Store, rec store.Record, reason string, siblings map[string]json.RawMessage) {
	now := time.Now()

	firstSkipAt, known := st.MarkCommitSkipped(rec.ID, now)
	if !known {
		log.Printf("[snapshot] commit skip (%s): id=%q type=%q parent=%q name=%q",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name)

		return
	}

	switch {
	case firstSkipAt.Equal(now):
		names := make([]string, 0, len(siblings))
		for n := range siblings {
			names = append(names, n)
		}

		log.Printf("[snapshot] commit skip (%s), first occurrence — diagnostic: id=%q type=%q parent=%q name=%q gen=%d siblings=%v",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name, rec.Generation, names)
	case now.Sub(firstSkipAt) > StuckRecordThreshold:
		log.Printf("[snapshot] STUCK RECORD (skipped for over %s, %s): id=%q type=%q parent=%q name=%q",
			now.Sub(firstSkipAt).Round(time.Minute), reason, rec.ID, rec.Type, rec.ParentID, rec.Name)
	default:
		log.Printf("[snapshot] commit skip (%s): id=%q type=%q parent=%q name=%q",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name)
	}
}

// commitSnapshotToStore refreshes every modified record's base DirEntry from
// the freshly uploaded tree, then commits (prompts/design.md §7 post-snapshot step).
// Items that aren't in the uploaded tree — created or renamed while the upload
// ran — are skipped and left dirty for the next snapshot; the count of skipped
// items is returned. Only a genuine error (repo read failure, store
// inconsistency) aborts the commit: a straggler must never poison the whole
// batch, or one file added as the snapshot starts leaves every pending item
// dirty forever (the stuck-badge bug).
// rootJSON is the DirEntry this domain's own store.RootID should be refreshed
// against — the just-uploaded manifest's own root for a full-source domain,
// or (prompts/091) that manifest's subpath subtree for a subpath-scoped one;
// callers resolve this distinction (CreateSnapshot, above) since it depends
// on st's "subpath" meta, which this function has no other reason to know.
func (r *Repo) commitSnapshotToStore(ctx context.Context, st *store.Store, man *snapshot.Manifest, rootJSON []byte, captured, capturedMeta map[string]uint64, excluded map[string]bool) (int, error) {
	// O(delta); parent chains resolve via point lookups. Records held at
	// their committed version (prompts/181) weren't uploaded: they stay
	// modified, untouched, and so do their ancestors' Bases.
	var modified []store.Record

	for _, rec := range st.ModifiedRecords() {
		if !excluded[rec.ID] {
			modified = append(modified, rec)
		}
	}

	dirCache := map[string]map[string]json.RawMessage{} // itemID -> child name -> DirEntry JSON

	// listChildren returns the new snapshot's listing of the directory *item*
	// (resolved by walking item parent chains, so renames are followed).
	var listChildren func(itemID string) (map[string]json.RawMessage, error)

	listChildren = func(itemID string) (map[string]json.RawMessage, error) {
		if m, ok := dirCache[itemID]; ok {
			return m, nil
		}

		var dirJSON []byte

		if itemID == store.RootID {
			dirJSON = rootJSON
		} else {
			rec, ok := st.Get(itemID)
			if !ok {
				return nil, errors.Errorf("unknown directory item %q", itemID)
			}

			parentChildren, err := listChildren(rec.ParentID)
			if err != nil {
				return nil, err
			}

			j, ok := parentChildren[rec.Name]
			if !ok {
				return nil, errors.Wrapf(errNotInUploadedTree, "directory %q", rec.Name)
			}

			dirJSON = j
		}

		// Read the just-uploaded tree through the upload handle: it wrote the new
		// content, so it can resolve it immediately; the read handle hasn't
		// refreshed yet.
		children, err := readDirWith(ctx, r.upload, dirJSON)
		if err != nil {
			return nil, err
		}

		m := make(map[string]json.RawMessage, len(children))

		for _, c := range children {
			de, err := DecodeDirEntry(c)
			if err != nil {
				return nil, err
			}

			m[de.Name] = json.RawMessage(c)
		}

		dirCache[itemID] = m

		return m, nil
	}

	updates := map[string]json.RawMessage{store.RootID: json.RawMessage(rootJSON)}

	skipped := 0

	for _, rec := range modified {
		if rec.Tombstone || rec.ID == store.RootID {
			continue
		}

		if rec.ParkedFrom != "" {
			// Left out of the overlay on purpose (prompts/158): stays pending
			// until its own rename or the next commit's UnparkAll. Not a
			// commit skip: it mustn't count towards StuckRecordThreshold.
			log.Printf("[snapshot] commit: parked item left out: id=%q parent=%q name=%q parkedFrom=%q",
				rec.ID, rec.ParentID, rec.Name, rec.ParkedFrom)

			skipped++

			continue
		}

		siblings, err := listChildren(rec.ParentID)
		if err != nil {
			if errors.Is(err, errNotInUploadedTree) {
				// An ancestor directory isn't in this snapshot: rec was created or
				// renamed after the overlay was frozen. Leave it dirty for the next
				// snapshot instead of aborting the whole commit.
				logCommitSkip(st, rec, "ancestor not in tree", nil)
				skipped++

				continue
			}

			return 0, err
		}

		j, ok := siblings[rec.Name]
		if !ok {
			// same case at the leaf
			logCommitSkip(st, rec, "not found among siblings", siblings)
			skipped++

			continue
		}

		updates[rec.ID] = j
	}

	// Ancestor directories of a modified record are never themselves added to
	// updates by the loop above unless they are independently modified too —
	// so the moment nothing else dirty remains under them, BuildOverlay's
	// dirtyDirs walk (overlay.go) stops recomputing them and their stored Base
	// goes stale forever, silently baked back into the tree on the next
	// unrelated commit that reuses it verbatim (prompts/047 Part A). Refresh
	// every ancestor up to root the same way the leaf loop above already does
	// — listChildren is memoized, and resolving a leaf's siblings already
	// recursively resolved every ancestor along its path, so this is normally
	// a cache hit, not a new repo read.
	ancestors := map[string]bool{}

	for _, rec := range modified {
		for pid := rec.ParentID; pid != "" && pid != store.RootID && !ancestors[pid]; {
			ancestors[pid] = true

			p, ok := st.Get(pid)
			if !ok {
				break
			}

			pid = p.ParentID
		}
	}

	for id := range ancestors {
		if _, already := updates[id]; already {
			continue
		}

		rec, ok := st.Get(id)
		if !ok {
			continue
		}

		siblings, err := listChildren(rec.ParentID)
		if err != nil {
			if errors.Is(err, errNotInUploadedTree) {
				logCommitSkip(st, rec, "ancestor refresh, ancestor's own parent not in tree", nil)

				continue
			}

			return 0, err
		}

		j, ok := siblings[rec.Name]
		if !ok {
			logCommitSkip(st, rec, "ancestor refresh, not found among siblings", siblings)

			continue
		}

		updates[id] = j
	}

	if err := st.CommitSnapshotKeeping(updates, captured, capturedMeta, string(man.ID), man.StartTime.ToTime(), excluded); err != nil {
		return 0, err
	}

	return skipped, nil
}
