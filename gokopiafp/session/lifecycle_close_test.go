package session

// prompts/156 and 160 (164 decisions 1 and 3): a writer session outlives its
// Provider, and when a session does close, the working-set changes it still
// owes fileproviderd survive into the next open.
//
// - Provider invalidate sends repo.detach, not repo.close: the session stays
//   open and the next repo.open adopts it.
// - The writer closes a session on domain removal (repo.closeDomain), on a
//   reconfigured open (adopt_test.go), on exit (Manager.Close), and after
//   idleCloseAfter with no Provider attached and no edit left to commit
//   (reapIdle).
// - Session.close persists the pending updated/removed sets; the next open
//   reloads them and its reply carries pendingChanges.

import (
	"encoding/json"
	"os"
	"sort"
	"testing"
	"time"
)

func needFixture(t *testing.T) {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}
}

type openReply struct {
	Handle         uint64 `json:"handle"`
	PendingChanges bool   `json:"pendingChanges"`
}

func openReplyAt(t *testing.T, m *Manager, stateDir string, readOnly bool) openReply {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": testSource, "stateDir": stateDir, "readOnly": readOnly,
		},
	})

	var out openReply
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

func sortedIDs(items []Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}

	sort.Strings(out)

	return out
}

// 160 acceptance: mark changes, close, reopen with a fresh Manager (a writer
// restart). The open reply carries pendingChanges, and the first
// workingset.changes returns exactly the marked IDs. Removed beats updated.
// Both a r/w (writer-hosted) and a r/o (in-appex) session.
func TestPendingChangesSurviveCloseAndReopen(t *testing.T) {
	needFixture(t)

	for _, readOnly := range []bool{false, true} {
		name := "rw"
		if readOnly {
			name = "ro"
		}

		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			m1 := NewManager()
			h := openReplyAt(t, m1, dir, readOnly).Handle
			kids := enumerate(t, m1, h, "root")

			s, _ := m1.session(h)
			upd := []string{kids["README.txt"].ID, kids["docs"].ID}
			del := []string{kids["empty.txt"].ID}

			s.markItemsChanged(upd...)
			s.markItemsChanged(del...) // removed beats updated
			s.markItemsRemoved(del...)

			call(t, m1, map[string]any{"op": "repo.close", "handle": h})
			m1.Close()

			m2 := NewManager()
			t.Cleanup(m2.Close)

			r := openReplyAt(t, m2, dir, readOnly)
			if !r.PendingChanges {
				t.Fatal("open reply lacks pendingChanges after a close with pending changes")
			}

			s2, _ := m2.session(r.Handle)
			ch := feed(t, s2)

			sort.Strings(upd)

			if got := sortedIDs(ch.Added); !equalStrings(got, upd) {
				t.Errorf("first feed after reopen added %v, want %v", got, upd)
			}

			if !equalStrings(ch.Removed, del) {
				t.Errorf("first feed after reopen removed %v, want %v", ch.Removed, del)
			}

			// Delivered once: the key is consumed at open.
			if again := feed(t, s2); len(again.Added) != 0 || len(again.Removed) != 0 {
				t.Errorf("second feed repeated changes: %+v", again)
			}

			if v := s2.st.GetMeta(metaPendingWorkingSet); v != "" {
				t.Errorf("pending key still set after the reopen: %q", v)
			}
		})
	}
}

// Nothing pending: the reply says so, and the store gets no key.
func TestNoPendingChangesOnCleanReopen(t *testing.T) {
	needFixture(t)

	dir := t.TempDir()

	m1 := NewManager()
	h := openReplyAt(t, m1, dir, true).Handle
	call(t, m1, map[string]any{"op": "repo.close", "handle": h})
	m1.Close()

	m2 := NewManager()
	t.Cleanup(m2.Close)

	if r := openReplyAt(t, m2, dir, true); r.PendingChanges {
		t.Error("pendingChanges set although nothing was pending at the close")
	}
}

// 156: repo.detach (what invalidate sends for a writer session) leaves the
// session open, and the next repo.open adopts it and re-attaches it, so the
// idle close no longer applies.
func TestRepoDetachKeepsSessionAndAdoptReattaches(t *testing.T) {
	needFixture(t)

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openReplyAt(t, m, dir, true).Handle

	call(t, m, map[string]any{"op": "repo.detach", "handle": h})

	if _, ok := m.session(h); !ok {
		t.Fatal("repo.detach closed the session")
	}

	if again := openReplyAt(t, m, dir, true).Handle; again != h {
		t.Fatalf("open after detach got handle %d, want the adopted %d", again, h)
	}

	if closed := m.reapIdle(time.Now().Add(2 * idleCloseAfter)); len(closed) != 0 {
		t.Errorf("idle close took re-attached session(s) %v", closed)
	}
}

