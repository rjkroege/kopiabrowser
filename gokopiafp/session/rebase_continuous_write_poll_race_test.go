package session

// Models the user's exact concern while verifying
// prompts/044-rebase-does-not-signal-live-enumerator.md live: "a process
// writing continuously to a file in pim/_people, while that is ongoing, we
// poll the remote repo for updates." Runs a continuous local writer against
// one file, A's own periodic auto-uploads, and concurrent polling (which also
// drives a second writer's real external additions so the polls have
// something to reconcile) all as genuinely concurrent goroutines hitting the
// SAME session, under `go test -race`.
//
// testing.T's Fatal/FailNow/TempDir-adjacent helpers are documented as
// test-goroutine-only, so nothing here calls t.Fatal, t.TempDir, or the
// package's `call` helper (which itself calls t.Fatal on decode errors) from
// a spawned goroutine — errors are collected through a plain mutex-guarded
// slice and reported via t.Error after every goroutine has finished.

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func TestContinuousWriteDuringConcurrentPolling(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)

	sA, ok := m.session(handleA)
	if !ok {
		t.Fatal("no session")
	}

	source := sA.source
	ctx := contextForTest()

	peopleID := createItemForTest(t, m, handleA, "root", "_people", "d", "")
	fileID := createItemForTest(t, m, handleA, peopleID, "livefile.txt", "f", writeTemp(t, "v0"))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

	handleB := openOnFake(t, m, fake, source)

	bPeople, ok := enumerate(t, m, handleB, "root")["_people"]
	if !ok {
		t.Fatal("client B: _people not visible at its own baseline")
	}

	const writes = 60
	const autoSnaps = 12
	const polls = 60
	const extWrites = 12

	// Pre-generate every temp content path on the main test goroutine —
	// writeTemp/t.TempDir/t.Fatal must not be called from the spawned
	// goroutines below.
	writePaths := make([]string, writes)
	for i := range writePaths {
		writePaths[i] = writeTemp(t, fmt.Sprintf("v%d", i+1))
	}

	extPaths := make([]string, extWrites)
	for i := range extPaths {
		extPaths[i] = writeTemp(t, fmt.Sprintf("external-%d", i))
	}

	var mu sync.Mutex

	var errs []string

	record := func(format string, args ...any) {
		mu.Lock()
		errs = append(errs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	// callSafe mirrors the package's `call` test helper but reports failures
	// through record() instead of t.Fatal, so it's safe from any goroutine.
	callSafe := func(req map[string]any) (json.RawMessage, bool) {
		data, err := json.Marshal(req)
		if err != nil {
			record("marshal %v: %v", req, err)
			return nil, false
		}

		var resp response
		if err := json.Unmarshal(m.Call(data), &resp); err != nil {
			record("decoding response to %v: %v", req, err)
			return nil, false
		}

		if resp.Error != nil {
			record("op %v failed: %s: %s", req["op"], resp.Error.Code, resp.Error.Message)
			return nil, false
		}

		return resp.Result, true
	}

	var wg sync.WaitGroup

	wg.Add(3)

	// Goroutine 1: a process writing continuously to the same file in
	// pim/_people.
	go func() {
		defer wg.Done()

		for _, p := range writePaths {
			callSafe(map[string]any{"op": "item.modify", "handle": handleA,
				"args": map[string]any{"itemID": fileID, "contentPath": p}})
		}
	}()

	// Goroutine 2: A's own periodic auto-uploads landing WHILE more writes
	// are still arriving — exercises CommitSnapshot's "edited while
	// uploading, keep dirty" path under genuine concurrency, not just
	// sequenced calls.
	go func() {
		defer wg.Done()

		for i := 0; i < autoSnaps; i++ {
			callSafe(map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "auto"}})
		}
	}()

	// Goroutine 3: "we poll the remote repo for updates" — concurrently with
	// both of the above. Also drives an independent external writer (B) so
	// the polls have real external content to reconcile, not just no-ops.
	go func() {
		defer wg.Done()

		ext := 0

		for i := 0; i < polls; i++ {
			if i%5 == 0 && ext < len(extPaths) {
				callSafe(map[string]any{"op": "item.create", "handle": handleB,
					"args": map[string]any{"parentID": bPeople.ID, "name": fmt.Sprintf("ext-%d.txt", ext), "type": "f",
						"contentPath": extPaths[ext]}})
				callSafe(map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "external"}})

				ext++
			}

			callSafe(map[string]any{"op": "workingset.changes", "handle": handleA})
		}
	}()

	wg.Wait()

	for _, e := range errs {
		t.Error(e)
	}

	// Final sanity, after the dust settles: A's continuously-written file
	// still resolves (last write wins locally; a race would more likely show
	// up as a panic or a -race report than a wrong-but-plausible value here),
	// and every external addition from B eventually landed.
	if _, ok := sA.st.ChildID(peopleID, "livefile.txt"); !ok {
		t.Error("livefile.txt no longer resolves after the concurrent write/poll race")
	}

	if err := sA.rebaseToLatest(ctx); err != nil {
		t.Fatalf("final rebaseToLatest: %v", err)
	}

	for i := 0; i < extWrites; i++ {
		if _, ok := sA.st.ChildID(peopleID, fmt.Sprintf("ext-%d.txt", i)); !ok {
			t.Errorf("external addition ext-%d.txt never landed after the race", i)
		}
	}
}
