package session

// Async-mutation conflict framework (prompts/design.md Q8/P8): while a session holds
// dirty local edits, another writer advances the same source concurrently.
// The session must detect the conflict, keep both lineages (last-writer-wins),
// and both must remain retrievable from `.snapshots/`.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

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

	// seed a base snapshot both writers descend from
	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed: %v", err)
	}

	base := s.st.GetMeta("baseManifest")
	if base == "" {
		t.Fatal("no base manifest after seed")
	}

	// dirty a local file — do NOT let it snapshot yet
	root := enumerate(t, m, handle, "root")
	tmp := writeTemp(t, "local edit racing an external writer\n")

	// hold the debounce open by disabling it, so we control ordering
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	if s.st.DirtyCount() == 0 {
		t.Fatal("local edit did not dirty the store")
	}

	// Model an external client advancing the same source. A snapshot created
	// by another *process* is what a real concurrent writer is, and P6 proved
	// those become visible after Repository.Refresh; here we reproduce that
	// state deterministically: take a second snapshot, capture its manifest as
	// the "external" write, then roll our recorded base back to `seed` so —
	// exactly as with a true concurrent writer — the source's latest manifest
	// has advanced past the base we hold dirty edits against.
	extRes, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "external", s.rec)
	if err != nil {
		t.Fatalf("external snapshot: %v", err)
	}
	extManifest := extRes.Manifest.ID

	// re-dirty the local edit (the external snapshot above cleaned it) and
	// restore our base to before the external write
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})
	s.st.SetMeta("baseManifest", base)

	if !s.detectConflict(ctx) {
		t.Fatal("conflict not detected with an external manifest present")
	}

	// now flush our local edit; last-writer-wins snapshots against our base
	s.doSnapshot("test")

	// conflict.detected must have been emitted
	if !containsEvent(&mu, &events, `"kind":"conflict.detected"`) {
		t.Error("no conflict.detected event")
	}

	// both lineages survive: the external manifest AND our new one are listed
	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	ids := map[string]bool{}
	for _, info := range infos {
		ids[info.ID] = true
	}

	if !ids[extManifest] {
		t.Error("external writer's snapshot was lost")
	}

	// our latest snapshot carries the local edit
	latest, err := s.repo.LatestSnapshot(ctx, s.source)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}

	children, err := s.repo.ReadDir(ctx, latest.RootEntry)
	if err != nil {
		t.Fatalf("read latest root: %v", err)
	}

	var readme []byte
	for _, c := range children {
		var de struct {
			Name string `json:"name"`
		}
		_ = jsonUnmarshal(c, &de) //nolint:errcheck
		if de.Name == "README.txt" {
			readme = c
			break
		}
	}

	if readme == nil {
		t.Fatal("README.txt missing from our latest snapshot")
	}

	buf := make([]byte, 128)

	n, _ := s.repo.ReadFile(ctx, readme, 0, buf)
	if !strings.Contains(string(buf[:max(n, 0)]), "local edit racing") {
		t.Errorf("our lineage lost the local edit: %q", buf[:max(n, 0)])
	}

	// Both lineages surviving in the repo's own snapshot history (verified
	// above via ListSnapshotManifests) is the invariant design Q8 promises —
	// "kopia's snapshot history keeps both lineages, no data is lost." Browsing
	// them is now done by mounting one as its own pinned-manifest domain
	// ("Restore from…", prompts/054), not via a `.snapshots/<ts>/` folder
	// listing, so there is nothing further to assert here.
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
