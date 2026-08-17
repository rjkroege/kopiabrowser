package session

// Regression test for prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md's
// stated target: a single KopiaBrowser session can race ITSELF, with no
// second writer and no external client at all. Session.doSnapshot (the
// debouncer's fire callback, "Path 1") and opSnapshotCreate (the
// "snapshot.create" op — Finder's "Snapshot Now", "Path 2") both call
// s.repo.CreateSnapshot(ctx, s.st, ...) directly, with zero synchronization
// between them prior to the actor: nothing checks or sets a compare-and-swap
// gate before starting an upload.
//
// Finding worth recording (2026-08-16): written as a TDD reproduction BEFORE
// the actor existed, expecting red. It stayed green — under -race and
// repeated runs — even against pre-actor code. Tracing why: this issue's own
// Part A (commitSnapshotToStore now refreshes every ancestor directory's
// Base, not just literally-modified records) and Part B (a tombstone is
// never purged on commit anymore; commitSnapshotToStore's existing
// "not found among siblings" straggler tolerance already leaves a
// mid-upload item dirty for the next round rather than silently dropping
// it) together already close the *observable* data-loss shape of two
// overlapping CreateSnapshot calls, independent of whether they're
// serialized. The actor (Part C, below) is still implemented as designed —
// it's still what the issue asks for, it's still needed for the separate
// poll/rebase-vs-write serialization goal, and it avoids the real cost that
// remains (two redundant concurrent uploads, extra "commit skip" straggler
// churn) — but "prevents data loss" is not the load-bearing justification
// for it that it was believed to be when this issue was filed. This test
// now serves as a regression guard pinning that invariant (no race, nothing
// permanently lost across a final flush) as the actor lands, not as
// evidence the actor fixed a reproducible bug.
//
// Runs against the REAL kopia-backed repo (tools/mkrepo.sh, skipped with
// instructions when absent), not the in-memory fakeRepo: fakeRepo.CreateSnapshot
// holds a single mutex for its entire body, which incidentally serializes
// concurrent calls and would mask any such race regardless — only the real
// gokopiafp.Repo.CreateSnapshot (no such lock, genuine kopia I/O) is a valid
// test of this.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

// manifestTreeNames walks manifestID's own tree (via the real repo, not the
// local store) and returns every path it contains — the ground truth for
// "what does the repository's currently-tracked manifest actually hold,"
// independent of whether the local store's records happen to look clean.
func manifestTreeNames(t *testing.T, s *Session, manifestID string) map[string]bool {
	t.Helper()

	ctx := context.Background()

	root, err := s.repo.ManifestRoot(ctx, manifestID)
	if err != nil {
		t.Fatalf("ManifestRoot(%q): %v", manifestID, err)
	}

	out := map[string]bool{}

	var walk func(dirJSON []byte)

	walk = func(dirJSON []byte) {
		children, err := s.repo.ReadDir(ctx, dirJSON)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}

		for _, c := range children {
			var de struct {
				Name string `json:"name"`
				Type string `json:"type"`
			}

			if err := json.Unmarshal(c, &de); err != nil {
				t.Fatalf("decoding child DirEntry: %v", err)
			}

			out[de.Name] = true

			if de.Type == "d" {
				walk(c)
			}
		}
	}

	walk(root)

	return out
}

func TestConcurrentManualSnapshotRacesDebounceFire(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	const rounds = 10
	const filesPerRound = 6

	var (
		mu       sync.Mutex
		allNames []string
	)

	for r := 0; r < rounds; r++ {
		// Seed dirty content for Path 1 (debounce-fire) to pick up.
		for i := 0; i < filesPerRound; i++ {
			name := fmt.Sprintf("seed-%d-%d.txt", r, i)
			createItemForTest(t, m, handle, "root", name, "f", writeTemp(t, name))
			allNames = append(allNames, name)
		}

		var wg sync.WaitGroup

		wg.Add(2)

		// Path 1: the debounce timer firing.
		go func() {
			defer wg.Done()
			s.doSnapshot("debounce")
		}()

		// Path 2: a concurrent manual "Snapshot Now" — creates MORE dirty
		// content first, so its own overlay build, if it races ahead of
		// Path 1's in-flight upload, captures a genuinely different (larger)
		// dirty set than whichever Path 1 already started with.
		go func() {
			defer wg.Done()

			for i := 0; i < filesPerRound; i++ {
				name := fmt.Sprintf("manual-%d-%d.txt", r, i)
				createItemForTest(t, m, handle, "root", name, "f", writeTemp(t, name))

				mu.Lock()
				allNames = append(allNames, name)
				mu.Unlock()
			}

			call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "manual"}})
		}()

		wg.Wait()
	}

	// Flush whatever the last round left dirty.
	s.doSnapshot("cleanup")

	if got := s.st.DirtyCount(); got != 0 {
		t.Fatalf("DirtyCount after all rounds = %d, want 0 (still-dirty content after every path finished would itself be a bug)", got)
	}

	base := s.st.GetMeta("baseManifest")
	if base == "" {
		t.Fatal("no baseManifest recorded")
	}

	tree := manifestTreeNames(t, s, base)

	var lost []string

	for _, name := range allNames {
		if !tree[name] {
			lost = append(lost, name)
		}
	}

	if len(lost) > 0 {
		t.Errorf("BUG: %d/%d files created during the race are missing from the tracked baseManifest %q's own tree "+
			"(present locally as clean records, but silently dropped from the repository's current manifest by "+
			"whichever concurrent CreateSnapshot call committed last): %v", len(lost), len(allNames), base, lost)
	}
}
