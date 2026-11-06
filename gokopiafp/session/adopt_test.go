package session

// prompts/124 writer: one process hosts every domain's session, and a
// domain's Provider can restart while the session stays open. A second
// repo.open of the same stateDir with the same configuration must adopt the
// open session (opening store.bbolt twice would block), and a different
// configuration must replace it. Events carry the session's handle so the
// writer can route them.

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
)

func openAt(t *testing.T, m *Manager, stateDir string, readOnly bool) uint64 {
	t.Helper()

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

	var out struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Handle
}

func TestRepoOpenAdoptsOpenSessionForSameStateDir(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()

	h1 := openAt(t, m, dir, true)
	h2 := openAt(t, m, dir, true)

	if h1 != h2 {
		t.Fatalf("second open of the same stateDir got handle %d, want the open session's %d", h2, h1)
	}

	h3 := openAt(t, m, dir, false) // changed configuration
	if h3 == h1 {
		t.Fatalf("open with a different configuration reused handle %d", h1)
	}

	if _, ok := m.session(h1); ok {
		t.Errorf("old session %d still registered after a reconfigured open", h1)
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": h3})

	if h4 := openAt(t, m, dir, false); h4 == h3 {
		t.Errorf("open after close reused closed handle %d", h3)
	}
}

func TestSessionEventsCarryHandle(t *testing.T) {
	m := NewManager()
	t.Cleanup(m.Close)

	var (
		mu     sync.Mutex
		events []map[string]any
	)

	m.SetEventSink(func(e string) {
		var ev map[string]any
		if json.Unmarshal([]byte(e), &ev) == nil {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
	})

	h := openSession(t, m, true)

	s, ok := m.session(h)
	if !ok {
		t.Fatal("no session")
	}

	s.emit("test.event", map[string]any{"x": 1})

	mu.Lock()
	defer mu.Unlock()

	if len(events) == 0 {
		t.Fatal("no event")
	}

	last := events[len(events)-1]
	if got, _ := last["handle"].(float64); uint64(got) != h || last["kind"] != "test.event" {
		t.Errorf("event = %v, want kind test.event handle %d", last, h)
	}
}
