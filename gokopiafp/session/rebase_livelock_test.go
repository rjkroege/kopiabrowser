package session

// Regression test for prompts/043-rebasetolatest-livelock.md: a live
// incident where rebaseToLatest silently skipped *every* call for 24+ hours
// (43 consecutive skips, zero successful rebases, confirmed via the
// extension's own log) while debounced uploads kept landing every few
// minutes the whole time. Root cause: the pre-fix guard
// (see [[034-rebase-resurrects-deleted-item-after-upload-commit]]) required
// baseManifest's own ID to still be present in the freshly-refreshed
// manifest listing before proceeding at all. On a source whose snapshotter
// commits every few minutes, baseManifest is always the most recent
// (non-milestone) snapshot; once that specific ID ages out of the source's
// retained/visible set faster than rebaseToLatest's own poll cadence can
// observe it, no future poll can ever find it again — every subsequent call
// skips forever, regardless of how much genuinely newer content has since
// landed.
//
// This reproduces that shape directly: baseManifest is pointed at an ID
// that will never again appear in any ListSnapshotManifests result (as if
// thinned away), while its own StartTime is still recorded
// (store.Store.BaseManifestTime) — the fix's whole point is that the
// recorded time alone is enough to keep making forward progress even when
// the ID itself is unrecoverable.

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestRebaseToLatestProceedsWhenBaseManifestIDIsNoLongerListed(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)
	sA, ok := m.session(handleA)
	if !ok {
		t.Fatal("no session")
	}

	source := sA.source
	ctx := contextForTest()

	// A real base, established the ordinary way (Hydrate + one commit), so
	// baseManifestTime starts out populated exactly as it would in
	// production before the livelock condition is simulated below.
	call(t, m, map[string]any{"op": "item.create", "handle": handleA,
		"args": map[string]any{"parentID": "root", "name": "keep.txt", "type": "f",
			"contentPath": writeTemp(t, "keep")}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

	if _, ok := sA.st.BaseManifestTime(); !ok {
		t.Fatal("test setup invalid: baseManifestTime not populated after a normal commit")
	}

	// Simulate the stuck condition: whatever baseManifest's real ID is,
	// pretend it has aged out of the retained/visible set entirely — no
	// future ListSnapshotManifests result will ever contain it again. Its
	// recorded StartTime (baseManifestTime, set by the real commit above) is
	// left exactly as it genuinely was — the fake repo's own clock, distinct
	// from wall-clock time, which is what the fix must compare against.
	sA.st.SetMeta("baseManifest", "manifest-thinned-away-and-unrecoverable")

	// An external client (source B) commits something genuinely newer.
	handleB := openOnFake(t, m, fake, source)
	call(t, m, map[string]any{"op": "item.create", "handle": handleB,
		"args": map[string]any{"parentID": "root", "name": "new-from-b.txt", "type": "f",
			"contentPath": writeTemp(t, "external")}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "external"}})

	if err := sA.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}

	if _, ok := sA.st.ChildID(store.RootID, "new-from-b.txt"); !ok {
		t.Error("rebaseToLatest did not pick up a genuinely newer external snapshot merely because " +
			"the old baseManifest ID no longer appears in the listing — the exact livelock shape " +
			"from prompts/043-rebasetolatest-livelock.md")
	}

	if got := sA.st.GetMeta("baseManifest"); got == "manifest-thinned-away-and-unrecoverable" {
		t.Error("baseManifest never advanced past the simulated thinned-away ID")
	}
}
