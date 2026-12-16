package session

// External-change detection (design.md Q3/Q4) and the working-set change feed
// that surfaces it to Finder. The `.snapshots/<ts>/` historical subtree this
// file used to also implement was removed by prompts/054: history is now
// browsed by mounting one chosen snapshot as its own separate, pinned-manifest
// read-only domain (session.go's `Session.pinnedManifest`), not by exposing
// every retained snapshot under the live domain.

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kopia/kopia/snapshot"
	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// neverIndexSentinelName/neverIndexSuffix: a synthetic, always-present,
// zero-byte `.metadata_never_index` file — the classic macOS convention for
// asking Spotlight's indexer to skip a directory's contents. Applied to any
// live-tree directory literally named `.git` (prompts/053), after live
// investigation found git-annex's hashed object store under
// `.git/annex/objects/` was the dominant source of Spotlight/reconciliation
// traffic — the `.snapshots`-only version of this tactic (049) is gone along
// with `.snapshots` itself (prompts/054), but the live-tree `.git` case this
// generalized to remains.
const (
	neverIndexSentinelName = ".metadata_never_index"
	neverIndexSuffix       = "/" + neverIndexSentinelName
)

// neverIndexSentinelIDFor/neverIndexSentinelItemFor: the synthetic sentinel
// item for a given parent container.
func neverIndexSentinelIDFor(parentID string) string {
	return parentID + neverIndexSuffix
}

// The sentinel's metadata. Every field fileproviderd sees is set to a
// fixed, valid value: a zero ModTime reached it as year 0001, which it
// could not put on the file, so it re-sent a modifyItem for the mtime every
// 200 ms (prompts/119). Fixed, not "now", so the item never changes.
// fileproviderd keeps its own creation date (Item has none).
var neverIndexSentinelModTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	neverIndexSentinelMode = 0o644
	// Changed with the metadata so fileproviderd takes it for sentinels it
	// already knows.
	neverIndexSentinelVersion = "neverindex-2"
)

func neverIndexSentinelItemFor(parentID string) Item {
	return Item{
		ID:       neverIndexSentinelIDFor(parentID),
		Parent:   parentID,
		Name:     neverIndexSentinelName,
		Type:     "f",
		Size:     0,
		ModTime:  neverIndexSentinelModTime,
		Mode:     neverIndexSentinelMode,
		UnderGit: true,
		Version:  neverIndexSentinelVersion,
	}
}

// isNeverIndexSentinelID reports whether id is a synthetic
// `.metadata_never_index` sentinel, returning its (synthetic) parent's ID.
func isNeverIndexSentinelID(id string) (parentID string, ok bool) {
	if strings.HasSuffix(id, neverIndexSuffix) {
		return strings.TrimSuffix(id, neverIndexSuffix), true
	}

	return "", false
}

// neverIndexSentinelParentErr answers whether parentID still has a sentinel
// (prompts/164 decision 20, 146 D1): only a live, non-package directory
// named `.git`, the rule opDirEnumerate lists it by. nil means it does;
// otherwise the response to give for the sentinel itself, `not-found` (the
// sentinel is gone, so fileproviderd deletes its disk copy) or, for a store
// that can't be read, `op-failed` (prompts/152).
func (s *Session) neverIndexSentinelParentErr(parentID string) []byte {
	sentinelID := neverIndexSentinelIDFor(parentID)

	rec, err := s.st.Lookup(parentID)

	switch {
	case errors.Is(err, store.ErrUnknownItem):
		return errResponse(CodeNotFound, "no item %q", sentinelID)
	case err != nil:
		log.Printf("[%s] lookup %q: %v; answering op-failed, not not-found", tag, parentID, err)
		return errResponse(CodeOpFailed, "looking up %q: %v", parentID, err)
	}

	if rec.Tombstone || rec.Name != ".git" || rec.Type != string(snapshot.EntryTypeDirectory) || rec.PackageType != "" {
		return errResponse(CodeNotFound, "no item %q", sentinelID)
	}

	if _, inside := s.packageRootOf(parentID); inside {
		return errResponse(CodeNotFound, "no item %q", sentinelID)
	}

	return nil
}

// pollSnapshots re-lists the source's manifests, diffs against the last-known
// set persisted in the store, and reports what changed (design Q4). The
// caller (Swift) signals the enumerators when Changed is true. A pinned
// session (prompts/054) never polls: its view is a single, fixed manifest
// that can never change, so there is nothing to detect.
type PollResult struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Count   int      `json:"count"`
	Changed bool     `json:"changed"`
	// SourceMissing: the listing succeeded and the source has no snapshots
	// left (prompts/075). Never set by a failed listing.
	SourceMissing bool `json:"sourceMissing"`
}

