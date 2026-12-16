package session

// prompts/191: a failed commit is retried (4 min, then every 30 min; short
// timings here) until it succeeds or the user stops uploads; commits and
// reads follow the network state net.state reports.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// noRetry adapts a fire callback that reports nothing.
func noRetry(f func(string)) func(string) fireOutcome {
	return func(trigger string) fireOutcome {
		f(trigger)
		return fireOutcome{}
	}
}

// flakyRepo fails the first `fails` commits with err, and records each
// commit's trigger.
type flakyRepo struct {
	*fakeRepo

	mu       sync.Mutex
	fails    int
	err      error
	triggers []string
}

func (f *flakyRepo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, r *stats.Recorder, held map[string]bool) (gokopiafp.SnapshotResult, error) {
	f.mu.Lock()
	f.triggers = append(f.triggers, trigger)
	fail := len(f.triggers) <= f.fails
	f.mu.Unlock()

	if fail {
		return gokopiafp.SnapshotResult{}, f.err
	}

	return f.fakeRepo.CreateSnapshotHolding(ctx, st, source, trigger, r, held)
}

func (f *flakyRepo) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.triggers...)
}

func (f *flakyRepo) setFails(n int) {
	f.mu.Lock()
	f.fails = n
	f.mu.Unlock()
}

// testDebounce is short timings for these tests.
var testDebounce = debounceConfig{
	quiet:             20 * time.Millisecond,
	maxLatency:        time.Second,
	slowQuiet:         400 * time.Millisecond,
	slowLatencyFactor: 2,
	settle:            30 * time.Millisecond,
}

// retrySession is a fake session whose commits fail `fails` times, with
// short debounce and backoff timings, wired to m's network state. Events go
// to the returned channel.
func retrySession(t *testing.T, m *Manager, fails int, retry ...time.Duration) (*Session, uint64, *flakyRepo, <-chan string) {
	t.Helper()

	events := make(chan string, 256)
	m.SetEventSink(func(e string) {
		select {
		case events <- e:
		default:
		}
	})

	h, fake := newFakeSession(t, m)
	s, _ := m.session(h)

	flaky := &flakyRepo{fakeRepo: fake, fails: fails, err: errors.New("dial tcp: lookup repo.example: no such host")}
	s.repo = flaky
	s.net = &m.net

	if len(retry) == 0 {
		retry = []time.Duration{30 * time.Millisecond, 30 * time.Millisecond, 30 * time.Millisecond}
	}

	s.retry = retry

	old := s.deb
	s.deb = newDebouncerConfig(testDebounce, s.doSnapshot)
	old.flushAndClose()

	return s, h, flaky, events
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %s", what)
}

