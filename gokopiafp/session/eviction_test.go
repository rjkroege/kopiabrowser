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
