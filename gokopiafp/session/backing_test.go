package session

// prompts/075: a domain whose backing content left the repository is
// classified apart from a transient listing failure, and each transition is
// reported once.

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/object"
	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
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

// committedFile creates name in the session's root and commits it, so its
// record is clean and every read of it goes to the (fake) repository.
func committedFile(t *testing.T, m *Manager, handle uint64, name, content string) string {
	t.Helper()

	call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": name, "type": "f",
			"contentPath": writeTemp(t, content)}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	// Fake sessions are built without the prefetch cache repo.open opens;
	// content.ensure needs one.
	if sess, _ := m.session(handle); sess.prefetch == nil {
		pf, err := prefetch.Open(t.TempDir(), prefetch.DefaultWindow, prefetch.DefaultMaxFiles,
			prefetch.DefaultMaxConcurrentGrowth, sess.rec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { pf.Close() }) //nolint:errcheck
		sess.prefetch = pf
	}

	return enumerate(t, m, handle, "root")[name].ID
}

// blobGone is what kopia returns when an index still lists a content whose
// pack blob maintenance deleted (seen live, prompts/075 2026-11-05).
var blobGone = errors.Wrap(errors.Wrap(blob.ErrBlobNotFound,
	"failed to get blob with ID pb01"), "unexpected content error")

// prompts/075: maintenance moved the content to a new pack, so the read
// fails on the old blob, the index refresh finds the new one, and the
// retry succeeds. Neither read path may report the content gone.
func TestMissingBlobRefreshesIndexAndRetries(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	id := committedFile(t, m, handle, "moved.txt", "still here")

	for _, path := range []string{"read", "content.ensure"} {
		fake.mu.Lock()
		fake.readErr = blobGone
		fake.refreshes = 0
		fake.onRefresh = func(f *fakeRepo) { f.readErr = nil }
		fake.mu.Unlock()

		switch path {
		case "read":
			buf := make([]byte, 64)
			if n := m.Read(handle, id, 0, buf); string(buf[:max(n, 0)]) != "still here" {
				t.Errorf("read after a moved pack: n=%d %q", n, buf[:max(n, 0)])
			}
		case "content.ensure":
			if res := contentEnsure(t, m, handle, id, 0, 10); res.RegionEnd < 10 {
				t.Errorf("content.ensure after a moved pack: %+v", res)
			}
		}

		if fake.refreshes != 1 {
			t.Errorf("%s: want 1 index refresh, got %d", path, fake.refreshes)
		}
	}
}

// prompts/075: maintenance collected the content. The refresh doesn't bring
// it back, so the read is classified gone (read -6, content.ensure
// backing-gone), not as a transient I/O failure.
func TestMissingBlobAfterRefreshIsBackingGone(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	id := committedFile(t, m, handle, "collected.txt", "gone soon")

	fake.mu.Lock()
	fake.readErr = blobGone
	fake.mu.Unlock()

	if n := m.Read(handle, id, 0, make([]byte, 64)); n != ReadErrGone {
		t.Errorf("read: want ReadErrGone (%d), got %d", ReadErrGone, n)
	}

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": id, "offset": 0, "length": 9},
	}, CodeBackingGone)

	if fake.refreshes != 2 {
		t.Errorf("want one refresh per read path (2), got %d", fake.refreshes)
	}
}

// A read error that isn't a missing blob gets no refresh and stays a plain
// I/O failure: no guessing that content is gone.
func TestTransientReadErrorIsNotBackingGone(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	id := committedFile(t, m, handle, "flaky.txt", "flaky")

	fake.mu.Lock()
	fake.readErr = errors.New("dial tcp: i/o timeout")
	fake.mu.Unlock()

	if n := m.Read(handle, id, 0, make([]byte, 64)); n != ReadErrIO {
		t.Errorf("read: want ReadErrIO (%d), got %d", ReadErrIO, n)
	}

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": id, "offset": 0, "length": 5},
	}, CodeOpFailed)

	if fake.refreshes != 0 {
		t.Errorf("a transient error triggered %d index refreshes", fake.refreshes)
	}
}

