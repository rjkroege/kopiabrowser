package session

// prompts/147 (120 sub-prompt L, invariant I5): across a cold start the next
// answer must agree with the last answer before it: same item, same
// version, anchor not behind. Each test records item.get for a set of
// quiescent items and workingset.anchor, ends the session the way that
// lifecycle event does, reopens the same stateDir through repo.open, and
// diffs.
//
// Writer sessions (r/w, in KopiaWriter): a Provider restart (the session is
// adopted) and a writer restart (repo.close, then a fresh Manager, as after
// SIGTERM or a redeploy). In-appex sessions (r/o): invalidate (repo.close)
// and a crash (the process dies with the session open).
//
// Items dirty at the close are left out on purpose: the close-time flush
// commits them, which is the documented gap in feed_loss_test.go
// (TestFeedLossCloseFlushCommitIsNeverReported), not a cold-start diff.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"
)

// openSourceAt is repo.open of stateDir for source, returning the reply's
// handle and capsResync.
func openSourceAt(t *testing.T, m *Manager, stateDir, source string, readOnly bool) (uint64, bool) {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": source, "stateDir": stateDir, "readOnly": readOnly,
		},
	})

	var out struct {
		Handle     uint64 `json:"handle"`
		CapsResync bool   `json:"capsResync"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Handle, out.CapsResync
}

// fpView is what fileproviderd was last told about ids (item.get, as JSON)
// plus the working-set anchor.
type fpView struct {
	items  map[string]string
	anchor int
}

func viewOf(t *testing.T, m *Manager, h uint64, ids []string) fpView {
	t.Helper()

	v := fpView{items: map[string]string{}}

	for _, id := range ids {
		b, err := json.Marshal(itemGet(t, m, h, id))
		if err != nil {
			t.Fatal(err)
		}

		v.items[id] = string(b)
	}

	var a struct {
		Anchor string `json:"anchor"`
	}
	if err := json.Unmarshal(call(t, m, map[string]any{"op": "workingset.anchor", "handle": h}), &a); err != nil {
		t.Fatal(err)
	}

	n, err := strconv.Atoi(a.Anchor)
	if err != nil {
		t.Fatalf("anchor %q isn't a generation: %v", a.Anchor, err)
	}

	v.anchor = n

	return v
}

func diffViews(t *testing.T, what string, before, after fpView) {
	t.Helper()

	for id, b := range before.items {
		if a := after.items[id]; a != b {
			t.Errorf("%s: item %s changed across the cold start:\n before %s\n after  %s", what, id, b, a)
		}
	}

	if after.anchor < before.anchor {
		t.Errorf("%s: anchor went backwards across the cold start: %d → %d", what, before.anchor, after.anchor)
	}
}

// quiescentIDs enumerates root and returns root plus its children's IDs.
func quiescentIDs(t *testing.T, m *Manager, h uint64) []string {
	t.Helper()

	ids := []string{"root"}
	for _, it := range enumerate(t, m, h, "root") {
		ids = append(ids, it.ID)
	}

	return ids
}

func TestColdStartWriterSessionAnswersAgree(t *testing.T) {
	dir := t.TempDir()

	// Setup: a private source seeded from the fixture, so commits never touch
	// the shared fixture source.
	m0 := NewManager()
	h0 := openAt(t, m0, dir, false)
	s0 := retargetSession(t, m0, h0)
	s0.deb = newDebouncer(time.Hour, time.Hour, s0.doSnapshot)
	source := s0.source

	if _, err := s0.repo.CreateSnapshot(contextForTest(), s0.st, source, "seed", s0.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	committed := createFile(t, m0, h0, "root", "committed.txt", "c").ID
	s0.doSnapshot("manual")

	ids := append(quiescentIDs(t, m0, h0), committed)

	// Deliver what's pending, so the view is quiescent.
	call(t, m0, map[string]any{"op": "workingset.changes", "handle": h0})
	closeGracefully(t, m0, h0)

	m := NewManager()
	t.Cleanup(m.Close)

	h, _ := openSourceAt(t, m, dir, source, false)
	call(t, m, map[string]any{"op": "workingset.changes", "handle": h})
	before := viewOf(t, m, h, ids)

	// Provider restart: the writer keeps the session; repo.open adopts it.
	ha, _ := openSourceAt(t, m, dir, source, false)
	if ha != h {
		t.Fatalf("setup: repo.open didn't adopt (handle %d, want %d)", ha, h)
	}

	diffViews(t, "adopt", before, viewOf(t, m, ha, ids))

	// Writer restart: SIGTERM closes every session; the new process opens
	// the stateDir fresh.
	m.Close()

	m2 := NewManager()
	t.Cleanup(m2.Close)

	h2, resync := openSourceAt(t, m2, dir, source, false)
	if resync {
		t.Error("writer restart: capsResync set with no mode change")
	}

	diffViews(t, "writer restart", before, viewOf(t, m2, h2, ids))
}

func TestColdStartInAppexReadOnlySessionAnswersAgree(t *testing.T) {
	for _, crashIt := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%v", crashIt), func(t *testing.T) {
			dir := t.TempDir()

			m := NewManager()
			h, _ := openSourceAt(t, m, dir, testSource, true)
			ids := quiescentIDs(t, m, h)
			call(t, m, map[string]any{"op": "workingset.changes", "handle": h})
			before := viewOf(t, m, h, ids)

			if crashIt {
				// The appex dies with the session open: file locks go,
				// Session.close never runs.
				m.mu.Lock()
				s := m.sessions[h]
				delete(m.sessions, h)
				m.mu.Unlock()

				s.st.Close()       //nolint:errcheck
				s.prefetch.Close() //nolint:errcheck
			} else {
				closeGracefully(t, m, h) // Extension.invalidate()
			}

			m2 := NewManager()
			t.Cleanup(m2.Close)

			h2, resync := openSourceAt(t, m2, dir, testSource, true)
			if resync {
				t.Error("capsResync set with no mode change")
			}

			diffViews(t, "in-appex r/o", before, viewOf(t, m2, h2, ids))
		})
	}
}
