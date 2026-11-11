package session

// prompts/162: make the working-set loss windows W2 and W3 countable.
//
// W2 (drain before finish): a reply is drained from the pending sets and
// never reaches fileproviderd. The header (NSFileProviderReplicatedExtension.h,
// working set) says "the system will only ask for changes from the last
// requested sync anchor or the last returned sync anchor". So a request from
// an anchor older than the last one we built means that reply was lost: the
// feed reports a gap (WorkingSetChanges.Gap), with the lost reply's counts.
//
// W3 (a session killed after a rebase): rebase changes still pending when the
// process holding the session dies without Session.close. The feed persists
// what it still owes (metaFeedOwed); an open after a non-graceful exit
// reports it (Session.lostAtCrash, the open reply's feedLostAtCrash). A
// rebase reply lost after its drain is a W2 gap whose lost reply carried
// rebase changes (FeedGap.FromRebase).
//
// These only measure; nothing is redelivered (that is 147 stage 2).

import (
	"encoding/json"
	"os"
	"testing"
)

func feedFrom(t *testing.T, s *Session, batch int, from string) WorkingSetChanges {
	t.Helper()

	ch, err := s.workingSetChangesFrom(contextForTest(), batch, from)
	if err != nil {
		t.Fatal(err)
	}

	return ch
}

// W2: fileproviderd asks again from the anchor before a reply it never got.
func TestFeedGapReportedOnReAskFromOldAnchor(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)
	createFile(t, m, h, "root", "w2.txt", "x")
	s.doSnapshot("manual")

	from := s.workingSetAnchor()

	first := feedFrom(t, s, 0, from)
	if len(first.Added) == 0 || first.Gap != nil {
		t.Fatalf("setup: first reply %+v", first)
	}

	// The reply never reached fileproviderd: it asks from the old anchor.
	second := feedFrom(t, s, 0, from)
	if second.Gap == nil {
		t.Fatalf("re-ask from %s after a lost reply %s: no gap reported (%+v)", from, first.Anchor, second)
	}

	g := second.Gap
	if g.From != from || g.Built != first.Anchor || g.Updated != len(first.Added) || g.Removed != 0 || g.FromRebase != 0 {
		t.Fatalf("gap %+v, want from=%s built=%s updated=%d removed=0 fromRebase=0", *g, from, first.Anchor, len(first.Added))
	}

	// Acknowledged: asking from the newest anchor is no gap.
	if third := feedFrom(t, s, 0, second.Anchor); third.Gap != nil {
		t.Fatalf("ask from the current anchor %s reported a gap %+v", second.Anchor, *third.Gap)
	}
}

// No false hits on the normal path: every page asked from the anchor the
// previous page returned, then empty replies from the current anchor.
func TestFeedNoGapAcrossPagedRun(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	h, s := fakeSessionAt(t, m, fake, source, t.TempDir(), false)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		createFile(t, m, h, "root", n, n)
	}

	s.doSnapshot("manual")

	from := s.workingSetAnchor()
	pages := 0

	for {
		ch := feedFrom(t, s, 2, from)
		if ch.Gap != nil {
			t.Fatalf("page %d from %s: false gap %+v", pages+1, from, *ch.Gap)
		}

		pages++
		from = ch.Anchor

		if !ch.More {
			break
		}
	}

	if pages < 3 {
		t.Fatalf("setup: %d pages for 6 IDs at batch 2", pages)
	}

	for i := 0; i < 2; i++ {
		if ch := feedFrom(t, s, 2, from); ch.Gap != nil || len(ch.Added)+len(ch.Removed) != 0 {
			t.Fatalf("empty ask %d: %+v", i, ch)
		}
	}

	// A first ask with no anchor (initial enumeration) is never a gap.
	if ch := feedFrom(t, s, 2, ""); ch.Gap != nil {
		t.Fatalf("ask with no anchor: gap %+v", *ch.Gap)
	}
}

// W3 through a lost reply: the r/o appex rebases, builds the reply carrying
// an external deletion, and is killed before fileproviderd gets it. The next
// session sees the old anchor: a gap whose lost reply came from a rebase.
func TestFeedGapClassifiesLostRebaseReply(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	hb, sb := fakeSessionAt(t, m, fake, source, t.TempDir(), false)
	gone := createFile(t, m, hb, "root", "gone.txt", "x").ID
	sb.doSnapshot("seed")

	dirA := t.TempDir()
	ha, sa := fakeSessionAt(t, m, fake, source, dirA, true)
	enumerate(t, m, ha, "root")

	from := feedFrom(t, sa, 0, "").Anchor // drains A's own registration, if any

	call(t, m, map[string]any{"op": "item.delete", "handle": hb, "args": map[string]any{"itemID": gone}})
	sb.doSnapshot("delete")

	first := feedFrom(t, sa, 0, from)
	if len(first.Removed) != 1 || first.RebaseMarked != 1 || first.FromRebase != 1 {
		t.Fatalf("setup: rebase reply %+v, want 1 removed, rebaseMarked=1 fromRebase=1", first)
	}

	crash(t, m, ha)

	_, sa2 := fakeSessionAt(t, m, fake, source, dirA, true)

	ch := feedFrom(t, sa2, 0, from)
	if ch.Gap == nil {
		t.Fatalf("re-ask from %s after the crash: no gap (%+v)", from, ch)
	}

	if ch.Gap.Removed != 1 || ch.Gap.FromRebase != 1 || ch.Gap.Built != first.Anchor {
		t.Fatalf("gap %+v, want removed=1 fromRebase=1 built=%s", *ch.Gap, first.Anchor)
	}
}

