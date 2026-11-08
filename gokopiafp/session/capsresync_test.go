package session

// prompts/135: when a subdomain opens in the other mode (r/w configured, r/o
// because the KopiaWriter is off, or back), the working-set feed must
// re-report every registered item, so fileproviderd replaces the cached
// capabilities of the old mode.

import (
	"encoding/json"
	"os"
	"testing"
)

type openResult struct {
	Handle     uint64 `json:"handle"`
	ReadOnly   bool   `json:"readOnly"`
	CapsResync bool   `json:"capsResync"`
}

func openMode(t *testing.T, m *Manager, stateDir string, readOnly bool) openResult {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig,
			"password":   testPassword,
			"source":     testSource,
			"stateDir":   stateDir,
			"readOnly":   readOnly,
		},
	})

	var out openResult
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// drainResync calls the working-set feed until More is false and returns
// every item ID it reported, and how many calls that took.
func drainResync(t *testing.T, m *Manager, handle uint64) (map[string]bool, int) {
	t.Helper()

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	got := map[string]bool{}

	for calls := 1; ; calls++ {
		if calls > 1000 {
			t.Fatal("feed never finishes")
		}

		ch, err := s.workingSetChanges(contextForTest())
		if err != nil {
			t.Fatal(err)
		}

		for _, it := range ch.Added {
			got[it.ID] = true
		}

		if !ch.More {
			return got, calls
		}
	}
}

func registeredIDs(t *testing.T, m *Manager, handle uint64) map[string]bool {
	t.Helper()

	s, _ := m.session(handle)
	out := map[string]bool{}

	for _, id := range s.st.ItemIDsAfter("", 1<<30) {
		if rec, ok := s.st.Get(id); ok && !rec.Tombstone {
			out[id] = true
		}
	}

	return out
}

func TestCapsResyncAfterModeChange(t *testing.T) {
	old := capsResyncBatch
	capsResyncBatch = 2
	t.Cleanup(func() { capsResyncBatch = old })

	stateDir := t.TempDir()

	// First open, r/w: nothing was reported yet, so nothing to correct.
	m1 := NewManager()
	o := openMode(t, m1, stateDir, false)
	if o.CapsResync {
		t.Fatalf("fresh store: capsResync=true, want false")
	}

	call(t, m1, map[string]any{"op": "dir.enumerate", "handle": o.Handle, "args": map[string]any{"itemID": "root"}})

	want := registeredIDs(t, m1, o.Handle)
	if len(want) < 3 {
		t.Fatalf("test source too small to page: %d items", len(want))
	}

	if got, _ := drainResync(t, m1, o.Handle); len(got) != 0 {
		t.Fatalf("r/w open of a r/w store re-reported %d items, want 0", len(got))
	}

	call(t, m1, map[string]any{"op": "repo.close", "handle": o.Handle})

	// Writer off: the same subdomain opens r/o.
	m2 := NewManager()
	o = openMode(t, m2, stateDir, true)
	if !o.CapsResync || !o.ReadOnly {
		t.Fatalf("r/o open of a r/w store: %+v, want readOnly and capsResync", o)
	}

	got, calls := drainResync(t, m2, o.Handle)
	if calls < 2 {
		t.Errorf("resync took %d feed calls with batch 2; want it paged", calls)
	}

	for id := range want {
		if !got[id] {
			t.Errorf("item %q not re-reported after the mode change", id)
		}
	}

	if again, _ := drainResync(t, m2, o.Handle); len(again) != 0 {
		t.Errorf("finished resync re-reported %d items again", len(again))
	}

	call(t, m2, map[string]any{"op": "repo.close", "handle": o.Handle})

	// Same mode again: nothing to do.
	m3 := NewManager()
	if o = openMode(t, m3, stateDir, true); o.CapsResync {
		t.Fatalf("r/o reopen of a r/o store: capsResync=true")
	}

	call(t, m3, map[string]any{"op": "repo.close", "handle": o.Handle})

	// Writer back: r/w again re-reports everything.
	m4 := NewManager()
	if o = openMode(t, m4, stateDir, false); !o.CapsResync {
		t.Fatalf("r/w open of a r/o store: capsResync=false")
	}

	got, _ = drainResync(t, m4, o.Handle)
	for id := range want {
		if !got[id] {
			t.Errorf("item %q not re-reported after switching back to r/w", id)
		}
	}

	call(t, m4, map[string]any{"op": "repo.close", "handle": o.Handle})
}

