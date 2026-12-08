package session

// prompts/142 part 2: a subpath domain whose slice another client deleted
// from the source is backing-gone, reported once, not retried on every
// feed, and holds commits (no recreating the deleted directory) until a
// snapshot has the slice again.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// externalCommit commits from another client, up to date with the
// source's latest, after edit changes it. (Before prompts/126 it started
// from the seeded tree and relied on the commit overwriting the latest
// whole; a commit now keeps the latest's changes, so a client that brings
// something back has to say so: restoreTop.)
func (f *subpathFixture) externalCommit(t *testing.T, edit func(ext *store.Store)) {
	t.Helper()

	ext, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ext.Close() }) //nolint:errcheck

	latest := f.latest(t)
	if err := ext.Hydrate(latest.RootEntry, "", latest.ID, latest.StartTime); err != nil {
		t.Fatal(err)
	}

	edit(ext)

	if _, err := f.r.CreateSnapshot(f.ctx, ext, f.src, "external", nil); err != nil {
		t.Fatalf("external CreateSnapshot: %v", err)
	}
}

// restoreTop puts the seeded tree's top-level directory name back, as a
// client restoring it from an older snapshot would.
func (f *subpathFixture) restoreTop(t *testing.T, ext *store.Store, name string) {
	t.Helper()

	dirJSON, err := f.r.DescendPath(f.ctx, f.seeded.RootEntry, name)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := ext.Graft(store.RootID, dirJSON); err != nil {
		t.Fatalf("Graft(%s): %v", name, err)
	}
}

func (f *subpathFixture) registerTop(t *testing.T, ext *store.Store, name string) string {
	t.Helper()

	dirJSON, err := f.r.DescendPath(f.ctx, f.seeded.RootEntry, name)
	if err != nil {
		t.Fatal(err)
	}

	id, err := ext.Register(store.RootID, dirJSON)
	if err != nil {
		t.Fatalf("Register(%s): %v", name, err)
	}

	return id
}

// countWhat counts events of kind whose "what" field is what.
func (l *eventLog) countWhat(kind, what string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := 0

	for _, e := range l.events {
		var obj struct {
			Kind string `json:"kind"`
			What string `json:"what"`
		}
		if json.Unmarshal([]byte(e), &obj) == nil && obj.Kind == kind && obj.What == what {
			n++
		}
	}

	return n
}

func TestSubpathDeletedFromSourceIsBackingGone(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()
	events := captureEvents(m)
	ctx := context.Background()

	h := f.openSlice(t, m, "media")
	s, _ := m.session(h)

	// Record debounce fires instead of committing behind the test's back.
	fired := make(chan string, 16)
	s.deb = newDebouncer(10*time.Millisecond, time.Second, noRetry(func(tr string) { fired <- tr }))

	// Another client deletes media/ from the source.
	f.externalCommit(t, func(ext *store.Store) {
		if err := ext.Delete(f.registerTop(t, ext, "media"), true); err != nil {
			t.Fatalf("Delete(media): %v", err)
		}
	})
	deleted := f.latest(t)

	if err := s.rebaseToLatest(ctx); !errors.Is(err, ErrSubpathGone) {
		t.Fatalf("rebaseToLatest: want ErrSubpathGone, got %v", err)
	}

	if !s.backingMissing() || s.st.GetMeta(metaSubpathMissingIn) != deleted.ID {
		t.Fatalf("store state: missing=%v subpathMissingIn=%q, want true and %s",
			s.backingMissing(), s.st.GetMeta(metaSubpathMissingIn), deleted.ID)
	}

	// Later feeds and rebases don't re-report it, and the slice's items stay.
	for range 3 {
		if _, err := s.workingSetChanges(ctx); err != nil {
			t.Fatalf("workingSetChanges: %v", err)
		}
	}

	if n := events.countWhat("source.missing", backingSubpath); n != 1 {
		t.Errorf("source.missing(subpath) emitted %d times, want 1", n)
	}

	if n := events.count("source.restored"); n != 0 {
		t.Errorf("source.restored emitted %d times while the slice is gone", n)
	}

	if got := enumerate(t, m, h, "root"); len(got) == 0 {
		t.Error("the slice's local view emptied; it should keep what it had")
	}

	// A local edit is held, not committed: no new manifest, media/ not recreated.
	editFile(t, m, h, "held.txt")
	callExpectError(t, m, map[string]any{"op": "snapshot.create", "handle": h,
		"args": map[string]any{"trigger": "manual"}}, CodeBackingGone)

	if got := f.latest(t); got.ID != deleted.ID {
		t.Fatalf("a held commit wrote manifest %s", got.ID)
	}

	// Another client brings media/ back: the state clears, a commit is
	// scheduled for the held edit, and it commits into media/.
	time.Sleep(100 * time.Millisecond) // a strictly later StartTime; lets the edit's own fire land
	for len(fired) > 0 {
		<-fired
	}
	f.externalCommit(t, func(ext *store.Store) { f.restoreTop(t, ext, "media") })

	if err := s.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest after media/ came back: %v", err)
	}

	if s.backingMissing() || s.st.GetMeta(metaSubpathMissingIn) != "" {
		t.Fatalf("state not cleared: missing=%v subpathMissingIn=%q", s.backingMissing(), s.st.GetMeta(metaSubpathMissingIn))
	}

	if n := events.countWhat("source.restored", backingSubpath); n != 1 {
		t.Errorf("source.restored(subpath) emitted %d times, want 1", n)
	}

	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Error("no commit scheduled for the held edit after the slice came back")
	}

	commit(t, m, h)

	files := f.files(t, f.latest(t).RootEntry)
	if !containsPath(files, "media/held.txt") {
		t.Errorf("held edit not committed into media/: %v", files)
	}
}

// A sibling's slice going missing is not this slice's problem; and a slice
// that's present stays healthy through rebases.
func TestOtherSubpathDeletedLeavesSliceHealthy(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()
	events := captureEvents(m)

	h := f.openSlice(t, m, "media")
	s, _ := m.session(h)

	f.externalCommit(t, func(ext *store.Store) {
		if err := ext.Delete(f.registerTop(t, ext, "docs"), true); err != nil {
			t.Fatalf("Delete(docs): %v", err)
		}
	})

	rebase(t, m, h)

	if s.backingMissing() || events.count("source.missing") != 0 {
		t.Errorf("media/ slice marked missing after docs/ was deleted")
	}
}

func containsPath(files []string, want string) bool {
	for _, p := range files {
		if strings.TrimPrefix(p, "/") == want {
			return true
		}
	}

	return false
}