func (s *Session) poll(ctx context.Context) (PollResult, error) {
	if s.pinnedManifest != "" {
		return PollResult{Count: 1, Added: []string{}, Removed: []string{}}, nil
	}

	// Serialized against uploads and rebase through the same actor slot as
	// opSnapshotCreate (prompts/047): a poll landing mid-upload would
	// otherwise race the very commit that's about to change what "current"
	// means for it.
	if err := s.deb.acquire(); err != nil {
		return PollResult{}, err
	}
	defer s.deb.release()

	// prompts/191: a stalled listing must not hold the slot for long.
	wctx, endWatch := s.watchRead(ctx, "poll")

	infos, err := s.repo.ListSnapshotManifests(wctx, s.source)
	if err = endWatch(err); err != nil {
		return PollResult{}, err
	}

	current := map[string]bool{}
	ids := make([]string, 0, len(infos))

	for _, info := range infos {
		current[info.ID] = true
		ids = append(ids, info.ID)
	}

	sort.Strings(ids)

	prev := map[string]bool{}
	if raw := s.st.GetMeta(metaManifestSet); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			if id != "" {
				prev[id] = true
			}
		}
	}

	var res PollResult

	for id := range current {
		if !prev[id] {
			res.Added = append(res.Added, id)
		}
	}

	for id := range prev {
		if !current[id] {
			res.Removed = append(res.Removed, id)
		}
	}

	sort.Strings(res.Added)
	sort.Strings(res.Removed)

	res.Count = len(current)
	res.Changed = len(res.Added)+len(res.Removed) > 0
	res.SourceMissing = len(infos) == 0

	s.noteBacking(backingSource, s.st.GetMeta("baseManifest"), res.SourceMissing)

	// Emit arrays, never JSON null: a nil slice marshals to null, which a
	// non-optional Swift [String] cannot decode ("data couldn't be read because
	// it is missing"), breaking the poll peek.
	if res.Added == nil {
		res.Added = []string{}
	}

	if res.Removed == nil {
		res.Removed = []string{}
	}

	s.st.SetMeta(metaManifestSet, strings.Join(ids, ","))

	// infos is StartTime-sorted oldest-first (ListSnapshotManifests), unlike
	// ids above which is lexically sorted by manifest id for set-diffing —
	// take the true chronological latest from infos, not ids.
	latest := ""
	if len(infos) > 0 {
		latest = infos[len(infos)-1].ID
	}

	s.rec.Record(stats.PollEvent{
		Count: res.Count, Added: len(res.Added), Removed: len(res.Removed),
		Ms: 0, Time: time.Now().UTC(),
		Base: s.st.GetMeta("baseManifest"), Latest: latest,
	})

	return res, nil
}

const metaManifestSet = "manifestSet"

// rebaseToLatest advances the mutable top onto the source's latest snapshot when
// another kopia client has moved it ahead of our base, so external additions,
// edits and deletions surface in the live Finder view (design Q3). It preserves
// item IDs and local dirty edits (last-writer-wins). Idempotent: a no-op once
// the base already equals the latest manifest, so it is cheap to call on every
// working-set enumeration. A pinned session (prompts/054) never rebases: its
// view is fixed at open and never changes.
func (s *Session) rebaseToLatest(ctx context.Context) error {
	if s.pinnedManifest != "" {
		return nil
	}

	// Serialized against uploads and against a concurrent poll/rebase through
	// the same actor slot as opSnapshotCreate (prompts/047): rebaseDir's
	// store mutations (Register/AdvanceBase/
	// ClearTombstone) must not interleave with a commit that's changing the
	// very state they're reconciling against.
	if err := s.deb.acquire(); err != nil {
		return err
	}
	defer s.deb.release()

	// prompts/191: the rebase's storage calls hold the slot; a stall there
	// held up a commit's retry for 8 min. Cut it at the stall threshold.
	ctx, endWatch := s.watchRead(ctx, "rebase")

	return endWatch(s.rebaseLocked(ctx))
}

