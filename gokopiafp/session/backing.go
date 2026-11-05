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

import (
	"context"
	"log"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// ErrSourceGone: a live domain's source has no snapshots left in the
// repository. Returned by rebaseToLatest in place of a plain error.
var ErrSourceGone = errors.New("source has no snapshots in the repository")

// metaBackingMissing holds the UTC time the backing content was first seen
// missing, or "" while it is present.
const metaBackingMissing = "backingMissing"

// Kinds of backing content, for log lines, events and stats.
const (
	backingSource = "source"
	backingPinned = "pinned"
)

// isBackingGone reports whether err says the backing content is absent, as
// opposed to unreachable. Both sentinels come from a lookup that succeeded.
func isBackingGone(err error) bool {
	return errors.Is(err, gokopiafp.ErrNoSnapshots) ||
		errors.Is(err, snapshot.ErrSnapshotNotFound) ||
		errors.Is(err, ErrSourceGone)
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

	if missing {
		s.st.SetMeta(metaBackingMissing, time.Now().UTC().Format(time.RFC3339))
		log.Printf("[%s] backing missing: %s %q manifest=%q is not in the repository", tag, what, s.source, manifest)
	} else {
		s.st.SetMeta(metaBackingMissing, "")
		log.Printf("[%s] backing restored: %s %q manifest=%q is in the repository again", tag, what, s.source, manifest)
	}

	s.rec.Record(stats.BackingEvent{What: what, Source: s.source, Manifest: manifest, Missing: missing})

	if s.emit == nil {
		return
	}

	kind := "source.restored"
	if missing {
		kind = "source.missing"
	}

	s.emit(kind, map[string]any{"what": what, "source": s.source, "manifest": manifest})
}

// isContentGone reports whether a read failed because the object or one of
// its contents is not in the repository, as opposed to a transient I/O error.
func isContentGone(err error) bool {
	return errors.Is(err, object.ErrObjectNotFound) || errors.Is(err, content.ErrContentNotFound)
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
