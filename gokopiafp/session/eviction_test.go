package session

// Data-safety invariant (followup P0/P2): a file with local edits that are not
// yet captured in a kopia snapshot must be reported as dirty at the item.get
// boundary. Swift maps dirty -> NSFileProviderItem.isUploaded == false, which is
// what the OS reads to EXCLUDE the item from eviction (NSFileProviderItem.h:502:
// "uploaded is used to inform whether the item may be evicted ... you must set
// the uploaded flag to false, in order for the item to be excluded from
// eviction"). If a dirty file were ever reported clean, Remove Download / OS
// purge would discard the only copy of the un-snapshotted edits. This test pins
// the Go half of that chain; the Swift dirty->isUploaded mapping is pinned by
// KopiaExtensionTests/EvictionSafetyTests.swift.

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestUnsnapshottedFileReportedDirty covers the full lifecycle: a locally
// created file is dirty (=> not evictable) until a snapshot captures it, then
// clean (=> evictable).
func TestUnsnapshottedFileReportedDirty(t *testing.T) {
	m := NewManager()

	events := make(chan string, 16)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	_ = retargetSession(t, m, handle) // throwaway source so the fixture stays pristine

	root := enumerate(t, m, handle, "root")

	// Create a brand-new file that has never been in any snapshot.
	tmp := writeTemp(t, "created locally, not yet snapshotted\n")
	resp := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": root["README.txt"].Parent, // = "root"
			"name":     "brand-new.txt",
			"type":     "f",
			"contentPath": tmp,
		},
	})

	var created struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(resp, &created); err != nil {
		t.Fatalf("decode item.create: %v", err)
	}
	newID := created.Item.ID

	// Un-snapshotted => dirty => Swift will report isUploaded=false => the OS
	// refuses to evict it. This is the data-safety assertion.
	if it := getItem(t, m, handle, newID); !it.Dirty {
		t.Fatalf("freshly created, un-snapshotted file reported clean (dirty=false) — it would be evictable and its only copy could be purged")
	}

	// After a snapshot captures it, it becomes clean => safely evictable.
	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}
	waitForEvent(t, events, `"kind":"snapshot.completed"`, 3*time.Second)

	if it := getItem(t, m, handle, newID); it.Dirty {
		t.Errorf("file still reported dirty after a snapshot captured it; it would stay non-evictable forever")
	}
}

// TestFreshGraftIsSafeToEvictBeforeItsOwnSnapshot is prompts/069's dedicated
// eviction-safety check for put-back grafts (that issue's task list left this
// as an open decision; the Findings section already worked out the answer).
// Unlike TestUnsnapshottedFileReportedDirty above, a freshly grafted item
// correctly stays Dirty==false — so Finder's isUploaded maps to true and the
// OS may evict it — even though prompts/069's fix now tracks it
// Modified()==true because its PLACEMENT hasn't yet been captured by this
// domain's own next snapshot. That is not a regression of the
// eviction-safety invariant: the CONTENT the invariant protects is already a
// durable repository object (rec.Base's ObjectID) before the graft ever
// happens, so eviction can only discard a local materialized copy that
// content.ensure/fetchContents can re-fetch by reference at any time — there
// is no un-snapshotted byte anywhere that only this domain's store holds.
// This test proves that second half directly: content.ensure succeeds and
// returns byte-correct data for a graft that has never been through this
// domain's own CreateSnapshot.
func TestFreshGraftIsSafeToEvictBeforeItsOwnSnapshot(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // no automatic snapshot

	const content = "put me back and evict me\n"

	tmp := writeTemp(t, content)
	created := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "evictme.txt", "type": "f", "contentPath": tmp},
	}))

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Remove the live copy so the graft lands with no clashing live item.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID},
	})

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)

	histFile, ok := enumerate(t, m, pinnedHandle, "root")["evictme.txt"]
	if !ok {
		t.Fatal("evictme.txt not found in the pinned manifest")
	}

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

	// The eviction-relevant flag: still clean, so Finder may evict it.
	if it := getItem(t, m, handle, graft.ID); it.Dirty {
		t.Errorf("freshly grafted item reported dirty=true; want false (it is content-clean, not locally edited)")
	}

	// Confirm there is really nothing at risk: no local delta content backs
	// this record at all — everything comes from the repository.
	if rec, _ := s.st.Get(graft.ID); rec.ContentFile != "" {
		t.Fatalf("grafted record unexpectedly carries local delta content: %+v", rec)
	}

	// Prove reification (what a re-materialize-after-eviction would do) works
	// with no snapshot of THIS domain ever having captured the placement.
	out := contentEnsure(t, m, handle, graft.ID, 0, int64(len(content)))

	cached, err := os.Open(out.CachePath)
	if err != nil {
		t.Fatalf("opening content.ensure cache file: %v", err)
	}
	defer cached.Close() //nolint:errcheck

	buf := make([]byte, len(content))
	if _, err := cached.ReadAt(buf, 0); err != nil {
		t.Fatalf("reading cache file: %v", err)
	}

	if string(buf) != content {
		t.Errorf("content.ensure content = %q, want %q", buf, content)
	}
}

// forceSnapshot triggers an immediate snapshot via the op layer and returns the
// new manifest ID (empty on failure).
func forceSnapshot(t *testing.T, m *Manager, handle uint64) string {
	t.Helper()

	resp := call(t, m, map[string]any{
		"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "test"},
	})

	var out struct {
		Manifest struct {
			ID string `json:"id"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		t.Fatalf("decode snapshot.create: %v", err)
	}

	return out.Manifest.ID
}
