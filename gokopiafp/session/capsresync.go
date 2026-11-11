package session

// Capability re-report (prompts/135). Swift derives every item's
// capabilities from the session's mode: r/o items get read-only
// capabilities, r/w items get r/w ones. fileproviderd caches them. When a
// subdomain configured r/w opens r/o (the KopiaWriter is off), or the
// reverse, fileproviderd still holds the old capabilities until each item is
// reported again. With r/w capabilities cached on a r/o mount, a shell write
// succeeds locally and fileproviderd retries the refused upload forever.
//
// So the store remembers which mode the items were last reported in
// (metaCapsMode). When a session opens in the other mode, the working-set
// change feed re-reports every registered item, one batch (the observer's
// suggestedBatchSize, else capsResyncBatch) at a time with moreComing, and then records the new mode. The cursor is
// persisted, so a Provider recycle mid-walk resumes where it stopped.

import (
	"context"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

const (
	// metaCapsMode is "ro" or "rw": the mode the items were last reported
	// in. Missing (a store from before 135) counts as "rw".
	metaCapsMode = "capsMode"
	// metaCapsCursor is the last item ID re-reported by an unfinished walk,
	// and metaCapsWalkMode the mode that walk reports. A walk interrupted by
	// another mode change starts over.
	metaCapsCursor   = "capsResyncCursor"
	metaCapsWalkMode = "capsResyncMode"
)

// capsResyncBatch bounds the items one working-set feed re-reports when the
// caller passes no batch size (workingset.changes without batchSize). Swift
// passes the change observer's suggestedBatchSize instead; fileproviderd
// enforces at most 100x that per reply. var for tests.
var capsResyncBatch = 1000

// resolveCapsBatch is the re-report batch for a requested size: the
// request when positive, else capsResyncBatch.
func resolveCapsBatch(requested int) int {
	if requested > 0 {
		return requested
	}

	return capsResyncBatch
}

func capsModeOf(readOnly bool) string {
	if readOnly {
		return "ro"
	}

	return "rw"
}

// recordedCapsMode is the mode the items were last reported in.
func recordedCapsMode(st *store.Store) string {
	if v := st.GetMeta(metaCapsMode); v != "" {
		return v
	}

	return "rw"
}

// capsResyncPending reports whether fileproviderd may hold capabilities of
// the other mode for some items: the mode changed, or a walk is unfinished
// (it may have reported some items in a mode that changed again since).
func (s *Session) capsResyncPending() bool {
	return recordedCapsMode(s.st) != capsModeOf(s.readOnly) || s.st.GetMeta(metaCapsCursor) != ""
}

// capsResyncNext returns the next batch (at most batch IDs; 0 means
// capsResyncBatch) of items to re-report, skipping IDs in reported (and
// adding to it). more is true while the walk isn't done; when it is, the
// new mode is recorded. Nothing when no resync is pending.
func (s *Session) capsResyncNext(ctx context.Context, reported map[string]bool, batch int) (items []Item, more bool) {
	if !s.capsResyncPending() {
		return nil, false
	}

	mode := capsModeOf(s.readOnly)

	cursor := s.st.GetMeta(metaCapsCursor)
	if s.st.GetMeta(metaCapsWalkMode) != mode {
		cursor = ""
		s.st.SetMeta(metaCapsWalkMode, mode)
	}

	batch = resolveCapsBatch(batch)
	ids := s.st.ItemIDsAfter(cursor, batch)

	for _, id := range ids {
		// A package's descendants are invisible to fileproviderd
		// (session/package.go).
		if _, ok := s.packageRootOf(id); ok {
			continue
		}

		if reported[id] {
			continue
		}

		rec, ok := s.st.Get(id)
		if !ok || rec.Tombstone || rec.ParkedFrom != "" { // parked: see workingSetChangesBatch
			continue
		}

		reported[id] = true

		it, err := s.itemFromRecordLive(ctx, rec)
		if err != nil {
			// Unreadable symlink target (prompts/164 decision 21): owed to
			// the regular feed, which retries it.
			s.markItemsChanged(id)
			continue
		}

		items = append(items, s.markUploading(it))
	}

	if len(ids) < batch {
		s.st.SetMeta(metaCapsMode, mode)
		s.st.SetMeta(metaCapsCursor, "")
		s.st.SetMeta(metaCapsWalkMode, "")

		return items, false
	}

	s.st.SetMeta(metaCapsCursor, ids[len(ids)-1])

	return items, true
}
