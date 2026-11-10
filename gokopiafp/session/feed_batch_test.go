package session

// prompts/147 (120 sub-prompt E, batching). NSFileProviderEnumerating.h,
// suggestedBatchSize: "In case the enumerator has already more than
// suggestedBatchSize pending changes ready to enumerate, it is suggested it
// split the list of changes into several batches. ... The system enforces a
// maximum of 100 times the suggested size." finishEnumeratingChanges: "This
// method is used to complete a batch of changes." So a batch is what one
// finish completes, and the 100x cap reads as per finish. Swift splits the
// didUpdate calls by suggestedBatchSize (prompts/078, a per-call cap proven
// live), but finishes once per workingset.changes reply. Only the
// capability re-report (prompts/135) bounds the reply itself and sets
// moreComing. This test pins that the ordinary feed does not: a commit of
// more than 100x the batch size comes back in one reply with more=false.
// If the cap is per finish, that reply exceeds it.

import (
	"strconv"
	"testing"
)

func TestFeedReplyIsNotBoundedByBatchSize(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	const batch, n = 1, 150 // n > 100 * batch

	for i := 0; i < n; i++ {
		createDir(t, m, h, "root", "d"+strconv.Itoa(i))
	}

	s.doSnapshot("manual")

	ch, err := s.workingSetChangesBatch(contextForTest(), batch)
	if err != nil {
		t.Fatal(err)
	}

	if len(ch.Added) <= 100*batch || ch.More {
		t.Fatalf("reply carries %d items with more=%v for batch %d; the feed now pages, update 147's finding", len(ch.Added), ch.More, batch)
	}

	t.Logf("one reply, one finish: %d items for suggestedBatchSize %d (more=%v)", len(ch.Added), batch, ch.More)
}
