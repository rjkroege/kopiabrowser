package session

// Session lifetime in the KopiaWriter, and what a close owes the next open
// (prompts/156, 160; 164 decisions 1 and 3).
//
// A writer-hosted session outlives its Provider. Provider.appex's
// invalidate() sends repo.detach, not repo.close: the session keeps its
// store, repository connection and debounce, and the next repo.open of the
// same domain adopts it. The writer closes a session only:
//   - on domain removal (repo.closeDomain, sent by the app after the
//     removal and before it deletes the state directory);
//   - on a repo.open of the same domain with a different configuration
//     (opRepoOpen);
//   - on writer exit (Manager.Close, SIGTERM);
//   - when no Provider has held it for idleCloseAfter and it has no edit
//     left to commit (reapIdle).
//
// Whatever closes a session, Session.close persists the working-set changes
// it still owes fileproviderd (the pending updated and removed sets, after
// the close-time flush marked its clean transitions) under
// metaPendingWorkingSet. The next open merges them back, and its reply says
// pendingChanges so the Provider signals the working set (147 stage 1).

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// metaPendingWorkingSet is the store meta key holding the pending sets at a
// graceful close: pendingWorkingSet JSON, or empty.
const metaPendingWorkingSet = "pendingWorkingSet"

type pendingWorkingSet struct {
	Updated []string `json:"updated,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// idleCloseAfter: how long a session may stay open with no Provider before
// the writer closes it (decision 3: 30 minutes). idleReapInterval is how
// often the writer checks. vars for tests.
var (
	idleCloseAfter   = 30 * time.Minute
	idleReapInterval = time.Minute
)

// hasPendingChanges reports whether the working-set feed owes fileproviderd
// anything.
func (s *Session) hasPendingChanges() bool {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	return len(s.itemUpd) > 0 || len(s.itemDel) > 0
}

// pendingChangesToPersist is the metaPendingWorkingSet value for a close:
// the in-memory sets merged with anything still persisted (a session closed
// before its open reloaded the key). Removed beats updated. Empty when
// nothing is pending.
func (s *Session) pendingChangesToPersist() string {
	upd := map[string]bool{}
	del := map[string]bool{}

	if v := s.st.GetMeta(metaPendingWorkingSet); v != "" {
		var p pendingWorkingSet
		if err := json.Unmarshal([]byte(v), &p); err == nil {
			for _, id := range p.Updated {
				upd[id] = true
			}

			for _, id := range p.Removed {
				del[id] = true
			}
		}
	}

	s.muUpd.Lock()
	for id := range s.itemUpd {
		upd[id] = true
	}

	for id := range s.itemDel {
		del[id] = true
	}
	s.muUpd.Unlock()

	var p pendingWorkingSet

	for id := range upd {
		if !del[id] {
			p.Updated = append(p.Updated, id)
		}
	}

	for id := range del {
		p.Removed = append(p.Removed, id)
	}

	if len(p.Updated) == 0 && len(p.Removed) == 0 {
		return ""
	}

	sort.Strings(p.Updated)
	sort.Strings(p.Removed)

	data, err := json.Marshal(p)
	if err != nil {
		return ""
	}

	log.Printf("[%s] close: persisting pending working-set changes: %d updated, %d removed", tag, len(p.Updated), len(p.Removed))

	return string(data)
}

// loadPendingChanges merges the sets a previous session persisted at its
// close into this one's (removed beats updated) and clears the key.
func (s *Session) loadPendingChanges() {
	v := s.st.GetMeta(metaPendingWorkingSet)
	if v == "" {
		return
	}

	var p pendingWorkingSet
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		log.Printf("[%s] repo.open: dropping unreadable pending working-set changes %q: %v", tag, v, err)
	} else {
		s.markItemsChanged(p.Updated...)
		s.markItemsRemoved(p.Removed...)
		log.Printf("[%s] repo.open: reloaded pending working-set changes: %d updated, %d removed", tag, len(p.Updated), len(p.Removed))
	}

	s.st.SetMeta(metaPendingWorkingSet, "")
}

// hasUncommittedEdits: the session holds edits the debounce hasn't
// committed yet, or an upload is running. Records stuck failing commit
// (gokopiafp.StuckRecordThreshold) don't count, as at open: they would keep
// a session open forever. The close-time flush still tries them.
func (s *Session) hasUncommittedEdits() bool {
	if s.readOnly {
		return false
	}

	return s.uploading.Load() || s.st.DirtyCountExcludingStuck(gokopiafp.StuckRecordThreshold, time.Now()) > 0
}

// opRepoDetach is what a Provider's invalidate() sends for a writer-hosted
// session (prompts/156): the Provider lets go of it, the session stays open
// for the next Provider to adopt, and the idle close starts counting.
func (m *Manager) opRepoDetach(handle uint64) []byte {
	m.mu.Lock()
	s, ok := m.sessions[handle]
	if ok {
		s.detachedAt = time.Now()
	}
	m.mu.Unlock()

	if !ok {
		return errResponse(CodeBadHandle, "no session with handle %d", handle)
	}

	log.Printf("[%s] repo.detach: session %d (%s) has no Provider; it stays open (idle close after %v with nothing to commit)", tag, handle, s.stateDir, idleCloseAfter)

	m.reaperOnce.Do(func() { go m.reapLoop() })

	return okResponse(map[string]any{})
}

func (m *Manager) reapLoop() {
	t := time.NewTicker(idleReapInterval)
	defer t.Stop()

	for {
		select {
		case <-m.reaperStop:
			return
		case now := <-t.C:
			m.reapIdle(now)
		}
	}
}

// reapIdle closes every session detached for at least idleCloseAfter at now
// with no uncommitted edits, and returns their handles (sorted).
func (m *Manager) reapIdle(now time.Time) []uint64 {
	type cand struct {
		h  uint64
		s  *Session
		at time.Time
	}

	var cands []cand

	m.mu.Lock()
	for h, s := range m.sessions {
		if !s.detachedAt.IsZero() && now.Sub(s.detachedAt) >= idleCloseAfter {
			cands = append(cands, cand{h, s, s.detachedAt})
		}
	}
	m.mu.Unlock()

	var closed []uint64

	for _, c := range cands {
		// Checked outside m.mu: it reads the store.
		if c.s.hasUncommittedEdits() {
			continue
		}

		// Remove it only if no Provider adopted it meanwhile.
		m.mu.Lock()
		still := m.sessions[c.h] == c.s && c.s.detachedAt.Equal(c.at)
		if still {
			delete(m.sessions, c.h)

			if m.byStateDir[c.s.stateDir] == c.h {
				delete(m.byStateDir, c.s.stateDir)
			}
		}
		m.mu.Unlock()

		if !still {
			continue
		}

		log.Printf("[%s] idle close: session %d (%s) had no Provider for %v and nothing to commit; closing", tag, c.h, c.s.stateDir, now.Sub(c.at).Round(time.Second))
		c.s.close(context.Background())
		closed = append(closed, c.h)
	}

	sort.Slice(closed, func(i, j int) bool { return closed[i] < closed[j] })

	return closed
}

// opRepoCloseDomain closes the session open for a domain's stateDir, if any:
// the app sends it after removing the domain and before deleting its state
// directory, so the close-time flush commits pending edits first
// (prompts/156). The Provider no longer closes the session on invalidate.
func (m *Manager) opRepoCloseDomain(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		StateDir string `json:"stateDir"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.StateDir == "" {
		return errResponse(CodeInvalidRequest, "repo.closeDomain needs stateDir")
	}

	m.mu.Lock()
	h, ok := m.byStateDir[a.StateDir]
	m.mu.Unlock()

	if !ok {
		return okResponse(map[string]any{"closed": false})
	}

	log.Printf("[%s] repo.closeDomain: closing session %d for %s", tag, h, a.StateDir)

	if res := m.opRepoClose(ctx, h); hasError(res) {
		return okResponse(map[string]any{"closed": false})
	}

	return okResponse(map[string]any{"closed": true, "handle": h})
}

func hasError(res []byte) bool {
	var r struct {
		Error *errorBody `json:"error"`
	}

	return json.Unmarshal(res, &r) == nil && r.Error != nil
}