// drain returns the events received so far.
func drain(events <-chan string) []string {
	var out []string

	for {
		select {
		case e := <-events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func eventsOfKind(evs []string, kind string) []map[string]any {
	var out []map[string]any

	for _, e := range evs {
		var obj map[string]any
		if json.Unmarshal([]byte(e), &obj) == nil && obj["kind"] == kind {
			out = append(out, obj)
		}
	}

	return out
}

// filesClean: no item but the root is dirty. The fake repository leaves
// the root dirty after a commit.
func filesClean(s *Session) bool {
	for _, id := range s.dirtyItemIDs() {
		if id != store.RootID {
			return false
		}
	}

	return true
}

func failureMeta(t *testing.T, s *Session) commitFailure {
	t.Helper()

	f, _ := s.commitFailure()

	return f
}

// A debounce commit that fails commits on its own at a later retry, with no
// new edit.
func TestFailedCommitRetriesWithoutNewEdit(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 2)

	editFile(t, m, h, "probe.txt")

	waitFor(t, "the edit committed", 3*time.Second, func() bool { return filesClean(s) && s.st.GetMeta(metaCommitFailure) == "" })

	if got := flaky.calls(); strings.Join(got, ",") != "debounce,retry,retry" {
		t.Errorf("commit triggers = %v, want [debounce retry retry]", got)
	}

	if v := s.st.GetMeta(metaCommitFailure); v != "" {
		t.Errorf("commitFailure after a success = %q, want cleared", v)
	}

	failed := eventsOfKind(drain(events), "snapshot.failed")
	if len(failed) != 2 {
		t.Fatalf("snapshot.failed events = %d, want 2", len(failed))
	}

	if failed[0]["attempts"] != float64(1) || failed[0]["nextRetryIn"] != "30ms" {
		t.Errorf("first snapshot.failed = %v, want attempts=1 nextRetryIn=30ms", failed[0])
	}

	if failed[1]["attempts"] != float64(2) {
		t.Errorf("second snapshot.failed attempts = %v, want 2", failed[1]["attempts"])
	}
}

// uploadStates is the sequence of upload.state states emitted.
func uploadStates(evs []string) []string {
	var out []string
	for _, e := range eventsOfKind(evs, "upload.state") {
		out = append(out, e["state"].(string))
	}

	return out
}

// A failing commit is retried with no end: the first delay, then the last
// one repeated. The app hears failing once, then ok after the success.
func TestFailedCommitRetriesWithNoEnd(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 1000, 30*time.Millisecond, 50*time.Millisecond)

	editFile(t, m, h, "probe.txt")

	waitFor(t, "six attempts", 3*time.Second, func() bool { return len(flaky.calls()) >= 6 })

	failed := eventsOfKind(drain(events), "snapshot.failed")
	if len(failed) < 5 || failed[0]["nextRetryIn"] != "30ms" || failed[1]["nextRetryIn"] != "50ms" || failed[4]["nextRetryIn"] != "50ms" {
		t.Fatalf("snapshot.failed = %v, want nextRetryIn 30ms, then 50ms on and on", failed)
	}

	f := failureMeta(t, s)
	if f.Attempts < 5 || f.Since.IsZero() || !strings.Contains(f.Error, "no such host") || f.Stopped {
		t.Errorf("commitFailure = %+v, want the running sequence with the error", f)
	}

	flaky.setFails(0)
	waitFor(t, "the edit committed", 3*time.Second, func() bool { return filesClean(s) && s.st.GetMeta(metaCommitFailure) == "" })

	if got := uploadStates(drain(events)); len(got) == 0 || got[len(got)-1] != uploadOK {
		t.Errorf("upload.state after the success = %v, want it to end ok", got)
	}
}

// A new edit during the backoff replaces the retry with the normal quiet
// period and restarts the sequence.
func TestEditDuringBackoffRestartsSequence(t *testing.T) {
	m := NewManager()
	s, h, flaky, _ := retrySession(t, m, 1000, 500*time.Millisecond, 500*time.Millisecond, 500*time.Millisecond)

	editFile(t, m, h, "one.txt")
	waitFor(t, "the first attempt", 2*time.Second, func() bool { return len(flaky.calls()) == 1 })

	time.Sleep(30 * time.Millisecond)
	editFile(t, m, h, "two.txt")

	waitFor(t, "the edit's own debounce", 400*time.Millisecond, func() bool { return len(flaky.calls()) == 2 })

	if got := flaky.calls(); got[1] != "debounce" {
		t.Errorf("second commit trigger = %q, want debounce (the edit's quiet period, not the retry)", got[1])
	}

	waitFor(t, "the failure recorded", time.Second, func() bool { return failureMeta(t, s).Attempts == 1 })
}

// Errors with their own recovery and a closing session are not retried and
// leave no failure state. (Only-stuck records, the fourth case, need a
// record stuck past StuckRecordThreshold, which the fake can't make;
// retryable reads the same DirtyCountExcludingStuck as hasUncommittedEdits.)
func TestCommitFailedNotRetried(t *testing.T) {
	m := NewManager()
	s, h, _, events := retrySession(t, m, 0)

	ctx := context.Background()

	// Make an edit that stays dirty: the debounce can't run meanwhile.
	if err := s.deb.acquire(); err != nil {
		t.Fatal(err)
	}
	defer s.deb.release()

	editFile(t, m, h, "dirty.txt")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	for name, c := range map[string]struct {
		ctx context.Context
		err error
	}{
		"commits blocked": {ctx, errors.Wrap(ErrCommitsBlocked, "source")},
		"subpath gone":    {ctx, errors.Wrap(ErrSubpathGone, "slice")},
		"closing":         {cancelled, errors.New("upload aborted")},
		"canceled error":  {ctx, errors.Wrap(context.Canceled, "upload")},
	} {
		if o := s.commitFailed(c.ctx, "debounce", c.err); o.retryIn != 0 {
			t.Errorf("%s: retryIn = %v, want no retry", name, o.retryIn)
		}
	}

	if v := s.st.GetMeta(metaCommitFailure); v != "" {
		t.Errorf("commitFailure = %q after non-retryable failures, want none", v)
	}

	for _, st := range uploadStates(drain(events)) {
		if st != uploadOK {
			t.Errorf("upload.state %q after non-retryable failures, want none but ok", st)
		}
	}

	if o := s.commitFailed(ctx, "debounce", errors.New("transient")); o.retryIn != s.retry[0] {
		t.Errorf("retryable failure: retryIn = %v, want %v", o.retryIn, s.retry[0])
	}
}

// Offline, a debounce fire doesn't try and reports snapshot.waiting once;
// the network coming back commits after the settle delay with no new edit.
func TestOfflineWaitsThenNetworkBackCommits(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 0)

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": false}})

	editFile(t, m, h, "offline1.txt")
	time.Sleep(80 * time.Millisecond)
	editFile(t, m, h, "offline2.txt")
	time.Sleep(150 * time.Millisecond)

	if got := flaky.calls(); len(got) != 0 {
		t.Fatalf("commits while offline: %v, want none", got)
	}

	if filesClean(s) {
		t.Fatal("edits committed while offline")
	}

	evs := drain(events)
	if w := eventsOfKind(evs, "snapshot.waiting"); len(w) != 1 || w[0]["reason"] != "offline" {
		t.Errorf("snapshot.waiting events = %v, want exactly one with reason offline", w)
	}

	if f := eventsOfKind(evs, "snapshot.failed"); len(f) != 0 {
		t.Errorf("snapshot.failed while offline: %v", f)
	}

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": true}})

	waitFor(t, "the commit after the network came back", 2*time.Second, func() bool { return filesClean(s) && s.st.GetMeta(metaCommitFailure) == "" })

	if got := flaky.calls(); len(got) != 1 || got[0] != triggerNetwork {
		t.Errorf("commit triggers = %v, want [network]", got)
	}

	// A later offline period reports waiting again.
	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": false}})
	editFile(t, m, h, "offline3.txt")
	waitFor(t, "a second snapshot.waiting", time.Second, func() bool {
		return len(eventsOfKind(drain(events), "snapshot.waiting")) == 1
	})
}

