package session

// prompts/075: a domain whose backing content left the repository is
// classified apart from a transient listing failure, and each transition is
// reported once.

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/pkg/errors"
)

// eventLog collects the Go→Swift events a Manager emits.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func captureEvents(m *Manager) *eventLog {
	l := &eventLog{}
	m.SetEventSink(func(j string) {
		l.mu.Lock()
		l.events = append(l.events, j)
		l.mu.Unlock()
	})

	return l
}

// count returns how many events of kind were emitted.
func (l *eventLog) count(kind string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := 0
	for _, e := range l.events {
		var obj struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal([]byte(e), &obj) == nil && obj.Kind == kind {
			n++
		}
	}

	return n
}

func pollResult(t *testing.T, m *Manager, handle uint64) PollResult {
	t.Helper()

	var res PollResult
	mustUnmarshal(t, call(t, m, map[string]any{"op": "repo.poll", "handle": handle}), &res)

	return res
}

func TestSourceGoneClassifiedAndReportedOnce(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)
	ctx := context.Background()

	if res := pollResult(t, m, handle); res.SourceMissing {
		t.Fatalf("healthy source reported missing: %+v", res)
	}

	// Every snapshot of the source deleted (a CLI delete, or retention).
	fake.cull(0)

	res := pollResult(t, m, handle)
	if !res.SourceMissing || res.Count != 0 {
		t.Fatalf("poll after deleting every snapshot: want sourceMissing and count 0, got %+v", res)
	}

	if err := s.rebaseToLatest(ctx); !errors.Is(err, ErrSourceGone) {
		t.Fatalf("rebaseToLatest: want ErrSourceGone, got %v", err)
	}

	if !s.backingMissing() {
		t.Fatal("store does not record the source as missing")
	}

	// Further polls and feeds must not re-report it.
	pollResult(t, m, handle)
	if _, err := s.workingSetChanges(ctx); err != nil {
		t.Fatalf("workingSetChanges: %v", err)
	}

	if n := events.count("source.missing"); n != 1 {
		t.Errorf("source.missing emitted %d times, want 1", n)
	}
}

func TestTransientListingErrorIsNotSourceGone(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	fake.mu.Lock()
	fake.failList = errors.New("dial tcp: lookup s3.example.com: no such host")
	fake.mu.Unlock()

	callExpectError(t, m, map[string]any{"op": "repo.poll", "handle": handle}, CodeOpFailed)

	err := s.rebaseToLatest(context.Background())
	if err == nil || errors.Is(err, ErrSourceGone) {
		t.Fatalf("rebaseToLatest with a failed listing: want a plain error, got %v", err)
	}

	if s.backingMissing() {
		t.Error("a failed listing marked the source missing")
	}

	if n := events.count("source.missing"); n != 0 {
		t.Errorf("source.missing emitted %d times on a transient error", n)
	}
}

// A live r/w domain keeps committing while its source is missing; the commit
// recreates the source and the state clears (2026-11-05 decision).
func TestCommitRecreatesMissingSource(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	fake.cull(0)

	if res := pollResult(t, m, handle); !res.SourceMissing {
		t.Fatalf("want sourceMissing, got %+v", res)
	}

	call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "kept.txt", "type": "f",
			"contentPath": writeTemp(t, "local edit")}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	res := pollResult(t, m, handle)
	if res.SourceMissing || res.Count != 1 {
		t.Fatalf("after the commit: want the source back with one snapshot, got %+v", res)
	}

	if s.backingMissing() {
		t.Error("store still records the source as missing")
	}

	if n := events.count("source.restored"); n != 1 {
		t.Errorf("source.restored emitted %d times, want 1", n)
	}
}

func TestPinnedManifestCheckOnReopen(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)
	ctx := context.Background()

	s.pinnedManifest = fake.snaps[0].ID
	s.readOnly = true

	s.checkPinnedBacking(ctx)
	if s.backingMissing() {
		t.Fatal("present pinned manifest reported missing")
	}

	// The manifest deleted from the repository.
	fake.mu.Lock()
	saved := fake.snaps
	fake.snaps = nil
	fake.mu.Unlock()

	s.checkPinnedBacking(ctx)
	if !s.backingMissing() {
		t.Fatal("unknown pinned manifest not reported missing")
	}

	fake.mu.Lock()
	fake.snaps = saved
	fake.mu.Unlock()

	s.checkPinnedBacking(ctx)
	if s.backingMissing() {
		t.Fatal("pinned manifest back, still reported missing")
	}

	if events.count("source.missing") != 1 || events.count("source.restored") != 1 {
		t.Errorf("want one source.missing and one source.restored, got %v", events.events)
	}

	// A pinned session never polls, so poll never reports it missing either.
	if res := pollResult(t, m, handle); res.SourceMissing {
		t.Errorf("pinned poll reported sourceMissing: %+v", res)
	}
}

func TestIsBackingGoneSentinels(t *testing.T) {
	if isBackingGone(errors.New("dial tcp: i/o timeout")) {
		t.Error("a network error classified as backing gone")
	}

	if !isBackingGone(errors.Wrap(ErrSourceGone, "x")) {
		t.Error("wrapped ErrSourceGone not classified")
	}
}