// W3 pending: a rebase brings three external deletions, the feed pages them
// one at a time, and the session dies after the first page. The two still
// pending are reported by the next open as lost at a crash, as rebase
// changes.
func TestFeedOwedAtCrashIsReportedOnOpen(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)

	hb, sb := fakeSessionAt(t, m, fake, source, t.TempDir(), false)

	var ids []string
	for _, n := range []string{"x1", "x2", "x3"} {
		ids = append(ids, createFile(t, m, hb, "root", n, n).ID)
	}

	sb.doSnapshot("seed")

	dirA := t.TempDir()
	ha, sa := fakeSessionAt(t, m, fake, source, dirA, true)
	enumerate(t, m, ha, "root")

	from := feedFrom(t, sa, 0, "").Anchor

	for _, id := range ids {
		call(t, m, map[string]any{"op": "item.delete", "handle": hb, "args": map[string]any{"itemID": id}})
	}

	sb.doSnapshot("delete")

	first := feedFrom(t, sa, 1, from)
	if len(first.Removed) != 1 || !first.More || first.RebaseMarked != 3 {
		t.Fatalf("setup: first page %+v, want 1 removed, more, rebaseMarked=3", first)
	}

	crash(t, m, ha)

	_, sa2 := fakeSessionAt(t, m, fake, source, dirA, true)

	l := sa2.lostAtCrash
	if l == nil {
		t.Fatal("open after a crash with 2 rebase removals pending: nothing reported")
	}

	if l.Removed != 2 || l.Updated != 0 || l.FromRebase != 2 {
		t.Fatalf("lost at crash %+v, want removed=2 updated=0 fromRebase=2", *l)
	}
}

// A graceful close persists the pending sets (prompts/160): nothing is lost,
// so the next open reports nothing, and neither does a clean session.
func TestFeedOwedNotReportedAfterGracefulClose(t *testing.T) {
	m := NewManager()
	fake, source := seedFake(t)
	dir := t.TempDir()

	h, s := fakeSessionAt(t, m, fake, source, dir, false)
	createFile(t, m, h, "root", "g.txt", "g")
	s.doSnapshot("manual") // marks g.txt clean: owed

	closeGracefully(t, m, h)

	h2, s2 := fakeSessionAt(t, m, fake, source, dir, false)
	if s2.lostAtCrash != nil {
		t.Fatalf("graceful close reported as a crash loss: %+v", *s2.lostAtCrash)
	}

	// Delivered, then a crash: nothing was owed.
	if ch := feedFrom(t, s2, 0, s2.workingSetAnchor()); len(ch.Added) == 0 {
		t.Fatalf("setup: reloaded feed %+v", ch)
	}

	crash(t, m, h2)

	_, s3 := fakeSessionAt(t, m, fake, source, dir, false)
	if s3.lostAtCrash != nil {
		t.Fatalf("crash with nothing owed reported a loss: %+v", *s3.lostAtCrash)
	}
}

// The open reply carries the loss, through the real repo.open (fixture).
func TestRepoOpenReplyCarriesFeedLostAtCrash(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openAt(t, m, dir, true)

	s, ok := m.session(h)
	if !ok {
		t.Fatal("setup: no session")
	}

	s.markItemsChanged("i1", "i2")
	s.markItemsRemoved("i3")
	s.noteFromRebase("i3")
	crash(t, m, h)
	s.repo.Close(contextForTest()) //nolint:errcheck

	if s.prefetch != nil { // a dead process's file locks go with it
		s.prefetch.Close() //nolint:errcheck
	}

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": testSource, "stateDir": dir, "readOnly": true,
		},
	})

	var out struct {
		Lost *FeedLoss `json:"feedLostAtCrash"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if out.Lost == nil || *out.Lost != (FeedLoss{Updated: 2, Removed: 1, FromRebase: 1}) {
		t.Fatalf("feedLostAtCrash = %+v, want updated=2 removed=1 fromRebase=1", out.Lost)
	}
}