// The user's stop holds new edits; macOS reporting the network back ends
// it and commits after the settle delay.
func TestNetworkBackClearsStop(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 1, time.Hour)

	editFile(t, m, h, "probe.txt")
	waitFor(t, "the failure", 3*time.Second, func() bool { return failureMeta(t, s).Attempts == 1 })

	call(t, m, map[string]any{"op": "snapshot.stop", "handle": h})

	editFile(t, m, h, "later.txt")
	time.Sleep(150 * time.Millisecond)

	if got := flaky.calls(); len(got) != 1 {
		t.Fatalf("commit triggers while stopped = %v, want only the first attempt", got)
	}

	if got := uploadStates(drain(events)); len(got) == 0 || got[len(got)-1] != uploadStopped {
		t.Errorf("upload.state = %v, want it to end stopped", got)
	}

	// A change that isn't offline → online leaves the stop.
	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": true, "expensive": true}})
	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": true}})

	if !s.uploadsStopped() {
		t.Fatal("a network change with no outage ended the stop")
	}

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": false}})
	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": true}})

	waitFor(t, "the commit after the network came back", 2*time.Second, func() bool { return filesClean(s) && s.st.GetMeta(metaCommitFailure) == "" })

	if got := flaky.calls(); got[len(got)-1] != triggerNetwork {
		t.Errorf("commit triggers = %v, want the last one network", got)
	}

	if s.commitFailing() != nil {
		t.Error("commitFailing() still set after a successful commit")
	}
}

// On an expensive network the quiet period is the longer one.
func TestExpensiveNetworkLengthensQuietPeriod(t *testing.T) {
	var (
		mu    sync.Mutex
		fired time.Time
	)

	d := newDebouncerConfig(testDebounce, noRetry(func(string) {
		mu.Lock()
		fired = time.Now()
		mu.Unlock()
	}))
	defer d.flushAndClose()

	d.setNetwork(true, true)

	start := time.Now()
	d.schedule()

	time.Sleep(200 * time.Millisecond)

	mu.Lock()
	early := !fired.IsZero()
	mu.Unlock()

	if early {
		t.Fatal("fired within 200ms on an expensive network; want the 400ms quiet period")
	}

	waitFor(t, "the slow-network fire", 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()

		return !fired.IsZero()
	})

	mu.Lock()
	defer mu.Unlock()

	if got := fired.Sub(start); got < testDebounce.slowQuiet {
		t.Errorf("fired after %v, want at least %v", got, testDebounce.slowQuiet)
	}
}