// rebaseLocked is rebaseToLatest's work, with the actor slot held.
func (s *Session) rebaseLocked(ctx context.Context) error {
	if err := s.repo.Refresh(ctx); err != nil {
		return err
	}

	baseManifest := s.st.GetMeta("baseManifest")

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		return err
	}

	if len(infos) == 0 {
		s.noteBacking(backingSource, baseManifest, true)

		return errors.Wrapf(ErrSourceGone, "source %q", s.source)
	}

	latest := infos[len(infos)-1]

	// prompts/142: the slice was missing from this very manifest; don't
	// descend it again on every feed. A newer manifest is checked afresh.
	subpathMissingIn := s.st.GetMeta(metaSubpathMissingIn)
	if subpathMissingIn != "" && subpathMissingIn == latest.ID {
		return errors.Wrapf(ErrSubpathGone, "subpath %q, manifest %s", s.subpath, latest.ID)
	}

	if subpathMissingIn == "" {
		s.noteBacking(backingSource, baseManifest, false)
	}

	if latest.ID == baseManifest {
		return nil
	}

	// Guard against prompts/034-rebase-resurrects-deleted-item-after-upload-commit.md:
	// rebaseToLatest reads "latest" through a logically separate read handle
	// (design Q4 / gokopiafp/kopiafp.go Refresh) that can still lag an upload
	// our OWN upload handle already committed — CommitSnapshot purges a
	// deleted item's tombstone (its only protection against re-registration)
	// the instant that upload lands, synchronously with advancing
	// baseManifest. Reconciling against a tree that is actually older than
	// our own base would resurrect whatever it just deleted. Only proceed
	// when latest is genuinely newer than the base we already have.
	//
	// Primary check (prompts/043-rebasetolatest-livelock.md): compare
	// latest.StartTime against baseManifestTime, a timestamp persisted
	// alongside baseManifest itself every time it's set (Hydrate,
	// CommitSnapshot, gokopiafp.Rebase) — store.Store.BaseManifestTime. This
	// does not depend on baseManifest's own ID still being present in *this*
	// listing. The original check did (searching infos for baseManifest's
	// ID), and that livelocked permanently on a source whose automated
	// snapshotter commits every few minutes: baseManifest is always the most
	// recent of those, and once it — a non-milestone snapshot — ages out of
	// this source's retained set faster than rebaseToLatest's own poll
	// cadence can catch it, no future poll can ever find it again, so every
	// subsequent call skipped forever (observed live: 43 consecutive skips
	// over 24+ hours, zero successful rebases, while uploads kept landing
	// every few minutes the whole time).
	if baseTime, ok := s.st.BaseManifestTime(); ok {
		if !latest.StartTime.After(baseTime) {
			log.Printf("[rebase] skip: latest manifest %q (start=%s) is not newer than tracked base %q (start=%s)",
				latest.ID, latest.StartTime, baseManifest, baseTime)

			return nil
		}
	} else if baseManifest != "" {
		// Pre-upgrade store: baseManifest was set before baseManifestTime
		// existed. Fall back to the original ID-presence check until the
		// next Hydrate/CommitSnapshot/Rebase populates it — self-heals on
		// this session's very next successful write to baseManifest.
		found := false

		for _, info := range infos {
			if info.ID == baseManifest {
				found = true

				break
			}
		}

		if !found {
			log.Printf("[rebase] skip: base manifest %q not visible via read handle yet (stale read handle, no recorded base time); latest seen=%q",
				baseManifest, latest.ID)

			return nil
		}
	}

	// A subpath domain's store root is the subtree at s.subpath, not the
	// manifest's whole-source root (prompts/091). Rebasing onto the full root
	// re-rooted the slice onto the entire source, and the next commit then
	// spliced that whole tree in at /<subpath> (prompts/092).
	newRoot := latest.RootEntry

	if s.subpath != "" {
		newRoot, err = gokopiafp.DescendVia(ctx, s.repo, latest.RootEntry, s.subpath)
		if errors.Is(err, gokopiafp.ErrPathNotFound) {
			s.st.SetMeta(metaSubpathMissingIn, latest.ID)
			s.noteBacking(backingSubpath, latest.ID, true)
			log.Printf("[%s] subpath %q is not in source %q's latest manifest %s (%v); not rebasing, commits held until it is back",
				tag, s.subpath, s.source, latest.ID, err)

			return errors.Wrapf(ErrSubpathGone, "subpath %q, manifest %s", s.subpath, latest.ID)
		}

		if err != nil {
			return errors.Wrapf(err, "resolving subpath %q in latest manifest %q", s.subpath, latest.ID)
		}

		if subpathMissingIn != "" {
			s.st.SetMeta(metaSubpathMissingIn, "")
			s.noteBacking(backingSubpath, latest.ID, false)

			// Edits held while the slice was gone (createSnapshotChecked)
			// get a commit now, not at the next unrelated edit. Scheduled
			// from a goroutine: this holds the actor slot the commit needs.
			if s.st.DirtyCount() > 0 {
				go s.deb.schedule()
			}
		}
	}

	res, err := gokopiafp.Rebase(ctx, s.repo, s.st, newRoot, latest.ID, latest.StartTime)
	if err != nil {
		return err
	}

	s.reportRebase(res)

	// Recorded on every successful Rebase call, not just when something
	// actually changed: Rebase advances baseManifest unconditionally even
	// when the root ObjectID is unchanged (rebase.go), and an external audit
	// (gokopiafp/cmd/actionaudit, prompts/045's addendum) needs every base
	// transition — not only the ones with a nonzero diff — to reconstruct an
	// unbroken (prevManifest, manifest) timeline.
	s.rec.Record(stats.RebaseEvent{
		PrevManifest: baseManifest, Manifest: latest.ID,
		Updated: len(res.Updated), Added: len(res.Added),
		Removed: len(res.Removed), Conflicts: len(res.Conflicts),
	})

	return nil
}

