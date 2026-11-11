package session

// prompts/161 (164 decision 2). NSFileProviderEnumerating.h,
// suggestedBatchSize: "In case the enumerator has already more than
// suggestedBatchSize pending changes ready to enumerate, it is suggested it
// split the list of changes into several batches. ... The system enforces a
// maximum of 100 times the suggested size." finishEnumeratingChanges: "This
// method is used to complete a batch of changes." Swift splits didUpdate
// calls by suggestedBatchSize (prompts/078); the feed now also pages each
// workingset.changes reply: at most batchSize IDs (updated plus removed plus
// the capability re-report), drained in sorted order, the rest left pending
// with more=true, so Swift finishes with moreComing. IDs left pending between
// pages are in the session's pending sets, so a close persists them (160).

import (
	"sort"
	"strconv"
	"testing"
)

// pendingSnapshot copies the session's pending sets without draining them.
func pendingSnapshot(s *Session) (upd, del []string) {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	for id := range s.itemUpd {
		upd = append(upd, id)
	}

	for id := range s.itemDel {
		del = append(del, id)
	}

	sort.Strings(upd)
	sort.Strings(del)

	return upd, del
}

// drainPaged calls the feed with batch until more is false, checking that
// no reply exceeds batch. It returns every reply.
func drainPaged(t *testing.T, s *Session, batch int) []WorkingSetChanges {
	t.Helper()

	var out []WorkingSetChanges

	for calls := 1; ; calls++ {
		if calls > 10000 {
			t.Fatal("feed never finishes")
		}

		ch, err := s.workingSetChangesBatch(contextForTest(), batch)
		if err != nil {
			t.Fatal(err)
		}

		if n := len(ch.Added) + len(ch.Removed); n > batch {
			t.Fatalf("reply %d carries %d IDs (%d added, %d removed) for batch %d", calls, n, len(ch.Added), len(ch.Removed), batch)
		}

		out = append(out, ch)

		if !ch.More {
			return out
		}
	}
}

func idsOf(chs []WorkingSetChanges) (added, removed []string) {
	for _, ch := range chs {
		for _, it := range ch.Added {
			added = append(added, it.ID)
		}

		removed = append(removed, ch.Removed...)
	}

	return added, removed
}

// A commit of more than 100x the batch size comes back in pages of at most
// the batch size, in sorted order, and the pages together are exactly the
// marked set, each ID once.
func TestFeedRepliesArePagedByBatchSize(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	const batch, n = 1, 150 // n > 100 * batch

	for i := 0; i < n; i++ {
		createDir(t, m, h, "root", "d"+strconv.Itoa(i))
	}

	s.doSnapshot("manual")

	marked, _ := pendingSnapshot(s)
	if len(marked) <= 100*batch {
		t.Fatalf("only %d IDs marked by the commit; want more than %d", len(marked), 100*batch)
	}

	pages := drainPaged(t, s, batch)
	added, removed := idsOf(pages)

	if len(removed) != 0 {
		t.Errorf("removed %v, want none", removed)
	}

	if !sort.StringsAreSorted(added) {
		t.Errorf("pages not in sorted order: %v", added)
	}

	if !equalStrings(added, marked) {
		t.Errorf("pages carried %d IDs, marked %d; missing %v", len(added), len(marked), missing(marked, delivered(pages...)))
	}

	if len(pages) < len(marked)/batch {
		t.Errorf("%d pages for %d IDs at batch %d", len(pages), len(marked), batch)
	}

	// Every page with content moves the anchor forward.
	prev := int64(-1)

	for i, ch := range pages {
		if len(ch.Added)+len(ch.Removed) == 0 {
			continue
		}

		a, err := strconv.ParseInt(ch.Anchor, 10, 64)
		if err != nil || a <= prev {
			t.Fatalf("page %d anchor %q after %d", i, ch.Anchor, prev)
		}

		prev = a
	}

	t.Logf("%d IDs in %d pages for suggestedBatchSize %d", len(added), len(pages), batch)
}

// Removals and updates share one page budget; removed beats updated across
// pages.
func TestFeedPagesRemovalsAndUpdatesTogether(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	var upd, del []string

	for i := 0; i < 20; i++ {
		upd = append(upd, createDir(t, m, h, "root", "u"+strconv.Itoa(i)).ID)
	}

	for i := 0; i < 13; i++ {
		del = append(del, "gone"+strconv.Itoa(i))
	}

	s.drainItemUpdates() // forget what the creates marked, if anything
	s.markItemsChanged(upd...)
	s.markItemsChanged(del...)
	s.markItemsRemoved(del...) // removed beats updated

	sort.Strings(upd)
	sort.Strings(del)

	pages := drainPaged(t, s, 6)
	added, removed := idsOf(pages)

	sort.Strings(added)
	sort.Strings(removed)

	if !equalStrings(added, upd) {
		t.Errorf("added %v, want %v", added, upd)
	}

	if !equalStrings(removed, del) {
		t.Errorf("removed %v, want %v", removed, del)
	}

	if len(pages) < (len(upd)+len(del)+5)/6 {
		t.Errorf("%d pages for %d IDs at batch 6", len(pages), len(upd)+len(del))
	}
}

// IDs left pending between pages survive a graceful close (160): the next
// open says so, and its pages deliver the rest.
func TestFeedPagesSurviveClose(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)
	dir := t.TempDir()

	h, s := fakeSessionAt(t, m, fake, source, dir, false)

	for i := 0; i < 30; i++ {
		createDir(t, m, h, "root", "d"+strconv.Itoa(i))
	}

	s.doSnapshot("manual")

	marked, _ := pendingSnapshot(s)

	first, err := s.workingSetChangesBatch(contextForTest(), 4)
	if err != nil {
		t.Fatal(err)
	}

	if !first.More || len(first.Added) != 4 {
		t.Fatalf("first page: %d added, more=%v; want 4 and more", len(first.Added), first.More)
	}

	closeGracefully(t, m, h)

	m2 := NewManager()
	t.Cleanup(m2.Close)

	_, s2 := fakeSessionAt(t, m2, fake, source, dir, false)

	if !s2.hasPendingChanges() {
		t.Fatal("reopened session has no pending changes after a close between pages")
	}

	rest := drainPaged(t, s2, 4)
	all := append([]WorkingSetChanges{first}, rest...)

	added, _ := idsOf(all)
	sort.Strings(added)

	if !equalStrings(added, marked) {
		t.Errorf("pages across the close carried %v, want %v", added, marked)
	}
}

// The capability re-report (prompts/135) takes what the page budget leaves:
// a reply never exceeds the batch, and both walks finish.
func TestFeedPagesShareBudgetWithCapsResync(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	for i := 0; i < 12; i++ {
		createDir(t, m, h, "root", "d"+strconv.Itoa(i))
	}

	s.doSnapshot("manual")

	marked, _ := pendingSnapshot(s)

	s.st.SetMeta(metaCapsMode, "ro") // a session r/w after r/o: re-report everything

	pages := drainPaged(t, s, 5)
	got := delivered(pages...)

	if miss := missing(marked, got); len(miss) != 0 {
		t.Errorf("marked IDs never delivered: %v", miss)
	}

	if s.capsResyncPending() {
		t.Error("capability re-report unfinished after the last page")
	}
}