// 156: domain removal closes the session by its stateDir, flushing it
// before the app deletes the state directory.
func TestRepoCloseDomainClosesByStateDir(t *testing.T) {
	needFixture(t)

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openReplyAt(t, m, dir, true).Handle

	var out struct {
		Closed bool   `json:"closed"`
		Handle uint64 `json:"handle"`
	}

	res := call(t, m, map[string]any{"op": "repo.closeDomain", "args": map[string]any{"stateDir": dir}})
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if !out.Closed || out.Handle != h {
		t.Fatalf("repo.closeDomain = %+v, want closed handle %d", out, h)
	}

	if _, ok := m.session(h); ok {
		t.Fatal("session still registered after repo.closeDomain")
	}

	res = call(t, m, map[string]any{"op": "repo.closeDomain", "args": map[string]any{"stateDir": dir}})
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if out.Closed {
		t.Error("second repo.closeDomain reported a close")
	}
}

// 156: the writer closes a session with no Provider attached and no edit
// left to commit once idleCloseAfter has passed since the detach, not
// before. Its pending working-set changes go to the store (160).
func TestIdleCloseDetachedSession(t *testing.T) {
	needFixture(t)

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openReplyAt(t, m, dir, false).Handle
	s := quietSession(t, m, h)

	id := enumerate(t, m, h, "root")["README.txt"].ID
	s.markItemsChanged(id) // a clean transition the feed still owes

	call(t, m, map[string]any{"op": "repo.detach", "handle": h})

	t0 := time.Now()

	if closed := m.reapIdle(t0.Add(idleCloseAfter - time.Minute)); len(closed) != 0 {
		t.Fatalf("closed %v before idleCloseAfter", closed)
	}

	if closed := m.reapIdle(t0.Add(idleCloseAfter + time.Minute)); len(closed) != 1 || closed[0] != h {
		t.Fatalf("idle close = %v, want [%d]", closed, h)
	}

	if _, ok := m.session(h); ok {
		t.Fatal("idle-closed session still registered")
	}

	r := openReplyAt(t, m, dir, false)
	if !r.PendingChanges {
		t.Error("reopen after the idle close lacks pendingChanges")
	}

	s2, _ := m.session(r.Handle)
	if gap := missing([]string{id}, delivered(feed(t, s2))); len(gap) != 0 {
		t.Fatalf("idle close lost the pending change of %v", gap)
	}
}

// quietSession points a fixture session at a throwaway source (in case
// anything commits) with a debounce that never fires during the test.
func quietSession(t *testing.T, m *Manager, h uint64) *Session {
	t.Helper()

	s := retargetSession(t, m, h)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	return s
}

// An attached session is never idle-closed.
func TestIdleCloseKeepsAttachedSession(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, _ := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	if closed := m.reapIdle(time.Now().Add(10 * idleCloseAfter)); len(closed) != 0 {
		t.Fatalf("closed attached session(s) %v", closed)
	}

	if _, ok := m.session(h); !ok {
		t.Fatal("attached session gone")
	}
}

// A detached session with an uncommitted edit stays open until nothing is
// left to commit (normally the debounce commits it within its cap; here
// the local-only file is deleted, which leaves nothing dirty).
func TestIdleCloseWaitsForUncommittedEdits(t *testing.T) {
	needFixture(t)

	m := NewManager()
	t.Cleanup(m.Close)

	h := openReplyAt(t, m, t.TempDir(), false).Handle
	s := quietSession(t, m, h)

	id := createFile(t, m, h, "root", "dirty.txt", "x").ID

	call(t, m, map[string]any{"op": "repo.detach", "handle": h})

	late := time.Now().Add(2 * idleCloseAfter)

	if closed := m.reapIdle(late); len(closed) != 0 {
		t.Fatalf("closed %v with an uncommitted edit", closed)
	}

	call(t, m, map[string]any{"op": "item.delete", "handle": h, "args": map[string]any{"itemID": id}})

	if n := s.st.DirtyCount(); n != 0 {
		t.Fatalf("setup: %d dirty after deleting the local-only file", n)
	}

	if closed := m.reapIdle(late); len(closed) != 1 || closed[0] != h {
		t.Fatalf("idle close with nothing to commit = %v, want [%d]", closed, h)
	}
}
