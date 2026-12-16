package session

// prompts/191: a rebase or poll whose storage calls stall is cut at the
// stall threshold, so it can't hold the commit slot (and the commit's
// retry) for long.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// hangReadRepo's Refresh and ListSnapshotManifests hang, with no storage
// call completing, until their context ends; as with the upload host
// unreachable.
type hangReadRepo struct {
	*flakyRepo
}

func (r *hangReadRepo) Refresh(ctx context.Context) error {
	<-ctx.Done()
	return errors.Wrap(context.Cause(ctx), "refreshing repository")
}

func (r *hangReadRepo) ListSnapshotManifests(ctx context.Context, source string) ([]gokopiafp.ManifestInfo, error) {
	<-ctx.Done()
	return nil, errors.Wrap(context.Cause(ctx), "listing snapshot manifests")
}

func hangReadSession(t *testing.T) (*Manager, *Session, uint64, *flakyRepo, <-chan string) {
	t.Helper()

	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 0)
	s.repo = &hangReadRepo{flakyRepo: flaky}
	cfg := testWatch
	s.watchCfg = &cfg

	return m, s, h, flaky, events
}

func TestStalledRebaseAndPollAreCut(t *testing.T) {
	_, s, _, _, _ := hangReadSession(t)

	for name, run := range map[string]func() error{
		"rebase": func() error { return s.rebaseToLatest(context.Background()) },
		"poll":   func() error { _, err := s.poll(context.Background()); return err },
	} {
		start := time.Now()
		err := run()

		if !errors.Is(err, errReadStalled) {
			t.Errorf("%s: err = %v, want errReadStalled", name, err)
		}

		// threshold 100ms (testWatch)
		if d := time.Since(start); d < 90*time.Millisecond || d > 2*time.Second {
			t.Errorf("%s: cut after %v, want ~100ms", name, d)
		}

		if err := s.deb.acquire(); err != nil {
			t.Fatalf("%s: slot not released: %v", name, err)
		}
		s.deb.release()
	}
}

// A caller's own cancellation stays a cancellation, not a stall.
func TestReadWatchKeepsCallersCancel(t *testing.T) {
	_, s, _, _, _ := hangReadSession(t)

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()

	err := s.rebaseToLatest(ctx)
	if errors.Is(err, errReadStalled) || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// A commit failure's retry is not held up past the stall threshold by a
// rebase stuck on the same storage (host, 2026-12-16).
func TestRetryNotHeldByStalledRebase(t *testing.T) {
	m := NewManager()
	s, h, flaky, events := retrySession(t, m, 1, 150*time.Millisecond)
	s.repo = &hangReadRepo{flakyRepo: flaky}
	cfg := testWatch
	cfg.minStall = 300 * time.Millisecond // threshold 300ms
	s.watchCfg = &cfg

	editFile(t, m, h, "probe.txt")
	waitFor(t, "the failure", 3*time.Second, func() bool { return failureMeta(t, s).Attempts == 1 })

	// A working-set feed's rebase takes the slot and stalls.
	go s.rebaseToLatest(context.Background()) //nolint:errcheck

	// Retry due 150ms after the failure; the rebase holds the slot ≤ 300ms.
	waitFor(t, "the retry's commit", 2*time.Second, func() bool { return filesClean(s) })

	if got := flaky.calls(); strings.Join(got, ",") != "debounce,retry" {
		t.Errorf("commit triggers = %v, want [debounce retry]", got)
	}

	drain(events)
}
