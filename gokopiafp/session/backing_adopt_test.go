package session

// prompts/188: KopiaWriter routes a session's events only to the Provider
// holding it, so a backing transition while none did reaches no one.
// repo.open's answer, adopted or fresh, carries the state instead.

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

type backingOpenAnswer struct {
	Handle         uint64 `json:"handle"`
	SubpathMissing *bool  `json:"subpathMissing"`
	CommitsBlocked *bool  `json:"commitsBlocked"`
}

func openForBacking(t *testing.T, m *Manager, args map[string]any) backingOpenAnswer {
	t.Helper()

	var out backingOpenAnswer

	mustUnmarshal(t, call(t, m, map[string]any{"op": "repo.open", "args": args}), &out)

	if out.SubpathMissing == nil || out.CommitsBlocked == nil {
		t.Fatalf("repo.open answer lacks the backing state: %+v", out)
	}

	return out
}

func TestOpenAnswerCarriesBackingStateAfterDetachedTransition(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()
	ctx := context.Background()

	args := f.openArgs(t, "media")

	first := openForBacking(t, m, args)
	h := first.Handle

	if *first.SubpathMissing || *first.CommitsBlocked {
		t.Fatalf("fresh open of a healthy slice: %+v", first)
	}

	s, _ := m.session(h)
	s.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	call(t, m, map[string]any{"op": "repo.detach", "handle": h})

	// While no Provider holds the session, another client deletes media/
	// and the writer's rebase notices.
	f.externalCommit(t, func(ext *store.Store) {
		if err := ext.Delete(f.registerTop(t, ext, "media"), true); err != nil {
			t.Fatalf("Delete(media): %v", err)
		}
	})

	if err := s.rebaseToLatest(ctx); !errors.Is(err, ErrSubpathGone) {
		t.Fatalf("rebaseToLatest: want ErrSubpathGone, got %v", err)
	}

	adopted := openForBacking(t, m, args)
	if adopted.Handle != h {
		t.Fatalf("setup: repo.open didn't adopt (handle %d, want %d)", adopted.Handle, h)
	}

	if !*adopted.SubpathMissing {
		t.Errorf("adopt after a detached source.missing(subpath): subpathMissing=false")
	}

	// Commits blocked has no cheap repro (it needs maintenance to collect
	// contents); the answer reads the same meta key commits check.
	s.st.SetMeta(metaCommitsBlocked, "2026-11-29T00:00:00Z")

	if a := openForBacking(t, m, args); !*a.CommitsBlocked {
		t.Errorf("adopt with commits blocked: commitsBlocked=false")
	}

	s.st.SetMeta(metaCommitsBlocked, "")

	// A fresh open of the same store (the writer restarted) says so too.
	call(t, m, map[string]any{"op": "repo.close", "handle": h})

	fresh := openForBacking(t, m, args)
	if fresh.Handle == h {
		t.Fatalf("setup: repo.open after repo.close adopted handle %d", h)
	}

	t.Cleanup(func() { call(t, m, map[string]any{"op": "repo.close", "handle": fresh.Handle}) })

	if !*fresh.SubpathMissing {
		t.Errorf("fresh open of a store whose slice is missing: subpathMissing=false")
	}

	// The slice comes back, again while detached: the next adopt clears it.
	s2, _ := m.session(fresh.Handle)
	s2.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	call(t, m, map[string]any{"op": "repo.detach", "handle": fresh.Handle})

	f.externalCommit(t, func(ext *store.Store) { f.restoreTop(t, ext, "media") })

	if err := s2.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest after media/ came back: %v", err)
	}

	if a := openForBacking(t, m, args); a.Handle != fresh.Handle || *a.SubpathMissing || *a.CommitsBlocked {
		t.Errorf("adopt after a detached source.restored: %+v, want handle %d and both false", a, fresh.Handle)
	}
}