// reportRebase carries a rebase's changes to the working-set feed and
// emits one conflict.detected per item both sides changed (prompts/126:
// ours is kept for content; see gokopiafp.Rebase for the rules). Used by
// the poll's rebase and by the commit's.
func (s *Session) reportRebase(res gokopiafp.RebaseResult) {
	s.markItemsChanged(append(append([]string(nil), res.Updated...), res.Added...)...)
	s.markItemsRemoved(res.Removed...)
	s.noteFromRebase(append(append(append([]string(nil), res.Updated...), res.Added...), res.Removed...)...)

	for _, id := range res.Conflicts {
		s.emit("conflict.detected", map[string]any{
			"item": id,
			"note": "another client changed this item while it had local changes; merged per prompts/126 (content: ours kept)",
		})
	}
}

// The working-set change feed carries mutable-top item churn to Finder:
// upload-state transitions (dirty→uploading→clean, clearing the "waiting to
// upload" badge) and rebaseToLatest's additions and removals
// (design Q3's external-change fast-forward, prompts/044). It used to also
// carry `.snapshots` folder adds/removes; that half is gone with `.snapshots`
// itself (prompts/054). The anchor is a session-local generation counter,
// bumped only when there is something to report — the system never inspects
// its value itself (WorkingSetEnumerator.enumerateChanges ignores the `from`
// anchor it's handed and always asks for the current drained state), it only
// needs to change when the feed does.
const metaChangeGen = "changeGen"

func (s *Session) currentChangeAnchor() string {
	if a := s.st.GetMeta(metaChangeGen); a != "" {
		return a
	}

	return "0"
}

func (s *Session) bumpChangeAnchor(r feedReply) string {
	gen, _ := strconv.ParseInt(s.st.GetMeta(metaChangeGen), 10, 64) //nolint:errcheck
	gen++
	v := strconv.FormatInt(gen, 10)
	s.st.SetMeta(metaChangeGen, v)

	// prompts/162: what this reply carries, for the gap report should it be
	// lost (feedmeasure.go).
	r.Anchor = v
	if data, err := json.Marshal(r); err == nil {
		s.st.SetMeta(metaFeedLastReply, string(data))
	}

	// The reply hands v to fileproviderd. Persist it first: a crash before
	// the drain wrote it would reopen at an older anchor (I5, prompts/147).
	s.st.Flush()

	return v
}

// workingSetAnchor is the working-set enumerator's currentSyncAnchor.
func (s *Session) workingSetAnchor() string {
	return s.currentChangeAnchor()
}

// workingSetBaseline is the working-set enumerator's initial enumerateItems.
// Nothing is seeded here any more: without `.snapshots`, the working set has
// no first-class items of its own, only the change feed below.
func (s *Session) workingSetBaseline() []Item {
	return []Item{}
}

// WorkingSetChanges is the working-set change feed.
type WorkingSetChanges struct {
	Added   []Item   `json:"added"`
	Removed []string `json:"removed"`
	Anchor  string   `json:"anchor"`
	// More asks Swift to pass moreComing: the pending sets had more than
	// one page (prompts/161), or a capability re-report (prompts/135,
	// capsresync.go) has more batches.
	More bool `json:"more,omitempty"`
	// prompts/162 (measurement only, feedmeasure.go). Gap: this request
	// came from an anchor other than the newest one built. RebaseMarked:
	// IDs a rebase marked since the last reply. FromRebase: how many of
	// this reply's IDs a rebase marked.
	Gap          *FeedGap `json:"gap,omitempty"`
	RebaseMarked int      `json:"rebaseMarked,omitempty"`
	FromRebase   int      `json:"fromRebase,omitempty"`
}

