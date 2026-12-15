package session

// A commit whose repository storage keeps failing ends as a failed attempt
// after stallLimit (prompts/191, host check B of 2026-12-15).
//
// With the upload host unreachable and the network up, every storage call
// fails, but slowly: kopia retries each call 10 times and minio retries each
// of those 10 times, about 51 s per call. kopia doesn't stop the upload at
// the first failure either (content waits in memory for a later flush), so
// a commit made of many writes ran 10-15 minutes without failing, and 191's
// retries and warning never started. A fixed deadline on the whole commit
// would also cut off a large upload that is working, so the limit counts
// only time during which storage has done nothing but fail: kopia logs each
// retry ("got error ... before retrying") through the commit's context, and
// a run of retries with no pause longer than stallGap that lasts stallLimit
// cancels the commit.

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/kopia/kopia/repo/logging"
	"github.com/pkg/errors"
)

// errStorageFailing: the commit was ended because repository storage had
// failed continuously for the stall limit.
var errStorageFailing = errors.New("repository storage failing")

const (
	defaultStallLimit = 3 * time.Minute
	// defaultStallGap: a pause this long between kopia retries ends a run of
	// failures (a call went through, or none was made). kopia sleeps at most
	// 32 s between retries of one call, and one attempt with minio's own
	// retries takes a few seconds.
	defaultStallGap = 90 * time.Second
	// kopiaRetryModule is the kopia logger module of internal/retry.
	kopiaRetryModule = "retry"
)

// stallWatch receives kopia's retry log and tracks the current run of
// storage failures.
type stallWatch struct {
	limit, gap time.Duration
	now        func() time.Time

	mu      sync.Mutex
	first   time.Time // start of the current run of failures
	last    time.Time // latest failure
	lastErr string
}

// Write takes one kopia log entry.
func (w *stallWatch) Write(p []byte) (int, error) {
	line := string(p)

	i := strings.Index(line, "got error ")
	if i < 0 || !strings.Contains(line, "before retrying") {
		return len(p), nil
	}

	msg := line[i+len("got error "):]
	if j := strings.Index(msg, ", sleeping for "); j >= 0 {
		msg = msg[:j]
	}

	now := w.now()

	w.mu.Lock()
	if w.first.IsZero() || now.Sub(w.last) > w.gap {
		w.first = now
	}

	w.last = now
	w.lastErr = strings.TrimSpace(msg)
	w.mu.Unlock()

	return len(p), nil
}

// stalled reports whether storage has failed with no pause for the limit,
// and the latest failure.
func (w *stallWatch) stalled() (string, bool) {
	now := w.now()

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.first.IsZero() || now.Sub(w.last) > w.gap {
		return "", false
	}

	return w.lastErr, now.Sub(w.first) >= w.limit
}

// stallLimits are the session's limit and gap; tests shorten them.
func (s *Session) stallLimits() (time.Duration, time.Duration) {
	limit, gap := defaultStallLimit, defaultStallGap
	if s.stallLimit > 0 {
		limit = s.stallLimit
	}

	if s.stallGap > 0 {
		gap = s.stallGap
	}

	return limit, gap
}

// watchStorage returns a context for one commit attempt that is cancelled
// once storage has failed for the stall limit, and a func to call with the
// attempt's error when it returns: it stops the watch and, when the watch
// ended the attempt, returns an errStorageFailing error in place of the
// cancellation, so the failure is retried like any other.
func (s *Session) watchStorage(parent context.Context) (context.Context, func(error) error) {
	limit, gap := s.stallLimits()
	w := &stallWatch{limit: limit, gap: gap, now: time.Now}

	toWatch := logging.ToWriter(w)
	ctx := logging.WithAdditionalLogger(parent, func(module string) logging.Logger {
		if module != kopiaRetryModule {
			return logging.NullLogger
		}

		return toWatch(module)
	})

	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})

	tick := min(limit/10, 5*time.Second)

	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()

		for {
			select {
			case <-done:
				return
			case <-t.C:
				if msg, ok := w.stalled(); ok {
					cancel(errors.Wrapf(errStorageFailing, "failed without a break for %v; last error: %s", limit, msg))
					return
				}
			}
		}
	}()

	return ctx, func(err error) error {
		close(done)

		cause := context.Cause(ctx)
		cancel(nil)

		if err != nil && parent.Err() == nil && errors.Is(cause, errStorageFailing) {
			return cause
		}

		return err
	}
}
