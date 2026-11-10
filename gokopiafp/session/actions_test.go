package session

// prompts/150 (120 sub-prompt K): the store-side half of each Finder custom
// action (Extension.performAction). Each test drives the same ops the Swift
// action does, then plays fileproviderd's part: it reads the working-set feed
// (what the action's signalEnumerator(.workingSet) leads to) and checks that
// what the feed reports agrees with item.get and dir.enumerate (120 I1, I9).
// The fileproviderd half is checked live (120 Z).

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// feed reads the working-set change feed the way WorkingSetEnumerator does.
func feedOf(t *testing.T, m *Manager, handle uint64) WorkingSetChanges {
	t.Helper()

	var out WorkingSetChanges
	mustUnmarshal(t, call(t, m, map[string]any{"op": "workingset.changes", "handle": handle}), &out)

	return out
}

// checkReportedAgree asserts each reported item is reported once and equals
// item.get and its parent's dir.enumerate entry, and returns them by ID.
func checkReportedAgree(t *testing.T, m *Manager, handle uint64, ch WorkingSetChanges) map[string]Item {
	t.Helper()

	byID := map[string]Item{}

	for _, it := range ch.Added {
		if _, dup := byID[it.ID]; dup {
			t.Errorf("feed reports %s twice", it.ID)
		}

		byID[it.ID] = it

		if got := itemGet(t, m, handle, it.ID); !reflect.DeepEqual(got, it) {
			t.Errorf("feed item %s disagrees with item.get:\n feed %+v\n get  %+v", it.ID, it, got)
		}

		if it.ID == "root" {
			continue
		}

		var listed *Item

		for _, kid := range enumerateList(t, m, handle, it.Parent) {
			if kid.ID == it.ID {
				listed = &kid
			}
		}

		if listed == nil {
			t.Errorf("feed item %s (%q) is not listed by its parent %s", it.ID, it.Name, it.Parent)
		} else if !reflect.DeepEqual(*listed, it) {
			t.Errorf("feed item %s disagrees with dir.enumerate:\n feed %+v\n enum %+v", it.ID, it, *listed)
		}
	}

	return byID
}

// SnapshotNow: snapshot.create, then the working set. Every item the commit
// cleaned is reported clean, once, as item.get and dir.enumerate show it.
func TestActionSnapshotNowReportsCommittedItemsClean(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)

	old := createFile(t, m, handle, "root", "old.txt", "v1")
	commit(t, m, handle)
	feedOf(t, m, handle) // drain the base commit's reports

	call(t, m, map[string]any{"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": old.ID, "contentPath": writeTemp(t, "v2")}})

	added := createFile(t, m, handle, "root", "new.txt", "new")
	dir := createDir(t, m, handle, "root", "dd")
	inner := createFile(t, m, handle, dir.ID, "inner.txt", "inner")

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "manual"}})

	got := checkReportedAgree(t, m, handle, feedOf(t, m, handle))

	for _, id := range []string{old.ID, added.ID, dir.ID, inner.ID} {
		it, ok := got[id]
		if !ok {
			t.Errorf("committed item %s not reported to the working set", id)
			continue
		}

		if it.Dirty || it.Uploading {
			t.Errorf("committed item %s reported dirty=%v uploading=%v; want clean", id, it.Dirty, it.Uploading)
		}
	}

	if again := feedOf(t, m, handle); len(again.Added) != 0 || len(again.Removed) != 0 {
		t.Errorf("feed not drained after delivery: %+v", again)
	}
}

// FetchNow: repo.poll, then (on changed) the working set, which rebases onto
// another client's snapshot. Its additions, edits and deletions are reported,
// and agree with item.get and dir.enumerate.
func TestActionFetchNowReportsExternalChanges(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	createFile(t, m, handle, "root", "edited.txt", "v1")
	createFile(t, m, handle, "root", "gone.txt", "doomed")
	commit(t, m, handle)
	feedOf(t, m, handle)

	// Our IDs for the base files, and poll's baseline manifest set.
	mine := enumerate(t, m, handle, "root")
	if _, err := s.poll(s.snapCtx); err != nil {
		t.Fatal(err)
	}

	other := openOnFake(t, m, fake, s.source)
	theirs := enumerate(t, m, other, "root")
	call(t, m, map[string]any{"op": "item.modify", "handle": other,
		"args": map[string]any{"itemID": theirs["edited.txt"].ID, "contentPath": writeTemp(t, "v2 from elsewhere")}})
	call(t, m, map[string]any{"op": "item.delete", "handle": other,
		"args": map[string]any{"itemID": theirs["gone.txt"].ID}})
	createFile(t, m, other, "root", "arrived.txt", "hello")
	commit(t, m, other)

	var pr PollResult
	mustUnmarshal(t, call(t, m, map[string]any{"op": "repo.poll", "handle": handle}), &pr)

	if !pr.Changed {
		t.Fatalf("repo.poll changed=false after another client's commit: %+v", pr)
	}

	ch := feedOf(t, m, handle)
	got := checkReportedAgree(t, m, handle, ch)

	edited, ok := got[mine["edited.txt"].ID]
	if !ok {
		t.Errorf("externally edited file not reported; feed %+v", ch)
	} else if edited.Version == mine["edited.txt"].Version {
		t.Errorf("edited file reported with its old version %q", edited.Version)
	}

	var arrived bool

	for _, it := range got {
		if it.Name == "arrived.txt" && it.Parent == "root" {
			arrived = true
		}
	}

	if !arrived {
		t.Errorf("externally added file not reported; feed %+v", ch)
	}

	if !containsID(ch.Removed, mine["gone.txt"].ID) {
		t.Errorf("externally deleted %s not reported removed; removed=%v", mine["gone.txt"].ID, ch.Removed)
	}

	callExpectError(t, m, map[string]any{"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": mine["gone.txt"].ID}}, CodeNotFound)

	if _, ok := enumerate(t, m, handle, "root")["gone.txt"]; ok {
		t.Error("externally deleted file still listed")
	}
}

