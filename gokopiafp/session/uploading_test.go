package session

// P2 (followup): a dirty item reports `uploading` while a snapshot push is in
// flight, so Swift maps it to NSFileProviderItem.isUploading (the Finder
// spinner). The real push is near-instant against a filesystem repo, so the
// mapping is unit-tested directly (set the in-flight flag, read the item) and
// the event is asserted against a real debounced snapshot.

import (
	"encoding/json"
	"testing"
	"time"
)

// getItem fetches one item through the op layer and decodes it.
func getItem(t *testing.T, m *Manager, handle uint64, itemID string) Item {
	t.Helper()

	resp := call(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	})

	var out struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		t.Fatalf("decode item.get: %v", err)
	}

	return out.Item
}

func TestUploadingFlagOnDirtyItem(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	// Long debounce so the auto-snapshot never fires and cleans the item out
	// from under the assertions (flushAndClose would snapshot on shutdown).
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	root := enumerate(t, m, handle, "root")
	readme := root["README.txt"].ID

	// clean item: never uploading, always "uploaded" from Swift's view.
	if it := getItem(t, m, handle, readme); it.Dirty || it.Uploading {
		t.Fatalf("clean item dirty=%v uploading=%v; want both false", it.Dirty, it.Uploading)
	}

	// dirty it, but with no push in flight: dirty, not uploading (steady
	// "waiting to upload" badge, no spinner).
	tmp := writeTemp(t, "edited for P2\n")
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme, "contentPath": tmp},
	})

	if it := getItem(t, m, handle, readme); !it.Dirty || it.Uploading {
		t.Fatalf("dirty-but-idle item dirty=%v uploading=%v; want dirty=true uploading=false", it.Dirty, it.Uploading)
	}

	// simulate a push in flight: the same dirty item now spins.
	s.uploading.Store(true)
	if it := getItem(t, m, handle, readme); !it.Uploading {
		t.Error("dirty item during push: uploading=false; want true (spinner)")
	}

	// push done: back to steady waiting badge.
	s.uploading.Store(false)
	if it := getItem(t, m, handle, readme); it.Uploading {
		t.Error("dirty item after push: uploading=true; want false")
	}
}

func TestSnapshotStartedEmitted(t *testing.T) {
	m := NewManager()

	events := make(chan string, 16)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	_ = retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	tmp := writeTemp(t, "edited for P2 event\n")
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	// the debounced push must announce itself (spinner on) then complete
	// (spinner off, badge clears).
	if !waitForEvent(t, events, `"kind":"snapshot.started"`, 3*time.Second) {
		t.Error("no snapshot.started event")
	}
	if !waitForEvent(t, events, `"kind":"snapshot.completed"`, 3*time.Second) {
		t.Error("no snapshot.completed event")
	}
}
