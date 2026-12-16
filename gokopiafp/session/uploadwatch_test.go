package session

// prompts/191 (plan of 2026-12-16): a commit attempt with no completed
// storage call is reported slow, and ended after the timeout; the user's
// stop ends it and holds new edits until "Try again now".

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// testWatch: threshold max(60ms, 20 × 5ms) = 100ms, timeout 300ms.
var testWatch = watchConfig{
	defaultGap:    5 * time.Millisecond,
	minStall:      60 * time.Millisecond,
	stallFactor:   20,
	timeoutFactor: 3,
	tick:          5 * time.Millisecond,
}

// hangRepo hangs its first `hangs` commits with no storage call completing
// until their context ends, as a commit to an unreachable upload host does.
// With progress set, a commit instead reports a completed blob write every
// 10 ms for `progress`, then commits.
type hangRepo struct {
	*flakyRepo
	hangs    int
	progress time.Duration
}

func (r *hangRepo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (gokopiafp.SnapshotResult, error) {
	r.mu.Lock()
	r.triggers = append(r.triggers, trigger)
	hang := len(r.triggers) <= r.hangs
	r.mu.Unlock()

	if hang {
		<-ctx.Done()
		return gokopiafp.SnapshotResult{}, errors.Wrap(context.Cause(ctx), "error flushing writer")
	}

	if o := gokopiafp.StorageObserverFrom(ctx); o != nil && r.progress > 0 {
		for end := time.Now().Add(r.progress); time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
			o.Wrote(1 << 20)
		}
	}

	return r.fakeRepo.CreateSnapshotHolding(ctx, st, source, trigger, rec, held)
}

func hangSession(t *testing.T, hangs int, progress time.Duration, retry ...time.Duration) (*Manager, *Session, uint64, *hangRepo, <-chan string) {
	t.Helper()

	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 0, retry...)

	repo := &hangRepo{flakyRepo: flaky, hangs: hangs, progress: progress}
	s.repo = repo
	cfg := testWatch
	s.watchCfg = &cfg

	return m, s, h, repo, events
}

// The watch's own arithmetic, on a fake clock: steady writes never flag;
// a stretch with no progress flags slow at the threshold and times out at
// timeoutFactor × it; a stalled gap is not averaged.
func TestUploadWatchSlowAndTimeout(t *testing.T) {
	now := time.Unix(0, 0)
	pace := &uploadPace{}
	w := &uploadWatch{cfg: testWatch, pace: pace, now: func() time.Time { return now }}
	w.lastProgress = now

	var (
		mu    sync.Mutex
		slows []bool
	)

	w.onSlow = func(slow bool, _ time.Time) {
		mu.Lock()
		slows = append(slows, slow)
		mu.Unlock()
	}

	for range 20 {
		now = now.Add(4 * time.Millisecond)
		w.Wrote(1)

		if became, _, _, _ := w.check(); became {
			t.Fatal("steady writes flagged slow")
		}
	}

	if avg := pace.average(time.Hour); avg != 4*time.Millisecond {
		t.Fatalf("average = %v, want 4ms", avg)
	}

	// Threshold max(60ms, 20 × 4ms) = 80ms, timeout 240ms.
	now = now.Add(79 * time.Millisecond)
	if became, _, _, _ := w.check(); became {
		t.Fatal("slow before the threshold")
	}

	now = now.Add(2 * time.Millisecond)
	became, since, idle, timeout := w.check()
	if !became || idle != 81*time.Millisecond || timeout != 240*time.Millisecond {
		t.Fatalf("at 81ms: became=%v idle=%v timeout=%v, want slow, 81ms, 240ms", became, idle, timeout)
	}

	if !since.Equal(now.Add(-81 * time.Millisecond)) {
		t.Errorf("slow since %v, want the last progress", since)
	}

	if became, _, _, _ := w.check(); became {
		t.Error("slow reported twice")
	}

	// The write that ends the stall: progress again, the gap not averaged.
	now = now.Add(100 * time.Millisecond)
	w.Wrote(1)

	if avg := pace.average(time.Hour); avg != 4*time.Millisecond {
		t.Errorf("average after a stalled gap = %v, want 4ms (gap not averaged)", avg)
	}

	mu.Lock()
	got := append([]bool(nil), slows...)
	mu.Unlock()

	if len(got) != 1 || got[0] {
		t.Errorf("onSlow calls = %v, want one (false) when progress resumed", got)
	}

	// Reads count as progress too.
	now = now.Add(70 * time.Millisecond)
	w.Answered()
	now = now.Add(70 * time.Millisecond)

	if became, _, _, _ := w.check(); became {
		t.Error("slow 70ms after a read")
	}

	pace.reset()
	if avg := pace.average(time.Second); avg != time.Second {
		t.Errorf("average after reset = %v, want the default", avg)
	}
}

// errorsOf is the error texts of snapshot.failed events.
func errorsOf(evs []string) []string {
	var out []string
	for _, e := range eventsOfKind(evs, "snapshot.failed") {
		msg, _ := e["error"].(string)
		out = append(out, msg)
	}

	return out
}

