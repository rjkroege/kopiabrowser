package session

// Backing-content presence (prompts/075). A domain's backing content can leave
// the repository as a normal event: retention and maintenance delete old
// manifests, and a user can delete every snapshot of a source with the kopia
// CLI. This file classifies those cases apart from a transient listing error
// and reports each transition once:
//
//   - live domain (r/w or r/o): a successful listing returns no snapshots of
//     the source (gokopiafp.ErrNoSnapshots);
//   - pinned domain: its manifest is not found (snapshot.ErrSnapshotNotFound).
//
// A failed listing never sets the state. The state is kept in the store's
// meta bucket, not in memory, because fileproviderd relaunches the extension
// every minute or two under load (design §8) and an in-memory flag would
// re-report the same transition on every relaunch.
//
// A live r/w domain keeps committing while its source is missing: the next
// snapshot recreates the source from the mount's tree (the user's decision,
// 2026-11-05). Once that snapshot is listed, the state clears.
//
// That holds only until maintenance collects the deleted snapshots' contents.
// A commit reuses unchanged files by object ID, so after that every commit
// fails with "object not found", and no retry can succeed (prompts/075 E2).
// createSnapshotChecked then blocks commits for the domain: it stops trying
// and emits commit.blocked once. Only files already on the Mac survive. The
// block lifts when the source has snapshots again (another client wrote one).

