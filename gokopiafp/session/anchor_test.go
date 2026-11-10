package session

// prompts/147, 121 item 3 (invariant I5): the working-set anchor never goes
// behind one already handed to fileproviderd. The anchor is the store's
// changeGen meta key. A bumped value that is returned in a
// workingset.changes reply before the store's drain has written it can be
// lost to a crash, and the next session then answers currentSyncAnchor with
// the older value (and reuses it for different changes).

import (
	"strconv"
	"testing"
)

func TestWorkingSetAnchorIsDurableBeforeItIsReturned(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)
	dir := t.TempDir()

	for i := 0; i < 20; i++ {
		h, s := fakeSessionAt(t, m, fake, source, dir, false)
		createFile(t, m, h, "root", "f"+strconv.Itoa(i)+".txt", "x")
		s.doSnapshot("manual")

		ch := feed(t, s)
		handed, _ := strconv.Atoi(ch.Anchor)

		// Killed right after the reply left: no Flush, no drain.
		m.mu.Lock()
		delete(m.sessions, h)
		m.mu.Unlock()

		if err := s.st.CloseAbruptlyForTesting(); err != nil {
			t.Fatal(err)
		}

		_, s2 := fakeSessionAt(t, m, fake, source, dir, false)
		now, _ := strconv.Atoi(s2.workingSetAnchor())

		if now < handed {
			t.Fatalf("round %d: anchor %d handed out, %d after a crash: it went backwards", i, handed, now)
		}

		closeGracefully(t, m, lastHandle(m))
	}
}

func lastHandle(m *Manager) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	var h uint64
	for k := range m.sessions {
		if k > h {
			h = k
		}
	}

	return h
}