// collected is what a commit returns once maintenance collected the contents
// its unchanged files point at (seen live, prompts/075 E2).
var collected = errors.Wrap(object.ErrObjectNotFound, "uploading")

func (f *fakeRepo) setCreateErr(err error) {
	f.mu.Lock()
	f.failCreateSnapshot = err
	f.mu.Unlock()
}

func (f *fakeRepo) creates() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.createCalls
}

func editFile(t *testing.T, m *Manager, handle uint64, name string) {
	t.Helper()

	call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": name, "type": "f",
			"contentPath": writeTemp(t, "edit")}})
}

// prompts/075 E2: every snapshot of the source deleted, then maintenance
// collected its contents. The commit fails on missing content, a listing
// confirms the source is gone, and commits are blocked: reported once, not
// retried by later flushes, lifted when the source has snapshots again.
func TestCollectedSourceBlocksCommits(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	committedFile(t, m, handle, "old.txt", "old")
	fake.cull(0)
	fake.setCreateErr(collected)
	editFile(t, m, handle, "after-gc.txt")

	callExpectError(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}}, CodeBackingGone)

	if !s.commitsBlocked() || !s.backingMissing() {
		t.Fatalf("want commits blocked and the source missing, got blocked=%v missing=%v",
			s.commitsBlocked(), s.backingMissing())
	}

	tried := fake.creates()

	// Neither a manual commit nor a debounce/shutdown flush tries again.
	callExpectError(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}}, CodeBackingGone)
	s.doSnapshot("shutdown")

	if n := fake.creates(); n != tried {
		t.Errorf("blocked commits still called CreateSnapshot: %d calls, want %d", n, tried)
	}

	if n := events.count("commit.blocked"); n != 1 {
		t.Errorf("commit.blocked emitted %d times, want 1", n)
	}

	if n := events.count("snapshot.failed"); n != 0 {
		t.Errorf("a blocked flush emitted snapshot.failed %d times", n)
	}

	// Another client snapshots the source again: the block lifts.
	fake.mu.Lock()
	fake.culled = map[string]bool{}
	fake.mu.Unlock()
	fake.setCreateErr(nil)

	if res := pollResult(t, m, handle); res.SourceMissing {
		t.Fatalf("source still missing after it came back: %+v", res)
	}

	if s.commitsBlocked() {
		t.Fatal("commits still blocked after the source came back")
	}

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})
}

// Missing content while the source still has snapshots isn't E2: the commit
// fails as usual and the next one tries again.
func TestMissingContentWithSourcePresentStaysRetryable(t *testing.T) {
	m := NewManager()
	events := captureEvents(m)
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	committedFile(t, m, handle, "old.txt", "old")
	fake.setCreateErr(collected)
	editFile(t, m, handle, "new.txt")

	callExpectError(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}}, CodeOpFailed)

	if s.commitsBlocked() || events.count("commit.blocked") != 0 {
		t.Fatal("commits blocked while the source still has snapshots")
	}
}

// A failed listing can't confirm the source is gone: nothing is blocked.
func TestMissingContentWithFailedListingStaysRetryable(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	committedFile(t, m, handle, "old.txt", "old")
	fake.setCreateErr(collected)
	fake.mu.Lock()
	fake.failList = errors.New("dial tcp: i/o timeout")
	fake.mu.Unlock()
	editFile(t, m, handle, "new.txt")

	callExpectError(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}}, CodeOpFailed)

	if s.commitsBlocked() || s.backingMissing() {
		t.Fatal("a failed listing blocked commits or marked the source missing")
	}
}

// A commit that fails on a missing pack blob refreshes the indexes and
// retries once, like a read (maintenance moved the content).
func TestCommitMissingBlobRefreshesAndRetries(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	committedFile(t, m, handle, "old.txt", "old")
	fake.setCreateErr(blobGone)
	fake.mu.Lock()
	fake.onRefresh = func(f *fakeRepo) { f.failCreateSnapshot = nil }
	fake.mu.Unlock()
	editFile(t, m, handle, "new.txt")

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	if fake.refreshes != 1 {
		t.Errorf("want one index refresh, got %d", fake.refreshes)
	}
}