// A commit that keeps writing is never cut or flagged, however long it
// runs.
func TestProgressingAttemptNotCut(t *testing.T) {
	m, s, h, repo, events := hangSession(t, 0, 700*time.Millisecond)

	editFile(t, m, h, "probe.txt")

	waitFor(t, "the long commit", 5*time.Second, func() bool { return filesClean(s) })

	evs := drain(events)
	if f := errorsOf(evs); len(f) != 0 {
		t.Errorf("snapshot.failed = %v, want none", f)
	}

	for _, st := range uploadStates(evs) {
		if st == uploadSlow {
			t.Error("a progressing commit was reported slow")
		}
	}

	if got := repo.calls(); strings.Join(got, ",") != "debounce" {
		t.Errorf("commit triggers = %v, want [debounce]", got)
	}
}

// An attempt with no progress is reported slow, then ended as a failure
// (errUploadStalled) and retried; the retry commits.
func TestStalledAttemptFailsAndRetries(t *testing.T) {
	m, s, h, repo, events := hangSession(t, 1, 0)

	editFile(t, m, h, "probe.txt")

	waitFor(t, "the commit after the stalled attempt", 5*time.Second, func() bool {
		return filesClean(s) && s.st.GetMeta(metaCommitFailure) == ""
	})

	if got := repo.calls(); strings.Join(got, ",") != "debounce,retry" {
		t.Errorf("commit triggers = %v, want [debounce retry]", got)
	}

	evs := drain(events)

	f := errorsOf(evs)
	if len(f) != 1 || !strings.Contains(f[0], "upload made no progress") {
		t.Errorf("snapshot.failed = %v, want one for the stall", f)
	}

	if got := strings.Join(uploadStates(evs), ","); got != "slow,failing,ok" {
		t.Errorf("upload.state = %s, want slow,failing,ok", got)
	}
}

// Stop during a slow attempt ends it; new edits stay local; "Try again
// now" (a manual commit) clears the stop and commits.
func TestStopEndsSlowAttemptAndHoldsEdits(t *testing.T) {
	m, s, h, repo, events := hangSession(t, 1, 0)

	cfg := testWatch
	cfg.timeoutFactor = 1000 // the stall never times out in this test
	s.watchCfg = &cfg

	editFile(t, m, h, "probe.txt")

	waitFor(t, "slow", 3*time.Second, func() bool {
		s.muUpload.Lock()
		defer s.muUpload.Unlock()

		return s.slow
	})

	call(t, m, map[string]any{"op": "snapshot.stop", "handle": h})

	waitFor(t, "the attempt to end", 2*time.Second, func() bool { return s.deb.acquire() == nil })
	s.deb.release()

	editFile(t, m, h, "later.txt")
	time.Sleep(200 * time.Millisecond) // past the debounce and any retry

	if got := repo.calls(); len(got) != 1 {
		t.Fatalf("commit triggers after the stop = %v, want only the stopped attempt", got)
	}

	evs := drain(events)
	if f := errorsOf(evs); len(f) != 0 {
		t.Errorf("snapshot.failed = %v, want none (the user stopped it)", f)
	}

	if got := strings.Join(uploadStates(evs), ","); got != "slow,stopped" {
		t.Errorf("upload.state = %s, want slow,stopped", got)
	}

	if filesClean(s) {
		t.Fatal("edits committed while stopped")
	}

	call(t, m, map[string]any{"op": "snapshot.create", "handle": h})

	if !filesClean(s) || s.uploadsStopped() || s.st.GetMeta(metaCommitFailure) != "" {
		t.Errorf("after Try again now: clean=%v stopped=%v meta=%q", filesClean(s), s.uploadsStopped(), s.st.GetMeta(metaCommitFailure))
	}

	if got := uploadStates(drain(events)); len(got) == 0 || got[len(got)-1] != uploadOK {
		t.Errorf("upload.state after Try again now = %v, want ok", got)
	}
}

// Stop while waiting for a retry disarms it; the shutdown flush doesn't
// commit either.
func TestStopDisarmsRetry(t *testing.T) {
	m := NewManager()
	s, h, repo, _ := retrySession(t, m, 1, 100*time.Millisecond)

	editFile(t, m, h, "probe.txt")
	waitFor(t, "the failure", 3*time.Second, func() bool { return failureMeta(t, s).Attempts == 1 })

	call(t, m, map[string]any{"op": "snapshot.stop", "handle": h})
	time.Sleep(250 * time.Millisecond)

	s.deb.flushAndClose()

	if got := repo.calls(); len(got) != 1 {
		t.Errorf("commit triggers = %v, want only the failed attempt (no retry, no shutdown flush)", got)
	}

	if f := failureMeta(t, s); !f.Stopped || f.Attempts != 1 {
		t.Errorf("commitFailure = %+v, want stopped with the failure kept", f)
	}
}

// The app holds what repo.open answered: a healthy session's success emits
// no upload.state; one opened failing emits ok when it succeeds.
func TestUploadStateBaselineIsTheOpenAnswer(t *testing.T) {
	m := NewManager()
	s, _, _, events := retrySession(t, m, 0)

	s.commitSucceeded()

	if got := uploadStates(drain(events)); len(got) != 0 {
		t.Errorf("healthy session's success emitted upload.state %v, want none", got)
	}

	s.setCommitFailure(&commitFailure{Since: time.Now().UTC(), Attempts: 1, Error: "x"})
	s.baseUploadState() // a reopen: repo.open answered the failure

	s.commitSucceeded()

	if got := uploadStates(drain(events)); strings.Join(got, ",") != "ok" {
		t.Errorf("success after opening failing emitted %v, want [ok]", got)
	}
}
