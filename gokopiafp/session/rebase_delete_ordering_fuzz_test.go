package session

// Fuzzes orderings of {local delete, local commit, external unrelated
// commit, poll/rebase} against a shared directory, looking for any ordering
// under which a delete that A has already committed resurfaces — the shape
// confirmed deterministically by
// TestSecondWriterResurrectsDeleteCommittedByFirstWriter. B here only ever
// adds new, distinct, never-reused names and never deletes or recreates one
// of A's candidate names, so the invariant stays unambiguous: once A has
// deleted-and-committed a name, that exact name must never resolve again in
// A's own store, no matter how the remaining steps are ordered or timed.
//
// Run as a bounded pass over the seed corpus with `go test -run
// FuzzRebaseDeleteOrdering`; run `go test -race -run FuzzRebaseDeleteOrdering`
// for the race-detector pass the user asked for; run `go test -fuzz
// FuzzRebaseDeleteOrdering` for open-ended exploration beyond the seed corpus.

import (
	"fmt"
	"math/rand"
	"testing"
)

func FuzzRebaseDeleteOrdering(f *testing.F) {
	for i := int64(0); i < 60; i++ {
		f.Add(i)
	}

	f.Fuzz(func(t *testing.T, seed int64) {
		rng := rand.New(rand.NewSource(seed)) //nolint:gosec

		m := NewManager()
		handleA, fake := newFakeSession(t, m)

		sA, ok := m.session(handleA)
		if !ok {
			t.Fatal("no session")
		}

		source := sA.source
		ctx := contextForTest()

		peopleID := createItemForTest(t, m, handleA, "root", "_people", "d", "")

		candidates := []string{"alice", "carol", "random-contacts", "bob", "sybil"}
		for _, n := range candidates {
			id := createItemForTest(t, m, handleA, peopleID, n, "d", "")
			createItemForTest(t, m, handleA, id, "note.txt", "f", writeTemp(t, n))
		}

		call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

		// B opens at the shared baseline and, for the rest of the run, only
		// ever adds new, distinct, never-reused names — it never touches any
		// of `candidates` and never deletes anything, so it can never
		// legitimately "recreate" something A deleted. That keeps the
		// invariant below unambiguous.
		handleB := openOnFake(t, m, fake, source)

		bPeople, ok := enumerate(t, m, handleB, "root")["_people"]
		if !ok {
			t.Fatal("client B: _people not visible at its own baseline")
		}

		deletedByA := map[string]bool{}
		bEdits := 0

		const steps = 25

		for i := 0; i < steps; i++ {
			switch rng.Intn(4) {
			case 0: // A deletes a not-yet-deleted candidate, if one still resolves.
				var choices []string

				for _, n := range candidates {
					if deletedByA[n] {
						continue
					}

					if _, ok := sA.st.ChildID(peopleID, n); ok {
						choices = append(choices, n)
					}
				}

				if len(choices) == 0 {
					continue
				}

				n := choices[rng.Intn(len(choices))]

				id, ok := sA.st.ChildID(peopleID, n)
				if !ok {
					continue
				}

				call(t, m, map[string]any{"op": "item.delete", "handle": handleA,
					"args": map[string]any{"itemID": id, "recursive": true}})

				deletedByA[n] = true

			case 1: // A commits whatever is currently dirty (including a pending delete).
				call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "fuzz-a"}})

			case 2: // B adds an unrelated file and commits.
				name := fmt.Sprintf("b-edit-%d.txt", bEdits)
				bEdits++

				createItemForTest(t, m, handleB, bPeople.ID, name, "f", writeTemp(t, name))
				call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "fuzz-b"}})

			case 3: // A polls/rebases against whatever the read handle currently reports as latest.
				if err := sA.rebaseToLatest(ctx); err != nil {
					t.Fatalf("seed=%d step=%d: rebaseToLatest: %v", seed, i, err)
				}
			}
		}

		// Let things settle: A's own delete-commits are always genuinely
		// newer than what it started from, so a final rebase should reach a
		// fixed point.
		if err := sA.rebaseToLatest(ctx); err != nil {
			t.Fatalf("seed=%d: final rebaseToLatest: %v", seed, err)
		}

		for n := range deletedByA {
			if _, ok := sA.st.ChildID(peopleID, n); ok {
				t.Errorf("seed=%d: %q was deleted by A and committed, but resurfaced after this step sequence", seed, n)
			}
		}
	})
}
