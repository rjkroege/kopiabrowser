package session

// prompts/147 (120 sub-prompt E, invariant I5): every change the session
// marks for the working-set feed must reach fileproviderd exactly once. The
// pending sets (itemUpd, itemDel) live only in the Session's memory and are
// cleared when workingset.changes reads them, so each TestFeedLoss test below
// names one window where a marked change is never delivered. Each asserts
// the gap as it is today (marked ≠ delivered) and logs the lost IDs. A
// persisted change journal (147 Findings, decision proposal) would flip each
// assertion to marked == delivered.
//
// The tests run on the in-memory fakeRepo, with the session's store in a
// fixed directory so it can be closed and reopened the way a stateDir is
// across a KopiaWriter restart or an appex cold start.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// seedFake returns a fakeRepo whose source has one empty-root snapshot.
func seedFake(t *testing.T) (*fakeRepo, string) {
	t.Helper()

	fake := newFakeRepo()
	source := "test@kopiabrowser:/fake/" + t.Name()

	rootOID := mintOID('d', nil)
	fake.dirs[rootOID.String()] = nil
	fake.seq++
	fake.snaps = append(fake.snaps, gokopiafp.ManifestInfo{
		ID: fmt.Sprintf("s%03d", fake.seq), Source: source,
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", rootOID),
	})

	return fake, source
}

// fakeSessionAt opens a session on fake over the store in dir, hydrating it
// only on the first open: repo.open of an existing stateDir. A cleanup
// closes it if the test didn't.
func fakeSessionAt(t *testing.T, m *Manager, fake *fakeRepo, source, dir string, readOnly bool) (uint64, *Session) {
	t.Helper()

	rec := stats.New()

	st, err := store.Open(dir, rec)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := st.Get(store.RootID); !ok {
		latest, lerr := fake.LatestSnapshot(context.Background(), source)
		if lerr != nil {
			t.Fatalf("no snapshot to hydrate from: %v", lerr)
		}

		if herr := st.Hydrate(latest.RootEntry, "", latest.ID, latest.StartTime); herr != nil {
			t.Fatal(herr)
		}
	}

	s := &Session{repo: fake, st: st, rec: rec, source: source, readOnly: readOnly}
	s.emit = m.emit
	s.snapCtx, s.snapCancel = context.WithCancel(context.Background())
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	m.mu.Lock()
	m.next++
	h := m.next
	m.sessions[h] = s
	m.mu.Unlock()

	t.Cleanup(func() {
		if _, ok := m.session(h); ok {
			m.opRepoClose(context.Background(), h)
		}
	})

	return h, s
}

// closeGracefully is repo.close: what Extension.invalidate() sends, and what
// KopiaWriter's SIGTERM handler sends for every open session.
func closeGracefully(t *testing.T, m *Manager, h uint64) {
	t.Helper()

	call(t, m, map[string]any{"op": "repo.close", "handle": h})
}

// crash ends a session the way a killed process does: what bbolt has stays,
// memory is gone, Session.close never runs. The store is flushed first (the
// drain normally catches up within milliseconds), so the test isolates the
// loss of the in-memory sets from the loss of undrained store writes.
func crash(t *testing.T, m *Manager, h uint64) {
	t.Helper()

	m.mu.Lock()
	s := m.sessions[h]
	delete(m.sessions, h)
	m.mu.Unlock()

	s.st.Flush()

	if err := s.st.CloseAbruptlyForTesting(); err != nil {
		t.Fatal(err)
	}
}

func feed(t *testing.T, s *Session) WorkingSetChanges {
	t.Helper()

	ch, err := s.workingSetChanges(contextForTest())
	if err != nil {
		t.Fatal(err)
	}

	return ch
}

// delivered is the set of IDs a feed reply carries, added or removed.
func delivered(chs ...WorkingSetChanges) map[string]bool {
	out := map[string]bool{}

	for _, ch := range chs {
		for _, it := range ch.Added {
			out[it.ID] = true
		}

		for _, id := range ch.Removed {
			out[id] = true
		}
	}

	return out
}

// missing is marked minus got.
func missing(marked []string, got map[string]bool) []string {
	var out []string

	for _, id := range marked {
		if !got[id] {
			out = append(out, id)
		}
	}

	return out
}

// Window 1: KopiaWriter restart or redeploy, and Extension.invalidate().
// Both end in repo.close (main.swift's SIGTERM handler closes every session;
// invalidate closes the Provider's own, in the writer too). A commit's clean
// transition marked before the close is gone after the reopen: fileproviderd
// keeps the "waiting to upload" state it was last told.
func TestFeedLossRepoCloseDropsMarkedCleanTransition(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)
	dir := t.TempDir()

	h, s := fakeSessionAt(t, m, fake, source, dir, false)
	id := createFile(t, m, h, "root", "a.txt", "a").ID

	s.doSnapshot("manual") // marks id: dirty → clean
	marked := []string{id}

	closeGracefully(t, m, h)

	_, s2 := fakeSessionAt(t, m, fake, source, dir, false)
	got := delivered(feed(t, s2))

	if rec, _ := s2.st.Get(id); rec.Dirty {
		t.Fatalf("setup: %s still dirty after the commit", id)
	}

	gap := missing(marked, got)
	if len(gap) == 0 {
		t.Fatal("the clean transition survived repo.close; the gap is closed, flip this test to marked == delivered")
	}

	t.Logf("lost across repo.close: %v (fileproviderd keeps isUploaded=false)", gap)
}