// EvictHierarchy: hierarchy.evictable, evictItem (fileproviderd's), then
// prefetch.evict on what was evicted. Only clean files are candidates, their
// prefetch entries go, and the store and the working set don't change.
func TestActionEvictHierarchyLeavesStoreUnchanged(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s, _ := m.session(handle)

	media := enumerate(t, m, handle, "root")["media"]
	big := enumerate(t, m, handle, media.ID)["bigasset.bin"]
	contentEnsure(t, m, handle, big.ID, 0, 100)

	if s.prefetch.ResidentCount() == 0 {
		t.Fatal("content.ensure left nothing resident — fixture assumption broken")
	}

	dirty := createFile(t, m, handle, media.ID, "unsaved.txt", "not in any snapshot")
	feedOf(t, m, handle)

	before := enumerate(t, m, handle, media.ID)
	dirtyBefore := s.st.DirtyCount()

	ev := hierarchyEvictable(t, m, handle, media.ID)

	if !containsID(ev.Candidates, big.ID) {
		t.Errorf("clean %s not a candidate: %+v", big.ID, ev)
	}

	if containsID(ev.Candidates, dirty.ID) || !containsID(ev.SkippedDirty, dirty.ID) {
		t.Errorf("dirty %s must be skipped, never a candidate: %+v", dirty.ID, ev)
	}

	call(t, m, map[string]any{"op": "prefetch.evict", "handle": handle,
		"args": map[string]any{"itemIDs": ev.Candidates}})

	if n := s.prefetch.ResidentCount(); n != 0 {
		t.Errorf("prefetch.evict left %d resident entries", n)
	}

	if after := enumerate(t, m, handle, media.ID); !reflect.DeepEqual(after, before) {
		t.Errorf("eviction changed the listing:\n before %+v\n after  %+v", before, after)
	}

	if got := s.st.DirtyCount(); got != dirtyBefore {
		t.Errorf("DirtyCount %d after eviction, want %d", got, dirtyBefore)
	}

	if ch := feedOf(t, m, handle); len(ch.Added) != 0 || len(ch.Removed) != 0 {
		t.Errorf("eviction produced working-set changes: %+v", ch)
	}
}

// PutBack: history.putback.resolve on the pinned domain, .accept on the
// read-write one, whose PutBackReceiver then signals its working set. The
// graft is reported there, once, as item.get and dir.enumerate show it.
func TestActionPutBackReportsGraftToWorkingSet(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	created := createFile(t, m, handle, "root", "putme.txt", "put me back\n")

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	call(t, m, map[string]any{"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID}})
	feedOf(t, m, handle)

	pinned := openPinned(t, m, s.source, snap.Manifest.ID)

	hist, ok := enumerate(t, m, pinned, "root")["putme.txt"]
	if !ok {
		t.Fatal("putme.txt not in the pinned manifest")
	}

	graft := putBack(t, m, pinned, handle, hist.ID)

	got := checkReportedAgree(t, m, handle, feedOf(t, m, handle))

	reported, ok := got[graft.ID]
	if !ok {
		t.Fatalf("graft %s not reported to the read-write domain's working set", graft.ID)
	}

	if reported.Version != hist.Version || reported.Name != "putme.txt" || reported.Parent != "root" {
		t.Errorf("graft reported as %+v; want putme.txt in root at version %q", reported, hist.Version)
	}

	raw, _ := json.Marshal(reported) //nolint:errcheck
	if again := feedOf(t, m, handle); len(again.Added) != 0 {
		t.Errorf("graft %s reported again after delivery: %+v", raw, again)
	}
}