// The debouncer re-fires a failed commit with trigger "retry" on its own,
// and a success cancels nothing that isn't there.
func TestDebouncerArmsRetryFromOutcome(t *testing.T) {
	var (
		mu       sync.Mutex
		triggers []string
	)

	d := newDebouncerConfig(testDebounce, func(tr string) fireOutcome {
		mu.Lock()
		defer mu.Unlock()

		triggers = append(triggers, tr)
		if len(triggers) == 1 {
			return fireOutcome{ran: true, failed: true, retryIn: 20 * time.Millisecond}
		}

		return fireOutcome{ran: true}
	})
	defer d.flushAndClose()

	d.schedule()

	waitFor(t, "the retry", time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()

		return len(triggers) == 2
	})

	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	if strings.Join(triggers, ",") != "debounce,retry" {
		t.Errorf("triggers = %v, want [debounce retry]", triggers)
	}
}

// Offline, a read the caches can't answer fails at once as unreachable
// without asking the repository; what the cache holds is still served.
func TestOfflineReadsFailFast(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	id := committedFile(t, m, handle, "remote.txt", "remote bytes")

	s, _ := m.session(handle)
	s.net = &m.net

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": false}})

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": id, "offset": 0, "length": 6},
	}, CodeUnreachable)

	fake.mu.Lock()
	reads := fake.readFileCalls
	fake.mu.Unlock()

	if reads != 0 {
		t.Errorf("offline content.ensure read the repository %d times", reads)
	}

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": true}})
	call(t, m, map[string]any{"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": id, "offset": 0, "length": 6}})

	call(t, m, map[string]any{"op": "net.state", "args": map[string]any{"available": false}})
	call(t, m, map[string]any{"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": id, "offset": 0, "length": 6}}) // cached: served offline

	// A directory whose children were never listed can't be listed offline.
	root, _ := s.st.Get(store.RootID)
	root.EnumeratedObjectID = ""

	if _, err := s.registerBaseChildren(context.Background(), root, nil, nil); !errors.Is(err, errOffline) {
		t.Errorf("registerBaseChildren offline = %v, want errOffline", err)
	}
}

// repo.open's answer carries the failing sequence and the stop, both for
// an adopted session and for a fresh open of its store.
func TestOpenAnswerCarriesCommitFailing(t *testing.T) {
	m := NewManager()
	stateDir := t.TempDir()

	h := openSessionAt(t, m, stateDir)

	type answer struct {
		Handle        uint64         `json:"handle"`
		CommitFailing *commitFailure `json:"commitFailing"`
	}

	open := func() answer {
		res := call(t, m, map[string]any{"op": "repo.open", "args": map[string]any{
			"configPath": testConfig, "password": testPassword, "source": testSource, "stateDir": stateDir,
		}})

		var out answer
		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}

		return out
	}

	if a := open(); a.Handle != h || a.CommitFailing != nil {
		t.Fatalf("adopt of a healthy session: %+v, want handle %d and no commitFailing", a, h)
	}

	s, _ := m.session(h)

	f := commitFailure{Since: time.Now().UTC().Truncate(time.Second), Attempts: 2, Error: "x"}
	data, _ := json.Marshal(f)
	s.st.SetMeta(metaCommitFailure, string(data))

	if a := open(); a.CommitFailing == nil || a.CommitFailing.Attempts != 2 || a.CommitFailing.Stopped {
		t.Errorf("retrying: commitFailing = %+v, want %+v", a.CommitFailing, f)
	}

	f.Stopped = true
	data, _ = json.Marshal(f)
	s.st.SetMeta(metaCommitFailure, string(data))

	if a := open(); a.CommitFailing == nil || !a.CommitFailing.Stopped || !a.CommitFailing.Since.Equal(f.Since) {
		t.Errorf("stopped: commitFailing = %+v, want %+v", a.CommitFailing, f)
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": h})

	fresh := open()
	t.Cleanup(func() { call(t, m, map[string]any{"op": "repo.close", "handle": fresh.Handle}) })

	if fresh.Handle == h || fresh.CommitFailing == nil || !fresh.CommitFailing.Stopped {
		t.Errorf("fresh open of a stopped store: %+v, want a new handle with the stop", fresh)
	}

	// The stop outlives the reopen: the session doesn't commit on its own.
	if sf, _ := m.session(fresh.Handle); !sf.uploadsStopped() {
		t.Error("the stop did not outlive the reopen")
	}
}
