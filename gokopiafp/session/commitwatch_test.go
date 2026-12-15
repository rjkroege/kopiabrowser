package session

// prompts/191 host check B: a commit whose storage only fails ends as a
// failed, retried attempt after the stall limit; a slow commit whose
// storage works is left alone.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/repo/logging"
	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

var kopiaRetryLog = logging.Module(kopiaRetryModule)

// logRetry logs a storage retry the way kopia's internal/retry does.
func logRetry(ctx context.Context, i int) {
	kopiaRetryLog(ctx).Debugf("got error %v when %v (#%v), sleeping for %v before retrying",
		errors.New(`Put "https://s3.example/b/p1": dial tcp 0.0.0.0:443: connect: connection refused`), "PutBlob(p1)", i, 10*time.Millisecond)
}

func TestStallWatchRuns(t *testing.T) {
	now := time.Unix(1000, 0)
	w := &stallWatch{limit: 3 * time.Minute, gap: 90 * time.Second, now: func() time.Time { return now }}

	feed := func() {
		w.Write([]byte("DEBUG got error boom when PutBlob(p1) (#3), sleeping for 1s before retrying\n")) //nolint:errcheck
	}

	if _, ok := w.stalled(); ok {
		t.Fatal("stalled before any failure")
	}

	w.Write([]byte("DEBUG wrote content abc\n")) //nolint:errcheck

	if _, ok := w.stalled(); ok {
		t.Fatal("an unrelated log line started a run")
	}

	for range 7 { // a failure every 30 s for 3 min
		feed()
		now = now.Add(30 * time.Second)
	}

	feed()

	msg, ok := w.stalled()
	if !ok || msg != "boom when PutBlob(p1) (#3)" {
		t.Fatalf("after 3.5 min of failures: stalled=%v msg=%q", ok, msg)
	}

	// A pause longer than the gap (a call went through) ends the run.
	now = now.Add(2 * time.Minute)
	if _, ok := w.stalled(); ok {
		t.Fatal("still stalled after a pause longer than the gap")
	}

	feed()
	now = now.Add(time.Minute)
	feed()

	if _, ok := w.stalled(); ok {
		t.Fatal("a new run of 1 min counted as stalled")
	}
}

// stallRepo fails storage on its first `stalls` commits: it logs kopia
// retries until its context ends, as a commit against an unreachable upload
// host does. Later commits go through.
type stallRepo struct {
	*flakyRepo
	stalls int
}

func (r *stallRepo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (gokopiafp.SnapshotResult, error) {
	r.mu.Lock()
	r.triggers = append(r.triggers, trigger)
	stall := len(r.triggers) <= r.stalls
	r.mu.Unlock()

	if !stall {
		return r.fakeRepo.CreateSnapshotHolding(ctx, st, source, trigger, rec, held)
	}

	for i := 0; ; i++ {
		logRetry(ctx, i)

		select {
		case <-ctx.Done():
			return gokopiafp.SnapshotResult{}, errors.Wrap(ctx.Err(), "error flushing writer")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestStalledCommitFailsAndRetries(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 0)

	repo := &stallRepo{flakyRepo: flaky, stalls: 1}
	s.repo = repo
	s.stallLimit = 150 * time.Millisecond
	s.stallGap = 100 * time.Millisecond

	editFile(t, m, h, "probe.txt")

	waitFor(t, "the edit committed after the stalled attempt", 5*time.Second, func() bool {
		return filesClean(s) && s.st.GetMeta(metaCommitFailure) == ""
	})

	if got := repo.calls(); strings.Join(got, ",") != "debounce,retry" {
		t.Errorf("commit triggers = %v, want [debounce retry]", got)
	}

	failed := eventsOfKind(drain(events), "snapshot.failed")
	if len(failed) != 1 {
		t.Fatalf("snapshot.failed events = %d, want 1", len(failed))
	}

	msg, _ := failed[0]["error"].(string)
	if !strings.Contains(msg, "repository storage failing") || !strings.Contains(msg, "connection refused") {
		t.Errorf("snapshot.failed error = %q, want the stall and the last storage error", msg)
	}

	if failed[0]["attempts"] != float64(1) || failed[0]["gaveUp"] != false {
		t.Errorf("snapshot.failed = %v, want attempts=1 gaveUp=false", failed[0])
	}
}

// slowRepo takes a while to commit but logs no storage failures.
type slowRepo struct {
	*flakyRepo
	delay time.Duration
}

func (r *slowRepo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (gokopiafp.SnapshotResult, error) {
	select {
	case <-ctx.Done():
		return gokopiafp.SnapshotResult{}, ctx.Err()
	case <-time.After(r.delay):
	}

	return r.flakyRepo.CreateSnapshotHolding(ctx, st, source, trigger, rec, held)
}

func TestSlowWorkingCommitNotCut(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 0)

	s.repo = &slowRepo{flakyRepo: flaky, delay: 600 * time.Millisecond}
	s.stallLimit = 100 * time.Millisecond
	s.stallGap = 50 * time.Millisecond

	editFile(t, m, h, "probe.txt")

	waitFor(t, "the slow edit committed", 5*time.Second, func() bool { return filesClean(s) })

	if failed := eventsOfKind(drain(events), "snapshot.failed"); len(failed) != 0 {
		t.Errorf("snapshot.failed events = %v, want none", failed)
	}

	if got := flaky.calls(); strings.Join(got, ",") != "debounce" {
		t.Errorf("commit triggers = %v, want [debounce]", got)
	}
}
