package session

// Concurrent writers (prompts/design.md Q8, rewritten by prompts/126):
// while a session holds local edits, another client commits the same
// source. Our commit first rebases onto that client's snapshot, so the
// latest keeps both clients' changes. Where both changed the same file's
// content ours is kept and conflict.detected names the item; the other
// client's snapshot stays in history.
//
// Before prompts/126 this test pinned last-writer-wins over the whole tree:
// our commit, built on our older base, dropped the other client's changes
// from the latest, and conflict.detected named no item.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

// externalClient commits s's source from another client that is up to date
// with the source's latest, after edit changes that client's store. top
// maps the latest's top-level names to their DirEntry JSON, for edit.
func externalClient(t *testing.T, s *Session, edit func(ext *store.Store, top map[string][]byte)) gokopiafp.SnapshotResult {
	t.Helper()

	ctx := context.Background()

	latest, err := s.repo.LatestSnapshot(ctx, s.source)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}

	ext, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ext.Close() }) //nolint:errcheck

	if err := ext.Hydrate(latest.RootEntry, "", latest.ID, latest.StartTime); err != nil {
		t.Fatal(err)
	}

	children, err := s.repo.ReadDir(ctx, latest.RootEntry)
	if err != nil {
		t.Fatal(err)
	}

	top := map[string][]byte{}

	for _, c := range children {
		var de struct {
			Name string `json:"name"`
		}

		_ = jsonUnmarshal(c, &de) //nolint:errcheck
		top[de.Name] = c
	}

	edit(ext, top)

	res, err := s.repo.CreateSnapshot(ctx, ext, s.source, "external", nil)
	if err != nil {
		t.Fatalf("external commit: %v", err)
	}

	return res
}

// readTop reads top-level file name of the source's latest; ok is false if
// it isn't there.
func readTop(t *testing.T, s *Session, name string) (string, bool) {
	t.Helper()

	ctx := context.Background()

	latest, err := s.repo.LatestSnapshot(ctx, s.source)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}

	children, err := s.repo.ReadDir(ctx, latest.RootEntry)
	if err != nil {
		t.Fatalf("read latest root: %v", err)
	}

	for _, c := range children {
		var de struct {
			Name string `json:"name"`
		}

		_ = jsonUnmarshal(c, &de) //nolint:errcheck
		if de.Name != name {
			continue
		}

		buf := make([]byte, 256)
		n, _ := s.repo.ReadFile(ctx, c, 0, buf)

		return string(buf[:max(n, 0)]), true
	}

	return "", false
}

func TestConcurrentWriterConflict(t *testing.T) {
	m := NewManager()

	var (
		mu     sync.Mutex
		events []string
	)

	m.SetEventSink(func(j string) {
		mu.Lock()
		events = append(events, j)
		mu.Unlock()
	})

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle) // unique throwaway source, short debounce
	ctx := context.Background()

	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Hold the debounce so we control ordering.
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	root := enumerate(t, m, handle, "root")
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": writeTemp(t, "local edit racing an external writer\n")},
	})

	// Another client changes the same README.txt and adds a file.
	ext := externalClient(t, s, func(ext *store.Store, top map[string][]byte) {
		id, err := ext.Register(store.RootID, top["README.txt"])
		if err != nil {
			t.Fatal(err)
		}

		if err := ext.UpdateContent(id, strings.NewReader("external edit\n"), time.Now()); err != nil {
			t.Fatal(err)
		}

		if _, err := ext.CreateFile(store.RootID, "external.txt", strings.NewReader("from the other client\n"), 0o644, time.Now()); err != nil {
			t.Fatal(err)
		}
	})

	if err := s.repo.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	s.doSnapshot("test")

	// One conflict, naming README.txt: both changed its content.
	if !containsEvent(&mu, &events, `"kind":"conflict.detected"`) ||
		!containsEvent(&mu, &events, `"item":"`+root["README.txt"].ID+`"`) {
		t.Errorf("no conflict.detected naming README.txt (%s); events: %v", root["README.txt"].ID, events)
	}

	if got, _ := readTop(t, s, "README.txt"); !strings.Contains(got, "local edit racing") {
		t.Errorf("latest README.txt = %q; want ours (content conflict keeps ours)", got)
	}

	if _, ok := readTop(t, s, "external.txt"); !ok {
		t.Error("the other client's external.txt is missing from the latest")
	}

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	found := false

	for _, info := range infos {
		if info.ID == ext.Manifest.ID {
			found = true
		}
	}

	if !found {
		t.Error("the other client's snapshot is gone from history")
	}
}

func containsEvent(mu *sync.Mutex, events *[]string, substr string) bool {
	mu.Lock()
	defer mu.Unlock()

	for _, e := range *events {
		if strings.Contains(e, substr) {
			return true
		}
	}

	return false
}