// Window 1b: the close-time flush. Session.close commits pending edits
// (flushAndClose), which marks their clean transition, and then the session
// is gone. No reply can ever carry it.
func TestFeedLossCloseFlushCommitIsNeverReported(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)
	dir := t.TempDir()

	h, _ := fakeSessionAt(t, m, fake, source, dir, false)
	id := createFile(t, m, h, "root", "b.txt", "b").ID // the create reply said dirty

	closeGracefully(t, m, h) // flushAndClose commits b.txt

	_, s2 := fakeSessionAt(t, m, fake, source, dir, false)

	if rec, _ := s2.st.Get(id); rec.Dirty {
		t.Fatalf("setup: the close-time flush didn't commit %s", id)
	}

	gap := missing([]string{id}, delivered(feed(t, s2)))
	if len(gap) == 0 {
		t.Fatal("the close-time flush's clean transition was reported; flip this test")
	}

	t.Logf("committed by the close-time flush, never reported: %v", gap)
}

// Window 2: drain before finish. workingset.changes clears the sets when it
// builds the reply, before Swift calls finishEnumeratingChanges. If the reply
// never reaches fileproviderd (the appex dies, the XPC reply to the Provider
// is lost, the observer call fails), the next call has nothing to resend, and
// the `from` anchor that would tell us so is ignored.
func TestFeedLossDrainBeforeFinish(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)
	id := createFile(t, m, h, "root", "c.txt", "c").ID
	s.doSnapshot("manual")

	from := s.workingSetAnchor()
	first := feed(t, s) // drained; pretend fileproviderd never got it

	if !delivered(first)[id] {
		t.Fatalf("setup: first reply lacks %s: %+v", id, first)
	}

	second := feed(t, s) // fileproviderd asks again from the same `from`

	gap := missing([]string{id}, delivered(second))
	if len(gap) == 0 {
		t.Fatal("a re-ask from the old anchor resent the change; flip this test")
	}

	t.Logf("re-ask from anchor %s after a lost reply (anchor %s) resends nothing: lost %v", from, first.Anchor, gap)
}

// Window 3: a r/o (or forced-r/o) session in the appex. Its feed carries
// only rebase changes, which are marked and drained within one
// workingset.changes call, so its own window is window 2 across a process
// death: the rebase has already advanced the store (AdvanceBase is
// persisted), so the next session's rebase is a no-op and an external
// deletion is never reported. fileproviderd keeps showing the file.
func TestFeedLossReadOnlyAppexRebaseDeletionAcrossCrash(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	// Client B commits a file; A (r/o, the appex) sees it.
	hb, sb := fakeSessionAt(t, m, fake, source, t.TempDir(), false)
	gone := createFile(t, m, hb, "root", "gone.txt", "x").ID
	sb.doSnapshot("seed")

	dirA := t.TempDir()
	ha, sa := fakeSessionAt(t, m, fake, source, dirA, true)

	gid, ok := sa.st.ChildID(store.RootID, "gone.txt")
	if !ok {
		enumerate(t, m, ha, "root")

		if gid, ok = sa.st.ChildID(store.RootID, "gone.txt"); !ok {
			t.Fatal("setup: A doesn't see gone.txt")
		}
	}

	// B deletes it and commits.
	call(t, m, map[string]any{"op": "item.delete", "handle": hb, "args": map[string]any{"itemID": gone}})
	sb.doSnapshot("delete")

	// A's feed rebases and builds the reply (removal of gid), then the appex
	// is killed before fileproviderd gets it.
	first := feed(t, sa)
	if !delivered(first)[gid] {
		t.Fatalf("setup: first reply lacks the removal of %s: %+v", gid, first)
	}

	crash(t, m, ha)

	_, sa2 := fakeSessionAt(t, m, fake, source, dirA, true)

	gap := missing([]string{gid}, delivered(feed(t, sa2)))
	if len(gap) == 0 {
		t.Fatal("the external deletion was reported again after the crash; flip this test")
	}

	t.Logf("external deletion lost across a r/o appex crash: %v", gap)
}

// Window 4: KopiaWriter drops events for a Provider that has gone away
// (main.swift Peers.deliver), and the Provider that comes back adopts the
// session without signalling the working set unless capsResync is set
// (Extension.swift session()). The marks are still in the writer's memory,
// but nothing tells fileproviderd to ask: the adopt reply carries no hint.
// This needs the real fixture: adoption is keyed by stateDir in repo.open.
func TestFeedLossAdoptGivesNoSignalForPendingChanges(t *testing.T) {
	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openAt(t, m, dir, false)
	s := retargetSession(t, m, h)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	id := createFile(t, m, h, "root", "d.txt", "d").ID
	s.doSnapshot("manual") // snapshot.completed goes to a Provider that is gone

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": testSource, "stateDir": dir,
		},
	})

	var adopted struct {
		Handle     uint64 `json:"handle"`
		CapsResync bool   `json:"capsResync"`
	}
	if err := json.Unmarshal(res, &adopted); err != nil {
		t.Fatal(err)
	}

	if adopted.Handle != h {
		t.Fatalf("setup: repo.open didn't adopt (handle %d, want %d)", adopted.Handle, h)
	}

	s.muUpd.Lock()
	pending := s.itemUpd[id]
	s.muUpd.Unlock()

	if !pending {
		t.Fatalf("setup: %s not pending in the writer", id)
	}

	if adopted.CapsResync {
		t.Fatal("capsResync set: the Provider would signal; flip this test")
	}

	t.Logf("adopted session %d holds pending %s, and the reply gives the Provider no reason to signal the working set", h, id)
}