// A walk cut short (Provider recycled) resumes from its cursor; a walk cut
// short by another mode change starts over in the new mode.
func TestCapsResyncInterruptedWalk(t *testing.T) {
	old := capsResyncBatch
	capsResyncBatch = 1
	t.Cleanup(func() { capsResyncBatch = old })

	stateDir := t.TempDir()

	m1 := NewManager()
	o := openMode(t, m1, stateDir, false)
	call(t, m1, map[string]any{"op": "dir.enumerate", "handle": o.Handle, "args": map[string]any{"itemID": "root"}})
	want := registeredIDs(t, m1, o.Handle)
	call(t, m1, map[string]any{"op": "repo.close", "handle": o.Handle})

	// r/o: one batch, then the Provider goes away.
	m2 := NewManager()
	o = openMode(t, m2, stateDir, true)
	s2, _ := m2.session(o.Handle)

	ch, err := s2.workingSetChanges(contextForTest())
	if err != nil || !ch.More {
		t.Fatalf("first batch: more=%v err=%v", ch.More, err)
	}

	call(t, m2, map[string]any{"op": "repo.close", "handle": o.Handle})

	// Back to r/w before the walk finished: still pending (some items went
	// out r/o), and the walk covers everything again.
	m3 := NewManager()
	if o = openMode(t, m3, stateDir, false); !o.CapsResync {
		t.Fatalf("interrupted walk, mode flipped back: capsResync=false")
	}

	got, _ := drainResync(t, m3, o.Handle)
	for id := range want {
		if !got[id] {
			t.Errorf("item %q not re-reported after the interrupted walk", id)
		}
	}

	call(t, m3, map[string]any{"op": "repo.close", "handle": o.Handle})
}

// A store from before 135 has no recorded mode; it counts as r/w, so a r/o
// open re-reports.
func TestCapsResyncLegacyStore(t *testing.T) {
	stateDir := t.TempDir()

	m1 := NewManager()
	o := openMode(t, m1, stateDir, false)
	s1, _ := m1.session(o.Handle)
	s1.st.SetMeta(metaCapsMode, "")
	call(t, m1, map[string]any{"op": "repo.close", "handle": o.Handle})

	m2 := NewManager()
	if o = openMode(t, m2, stateDir, true); !o.CapsResync {
		t.Fatalf("legacy store opened r/o: capsResync=false")
	}

	call(t, m2, map[string]any{"op": "repo.close", "handle": o.Handle})
}

// drainResyncOp is drainResync through the workingset.changes op, with args
// (nil: none). It returns the re-reported IDs and how many calls it took.
func drainResyncOp(t *testing.T, m *Manager, handle uint64, args map[string]any) (map[string]bool, int) {
	t.Helper()

	got := map[string]bool{}

	for calls := 1; ; calls++ {
		if calls > 1000 {
			t.Fatal("feed never finishes")
		}

		req := map[string]any{"op": "workingset.changes", "handle": handle}
		if args != nil {
			req["args"] = args
		}

		var ch WorkingSetChanges
		if err := json.Unmarshal(call(t, m, req), &ch); err != nil {
			t.Fatal(err)
		}

		if bs, _ := args["batchSize"].(int); bs > 0 && len(ch.Added) > bs {
			t.Fatalf("one feed reported %d items, batchSize %d", len(ch.Added), bs)
		}

		for _, it := range ch.Added {
			got[it.ID] = true
		}

		if !ch.More {
			return got, calls
		}
	}
}

// The re-report batch follows workingset.changes' batchSize (the change
// observer's suggestedBatchSize); without it, capsResyncBatch.
func TestCapsResyncBatchSizeArg(t *testing.T) {
	old := capsResyncBatch
	capsResyncBatch = 1 << 20 // the fallback: everything in one feed
	t.Cleanup(func() { capsResyncBatch = old })

	stateDir := t.TempDir()

	m := NewManager()
	o := openMode(t, m, stateDir, false)
	call(t, m, map[string]any{"op": "dir.enumerate", "handle": o.Handle, "args": map[string]any{"itemID": "root"}})
	want := registeredIDs(t, m, o.Handle)
	call(t, m, map[string]any{"op": "repo.close", "handle": o.Handle})

	if len(want) < 3 {
		t.Fatalf("test source too small to page: %d items", len(want))
	}

	// batchSize 2: paged, at most 2 per feed, everything covered.
	o = openMode(t, m, stateDir, true)
	got, calls := drainResyncOp(t, m, o.Handle, map[string]any{"batchSize": 2})
	if minCalls := (len(want) + 1) / 2; calls < minCalls {
		t.Errorf("batchSize 2, %d items: %d feed calls, want at least %d", len(want), calls, minCalls)
	}

	for id := range want {
		if !got[id] {
			t.Errorf("batchSize 2: item %q not re-reported", id)
		}
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": o.Handle})

	// No args (an older Provider): the fallback batch, one feed.
	o = openMode(t, m, stateDir, false)
	if !o.CapsResync {
		t.Fatal("r/w open of a r/o store: capsResync=false")
	}

	got, calls = drainResyncOp(t, m, o.Handle, nil)
	if calls != 1 || len(got) < len(want) {
		t.Errorf("no batchSize: %d calls, %d items; want 1 call, %d items", calls, len(got), len(want))
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": o.Handle})

	// batchSize 0 also means the fallback.
	o = openMode(t, m, stateDir, true)
	if _, calls = drainResyncOp(t, m, o.Handle, map[string]any{"batchSize": 0}); calls != 1 {
		t.Errorf("batchSize 0: %d calls, want 1 (fallback batch)", calls)
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": o.Handle})
}