import (
	"context"
	"log"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// ErrSourceGone: a live domain's source has no snapshots left in the
// repository. Returned by rebaseToLatest in place of a plain error.
var ErrSourceGone = errors.New("source has no snapshots in the repository")

// ErrCommitsBlocked: the domain's commits are blocked because its source has
// no snapshots and the contents its unchanged files point at were collected.
var ErrCommitsBlocked = errors.New("commits blocked: the source's contents were removed from the repository")

// ErrSubpathGone: a live subpath domain's slice is not in its source's
// latest snapshot (prompts/142): another client deleted or renamed the
// directory. Returned by rebaseToLatest, and by a commit, which is held
// rather than recreating the directory: local edits stay on the Mac until
// a snapshot has the slice again.
var ErrSubpathGone = errors.New("subpath is not in the source's latest snapshot")

// metaSubpathMissingIn holds the latest manifest ID the subpath was found
// missing from, or "". rebaseToLatest doesn't descend that manifest again,
// so a missing slice is checked once per new manifest, not on every feed.
const metaSubpathMissingIn = "subpathMissingIn"

// metaCommitsBlocked holds the UTC time commits were blocked, or "".
const metaCommitsBlocked = "commitsBlocked"

// metaBackingMissing holds the UTC time the backing content was first seen
// missing, or "" while it is present.
const metaBackingMissing = "backingMissing"

// Kinds of backing content, for log lines, events and stats.
const (
	backingSource  = "source"
	backingPinned  = "pinned"
	backingSubpath = "subpath"
)

// isBackingGone reports whether err says the backing content is absent, as
// opposed to unreachable. Both sentinels come from a lookup that succeeded.
func isBackingGone(err error) bool {
	return errors.Is(err, gokopiafp.ErrNoSnapshots) ||
		errors.Is(err, snapshot.ErrSnapshotNotFound) ||
		errors.Is(err, ErrSourceGone) ||
		errors.Is(err, ErrSubpathGone)
}

// backingMissing reports whether the store last recorded the backing content
// as missing.
func (s *Session) backingMissing() bool {
	return s.st.GetMeta(metaBackingMissing) != ""
}

// noteBacking records the outcome of a successful presence check. It logs,
// records a stats event and emits source.missing / source.restored only when
// the state changes.
func (s *Session) noteBacking(what, manifest string, missing bool) {
	if missing == s.backingMissing() {
		return
	}

	switch {
	case missing && what == backingSubpath:
		s.st.SetMeta(metaBackingMissing, time.Now().UTC().Format(time.RFC3339))
		log.Printf("[%s] backing missing: subpath %q is not in source %q's latest manifest %q", tag, s.subpath, s.source, manifest)
	case missing:
		s.st.SetMeta(metaBackingMissing, time.Now().UTC().Format(time.RFC3339))
		log.Printf("[%s] backing missing: %s %q manifest=%q is not in the repository", tag, what, s.source, manifest)
	default:
		s.st.SetMeta(metaBackingMissing, "")
		if s.commitsBlocked() {
			s.st.SetMeta(metaCommitsBlocked, "")
			log.Printf("[%s] commits unblocked: source %q has snapshots again", tag, s.source)
		}
		if what == backingSubpath {
			log.Printf("[%s] backing restored: subpath %q is in source %q's latest manifest %q again", tag, s.subpath, s.source, manifest)
		} else {
			log.Printf("[%s] backing restored: %s %q manifest=%q is in the repository again", tag, what, s.source, manifest)
		}
	}

	s.rec.Record(stats.BackingEvent{What: what, Source: s.source, Manifest: manifest, Missing: missing})

	if s.emit == nil {
		return
	}

	kind := "source.restored"
	if missing {
		kind = "source.missing"
	}

	s.emit(kind, map[string]any{"what": what, "source": s.source, "subpath": s.subpath, "manifest": manifest})
}

// isContentGone reports whether a read failed because the object, one of its
// contents, or the pack blob holding them is not in the repository, as opposed
// to a transient I/O error. Callers reach it through readRetryingMissingBlob,
// so a missing blob counts only after an index refresh confirmed it.
func isContentGone(err error) bool {
	return errors.Is(err, object.ErrObjectNotFound) ||
		errors.Is(err, content.ErrContentNotFound) ||
		errors.Is(err, blob.ErrBlobNotFound)
}

// readRetryingMissingBlob runs read, and once more after refreshing the
// repository's indexes if it failed on a missing pack blob.
//
// Seen live in the VM (prompts/075, 2026-11-05): after `kopia maintenance run
// --full` collected a deleted pinned snapshot's contents, the extension's
// index still listed them, so the read got past the index and failed with
// "BLOB not found", not ErrContentNotFound. Maintenance also rewrites live
// contents into new packs and deletes the old ones, which a stale index sees
// the same way. The refresh tells the two apart: moved contents read fine on
// the retry, collected ones fail again (ErrContentNotFound, or the blob still
// missing) and are then classified gone. A failed refresh leaves the original
// error, which isContentGone would misclassify, so it is wrapped as transient.
func (s *Session) readRetryingMissingBlob(ctx context.Context, what, itemID string, read func() error) error {
	err := read()
	if err == nil || !errors.Is(err, blob.ErrBlobNotFound) {
		return err
	}

	log.Printf("[%s] %s: item=%s: pack blob missing, refreshing the index and retrying: %v", tag, what, itemID, err)

	if rerr := s.repo.Refresh(ctx); rerr != nil {
		log.Printf("[%s] %s: item=%s: index refresh failed: %v", tag, what, itemID, rerr)
		return errors.Errorf("pack blob missing and the index refresh failed (%v): %v", rerr, err)
	}

	return read()
}

// checkPinnedBacking runs when an already-hydrated pinned store reopens. Such a
// store reopens without asking the repository (reads go by object ID), so
// this checks that the pinned manifest still exists. It never fails the
// open: the contents stay readable until maintenance collects them
// (prompts/075 Step 4). A lookup that fails for any reason other than a clean
// "not found" changes nothing.
func (s *Session) checkPinnedBacking(ctx context.Context) {
	if s.pinnedManifest == "" {
		return
	}

	_, err := s.repo.LoadManifestInfo(ctx, s.pinnedManifest)

	switch {
	case err == nil:
		s.noteBacking(backingPinned, s.pinnedManifest, false)
	case isBackingGone(err):
		s.noteBacking(backingPinned, s.pinnedManifest, true)
	default:
		log.Printf("[%s] repo.open: pinned manifest %q check failed (state unchanged): %v", tag, s.pinnedManifest, err)
	}
}

// commitsBlocked reports whether the store records this domain's commits as
// blocked (see the package comment).
func (s *Session) commitsBlocked() bool {
	return s.st.GetMeta(metaCommitsBlocked) != ""
}

// subpathMissing reports whether the store records the slice as missing
// from its source's latest snapshot (prompts/142). It reads
// metaSubpathMissingIn rather than metaBackingMissing, which doesn't say
// which backing went missing.
func (s *Session) subpathMissing() bool {
	return s.st.GetMeta(metaSubpathMissingIn) != ""
}

// backingAnswer is the backing state repo.open's answer carries, adopted or
// fresh (prompts/188). Its events go only to the Provider holding the
// session, so a transition while none did is otherwise never seen: the
// Provider sets the picker's flags from these on every open.
func (s *Session) backingAnswer() (subpathMissing, commitsBlocked bool) {
	return s.subpathMissing(), s.commitsBlocked()
}

// releaseParked ends the parking of every item still parked at the start of
// a commit (decision 23, prompts/158): its own rename never came, so it may
// have been deleted on disk without a deleteItem. Rather than lose it, it
// stays under its temporary name, goes into this commit, and is reported to
// fileproviderd through the working-set feed. Each one is an error worth
// seeing: Swift logs the rename.parked.unresolved event at .error.
func (s *Session) releaseParked() {
	for _, rec := range s.st.UnparkAll() {
		log.Printf("[%s] PARKED ITEM NEVER RENAMED: id=%q parent=%q left %q and stays as %q; committing and reporting it under that name",
			tag, rec.ID, rec.ParentID, rec.ParkedFrom, rec.Name)

		s.markItemsChanged(rec.ID)

		if s.emit != nil {
			s.emit("rename.parked.unresolved", map[string]any{
				"itemID": rec.ID, "parentID": rec.ParentID, "name": rec.Name, "parkedFrom": rec.ParkedFrom,
			})
		}
	}
}

// createSnapshotChecked is CreateSnapshot for a live domain, with the E2 rule:
//
//   - while commits are blocked it returns ErrCommitsBlocked without trying;
//   - while the subpath is missing from the latest snapshot it returns
//     ErrSubpathGone without trying (prompts/142);
//   - a missing pack blob refreshes the indexes and retries once, as reads do;
//   - a commit that fails on missing content while a successful listing shows
//     the source has no snapshots blocks commits and emits commit.blocked.
//
// Any other failure, including a failed listing, is returned as is, so the
// next commit tries again. The caller holds the actor slot.
func (s *Session) createSnapshotChecked(ctx context.Context, trigger string, held map[string]bool) (gokopiafp.SnapshotResult, error) {
	if s.commitsBlocked() {
		return gokopiafp.SnapshotResult{}, errors.Wrapf(ErrCommitsBlocked, "source %q", s.source)
	}

	if m := s.st.GetMeta(metaSubpathMissingIn); m != "" {
		return gokopiafp.SnapshotResult{}, errors.Wrapf(ErrSubpathGone, "commit held: subpath %q of source %q (latest manifest %s); %d unsaved items stay local",
			s.subpath, s.source, m, s.st.DirtyCount())
	}

	s.releaseParked()

	// No snapshot reads a package mid-replace (replacePackageContents,
	// prompts/189): the overlay lists each directory's children while the
	// upload runs, so the upload and its commit hold muPackage throughout.
	// A package modify waits for an upload in flight, and the reverse.
	s.muPackage.RLock()
	defer s.muPackage.RUnlock()

	var res gokopiafp.SnapshotResult

	// An attempt that makes no progress is reported slow, then ended
	// (uploadwatch.go); so is one the user stops.
	wctx, endWatch := s.watchUpload(ctx)

	err := s.readRetryingMissingBlob(wctx, "snapshot", trigger, func() error {
		var cerr error
		res, cerr = s.repo.CreateSnapshotHolding(wctx, s.st, s.source, trigger, s.rec, held)

		return cerr
	})

	err = endWatch(err)
	if err == nil {
		s.reportCommitMerge(res, trigger)

		return res, nil
	}

	if !isContentGone(err) {
		return res, err
	}

	infos, lerr := s.repo.ListSnapshotManifests(ctx, s.source)
	if lerr != nil {
		log.Printf("[%s] snapshot: content missing, and listing source %q failed (commits not blocked): %v", tag, s.source, lerr)
		return res, err
	}

	if len(infos) > 0 {
		// The source is there, so this isn't E2. Leave it retryable.
		return res, err
	}

	s.noteBacking(backingSource, s.st.GetMeta("baseManifest"), true)
	s.st.SetMeta(metaCommitsBlocked, time.Now().UTC().Format(time.RFC3339))
	log.Printf("[%s] commits blocked: source %q has no snapshots and its contents were removed from the repository; %d unsaved items stay local only: %v",
		tag, s.source, s.st.DirtyCount(), err)
	s.rec.Record(stats.BackingEvent{What: "commits", Source: s.source, Missing: true})

	if s.emit != nil {
		s.emit("commit.blocked", map[string]any{"source": s.source, "error": err.Error()})
	}

	return res, errors.Wrapf(ErrCommitsBlocked, "source %q: %v", s.source, err)
}

// reportCommitMerge reports what the commit's rebase onto the source's
// latest changed (prompts/126), the conflicts of merging a manifest another
// client saved while the commit uploaded (stage 2), and any such manifest
// left unmerged.
func (s *Session) reportCommitMerge(res gokopiafp.SnapshotResult, trigger string) {
	if res.Rebase != nil {
		s.reportRebase(*res.Rebase)

		if len(res.Rebase.Conflicts) > 0 {
			s.rec.Record(stats.ConflictEvent{Manifest: res.Manifest.ID, Trigger: trigger})
		}
	}

	for _, p := range res.MergeConflicts {
		if s.emit != nil {
			s.emit("conflict.detected", map[string]any{
				"path": p,
				"note": "another client saved this path while our commit uploaded; merged per prompts/126 (content: ours kept)",
			})
		}
	}

	if len(res.Overtaken) > 0 && s.emit != nil {
		s.emit("commit.overtaken", map[string]any{
			"manifest": res.Manifest.ID,
			"source":   s.source,
			"by":       res.Overtaken,
		})
	}
}