// workingSetChanges fast-forwards the mutable top onto the source's latest
// snapshot (a no-op for a pinned session), then drains and reports whatever
// item churn accumulated: upload-state transitions and rebase-driven
// additions and removals. Each change is reported as its item, with its
// parent; fileproviderd updates the parent from that (prompts/147).
func (s *Session) workingSetChanges(ctx context.Context) (WorkingSetChanges, error) {
	return s.workingSetChangesBatch(ctx, 0)
}

// workingSetChangesArgs are workingset.changes' optional args.
type workingSetChangesArgs struct {
	// BatchSize is the change observer's suggestedBatchSize (Swift resolves
	// an absent or 0 value to its own default). It bounds the IDs one reply
	// carries (prompts/161); 0 or absent means capsResyncBatch.
	BatchSize int `json:"batchSize"`
	// From is the anchor fileproviderd asks from (prompts/162: a gap means
	// a lost reply). Empty when Swift has none.
	From string `json:"from"`
}

// workingSetChangesBatch is workingSetChanges with each reply paged to at
// most batch IDs (0: capsResyncBatch), prompts/161: removed, then updated,
// then the capability re-report, in sorted order. The rest stays pending and
// the reply sets More, so Swift finishes with moreComing and fileproviderd
// asks again. A reply is one finishEnumeratingChanges, which the header
// calls a batch and caps at 100x suggestedBatchSize.
func (s *Session) workingSetChangesBatch(ctx context.Context, batch int) (WorkingSetChanges, error) {
	return s.workingSetChangesFrom(ctx, batch, "")
}

// workingSetChangesFrom is workingSetChangesBatch for a request from anchor
// from, which it checks for a lost reply first (prompts/162).
func (s *Session) workingSetChangesFrom(ctx context.Context, batch int, from string) (WorkingSetChanges, error) {
	gap := s.checkFeedGap(from)

	// A missing source or subpath is logged once, by noteBacking, not on
	// every feed.
	if rerr := s.rebaseToLatest(ctx); rerr != nil && !errors.Is(rerr, ErrSourceGone) && !errors.Is(rerr, ErrSubpathGone) {
		log.Printf("[%s] rebase to latest failed: %v", tag, rerr)
	}

	out := WorkingSetChanges{Gap: gap, RebaseMarked: s.takeRebaseMarked()}
	batch = resolveCapsBatch(batch)

	upd, del, left := s.drainPendingPage(batch)
	out.Removed = del
	out.FromRebase = s.drainedFromRebase(upd, del)

	// A package's descendants are invisible to fileproviderd
	// (session/package.go): a change inside one is reported as the package.
	reported := map[string]bool{}

	var owed []string

	for _, id := range upd {
		if root, ok := s.packageRootOf(id); ok {
			id = root
		}

		if reported[id] {
			continue
		}

		reported[id] = true

		rec, ok := s.st.Get(id)
		if !ok || rec.Tombstone {
			continue
		}

		if rec.ParkedFrom != "" {
			// Parked until its own rename arrives (prompts/158): reporting
			// the temporary name now would race that rename. The commit's
			// UnparkAll re-marks it if the rename never comes.
			continue
		}

		it, err := s.itemFromRecordLive(ctx, rec)
		if err != nil {
			// A symlink whose target can't be read now (prompts/164
			// decision 21): left out of this answer and still owed.
			owed = append(owed, id)
			continue
		}

		out.Added = append(out.Added, s.markUploading(it))
	}

	// Held back (decision 21): still owed, delivered by a later feed.
	s.markItemsChanged(owed...)

	// prompts/135: after a mode change, re-report every item so
	// fileproviderd drops the old mode's capabilities. It gets what the
	// page leaves; a full page defers it to the next reply.
	out.More = left

	if room := batch - len(upd) - len(del); room > 0 {
		resync, more := s.capsResyncNext(ctx, reported, room)
		out.Added = append(out.Added, resync...)
		out.More = out.More || more
	} else if s.capsResyncPending() {
		out.More = true
	}

	if left {
		log.Printf("[%s] workingset.changes: page of %d updated, %d removed (batch %d); more pending", tag, len(upd), len(del), batch)
	}

	s.noteOwed() // what the page left, flushed with the anchor below (prompts/162)

	if len(out.Added) > 0 || len(out.Removed) > 0 {
		out.Anchor = s.bumpChangeAnchor(feedReply{Updated: len(out.Added), Removed: len(out.Removed), FromRebase: out.FromRebase})
		log.Printf("[%s] feed reply anchor=%s from=%q +%d -%d fromRebase=%d rebaseMarked=%d more=%v",
			tag, out.Anchor, from, len(out.Added), len(out.Removed), out.FromRebase, out.RebaseMarked, out.More)
	} else {
		out.Anchor = s.currentChangeAnchor()
	}

	return out, nil
}
