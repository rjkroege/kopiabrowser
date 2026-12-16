package session

// A commit attempt that makes no progress is reported slow, and after a
// while ended as failed (prompts/191, plan of 2026-12-16).
//
// With the repository's upload host unreachable and the network up, a
// commit doesn't fail soon: each storage call is retried for about a
// minute, kopia carries on past failed writes, and a stuck DNS lookup can
// hold a call for minutes. A fixed deadline would also cut off a large
// upload that is working. So the attempt watches its own storage calls
// that complete (gokopiafp/observed.go) and measures how long it has gone
// without one:
//
//   - The Manager keeps a running average of the time between completed
//     blob writes (uploadPace): "how fast the network mostly is". Gaps of a
//     stalled stretch are left out, so a bad stretch can't widen the bound.
//   - The stall threshold is stallFactor × that average, at least minStall.
//     An attempt with no completed storage call for that long is slow: the
//     app says so (upload.state slow) until a call completes again.
//   - timeoutFactor × the threshold with no progress ends the attempt with
//     errUploadStalled, a failure like any other (retried, commitretry.go).
//
// The user's "Stop trying for now?" (snapshot.stop) ends a running attempt
// the same way, with errUploadsStopped.

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// errUploadStalled: the attempt was ended because no storage call
// completed for the timeout.
var errUploadStalled = errors.New("upload made no progress")

// errUploadsStopped: the user stopped uploads (snapshot.stop) while the
// attempt ran.
var errUploadsStopped = errors.New("uploads stopped by the user")

// watchConfig holds the progress watch's knobs. Tests shrink them.
type watchConfig struct {
	// defaultGap stands in for the average gap between blob writes until
	// one has been measured (and after a network change).
	defaultGap time.Duration
	// minStall is the least the stall threshold can be.
	minStall time.Duration
	// stallFactor × the average gap is the stall threshold.
	stallFactor int
	// timeoutFactor × the stall threshold with no progress ends the attempt.
	timeoutFactor int
	// tick is how often the watch checks.
	tick time.Duration
}

var defaultWatchConfig = watchConfig{
	defaultGap:    10 * time.Second,
	minStall:      2 * time.Minute,
	stallFactor:   20,
	timeoutFactor: 3,
	tick:          5 * time.Second,
}

func (s *Session) watchConfig() watchConfig {
	if s.watchCfg != nil {
		return *s.watchCfg
	}

	return defaultWatchConfig
}

// uploadPace is the running average of the time between completed blob
// writes, shared by the Manager's sessions (they share the network).
type uploadPace struct {
	mu  sync.Mutex
	avg time.Duration // 0: none measured
}

// paceWeight is the weight of a new gap in the average (1/paceWeight).
const paceWeight = 5

func (p *uploadPace) average(def time.Duration) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.avg == 0 {
		return def
	}

	return p.avg
}

func (p *uploadPace) add(gap time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.avg == 0 {
		p.avg = gap
		return
	}

	p.avg += (gap - p.avg) / paceWeight
}

// reset forgets the average: the network changed (net.state).
func (p *uploadPace) reset() {
	p.mu.Lock()
	p.avg = 0
	p.mu.Unlock()
}

// threshold is the stall threshold for the current average.
func (c watchConfig) threshold(p *uploadPace) time.Duration {
	t := p.average(c.defaultGap) * time.Duration(c.stallFactor)
	if t < c.minStall {
		t = c.minStall
	}

	return t
}

// uploadWatch is one attempt's view of its storage calls. It is the
// attempt's gokopiafp.StorageObserver.
type uploadWatch struct {
	cfg  watchConfig
	pace *uploadPace
	now  func() time.Time

	// onSlow is called with true when the attempt becomes slow and with
	// false when a storage call completes again. Not called under mu.
	onSlow func(slow bool, since time.Time)

	mu           sync.Mutex
	lastProgress time.Time // last completed storage call, or the start
	lastWrite    time.Time // last completed blob write; zero before one
	slow         bool
}

var _ gokopiafp.StorageObserver = (*uploadWatch)(nil)

func (w *uploadWatch) Wrote(int64) {
	now := w.now()
	threshold := w.cfg.threshold(w.pace)

	w.mu.Lock()
	if !w.lastWrite.IsZero() {
		if gap := now.Sub(w.lastWrite); !w.slow && gap < threshold {
			w.pace.add(gap)
		}
	}

	w.lastWrite = now
	resumed := w.progressLocked(now)
	w.mu.Unlock()

	if resumed {
		w.onSlow(false, time.Time{})
	}
}

func (w *uploadWatch) Answered() {
	now := w.now()

	w.mu.Lock()
	resumed := w.progressLocked(now)
	w.mu.Unlock()

	if resumed {
		w.onSlow(false, time.Time{})
	}
}

// progressLocked notes progress; it reports whether that ends a slow
// stretch.
func (w *uploadWatch) progressLocked(now time.Time) bool {
	w.lastProgress = now
	if !w.slow {
		return false
	}

	w.slow = false

	return true
}

// check looks at the time without progress: it reports a slow stretch that
// starts now (with when the progress stopped) and whether the attempt has
// timed out.
func (w *uploadWatch) check() (becameSlow bool, since time.Time, idle, timeout time.Duration) {
	now := w.now()
	threshold := w.cfg.threshold(w.pace)
	timeout = threshold * time.Duration(w.cfg.timeoutFactor)

	w.mu.Lock()
	defer w.mu.Unlock()

	idle = now.Sub(w.lastProgress)
	if idle >= threshold && !w.slow {
		w.slow = true
		becameSlow = true
	}

	return becameSlow, w.lastProgress, idle, timeout
}

// pace is the Manager's average, or the session's own without a Manager.
func (s *Session) uploadPace() *uploadPace {
	if s.pace != nil {
		return s.pace
	}

	s.paceOnce.Do(func() { s.ownPace = &uploadPace{} })

	return s.ownPace
}

// watchUpload returns the context for one commit attempt, which reports
// the attempt's storage calls to a watch, and a func to call with the
// attempt's error when it returns. The watch reports a slow stretch
// (upload.state slow) and ends the attempt once it has made no progress
// for the timeout; snapshot.stop ends it too. end returns errUploadStalled
// or errUploadsStopped in place of the cancellation they cause.
func (s *Session) watchUpload(parent context.Context) (context.Context, func(error) error) {
	cfg := s.watchConfig()
	w := &uploadWatch{cfg: cfg, pace: s.uploadPace(), now: time.Now}
	w.lastProgress = w.now()
	w.onSlow = func(slow bool, since time.Time) { s.setSlow(slow, since) }

	ctx, cancel := context.WithCancelCause(gokopiafp.WithStorageObserver(parent, w))
	s.setAttemptCancel(cancel)

	done := make(chan struct{})

	go func() {
		t := time.NewTicker(cfg.tick)
		defer t.Stop()

		for {
			select {
			case <-done:
				return
			case <-t.C:
				becameSlow, since, idle, timeout := w.check()
				if becameSlow {
					log.Printf("[%s] snapshot: no repository progress for %v; the upload is slow", tag, idle.Round(time.Second))
					s.setSlow(true, since)
				}

				if idle >= timeout {
					cancel(errors.Wrapf(errUploadStalled, "no repository storage call completed for %v (limit %v)",
						idle.Round(time.Second), timeout.Round(time.Second)))

					return
				}
			}
		}
	}()

	return ctx, func(err error) error {
		close(done)
		s.setAttemptCancel(nil)
		s.clearSlow()

		cause := context.Cause(ctx)
		cancel(nil)

		if err != nil && parent.Err() == nil &&
			(errors.Is(cause, errUploadStalled) || errors.Is(cause, errUploadsStopped)) {
			return cause
		}

		return err
	}
}

// setAttemptCancel records how to end the running attempt (nil: none).
func (s *Session) setAttemptCancel(c context.CancelCauseFunc) {
	s.muUpload.Lock()
	s.attemptCancel = c
	s.muUpload.Unlock()
}

// cancelAttempt ends the running attempt, if any, with cause.
func (s *Session) cancelAttempt(cause error) bool {
	s.muUpload.Lock()
	c := s.attemptCancel
	s.muUpload.Unlock()

	if c == nil {
		return false
	}

	c(cause)

	return true
}

// setSlow records a slow stretch of the running attempt (or its end) and
// tells the app.
func (s *Session) setSlow(slow bool, since time.Time) {
	s.muUpload.Lock()
	s.slow = slow
	s.slowSince = since
	s.muUpload.Unlock()

	if !slow {
		log.Printf("[%s] snapshot: repository progress again", tag)
	}

	s.publishUploadState()
}

// clearSlow drops the slow flag when an attempt ends, without telling the
// app: the attempt's outcome (commitFailed / commitSucceeded) does.
func (s *Session) clearSlow() {
	s.muUpload.Lock()
	s.slow = false
	s.muUpload.Unlock()
}

// errReadStalled: a rebase's or poll's storage reads were ended because no
// storage call completed for the stall threshold.
var errReadStalled = errors.New("repository reads made no progress")

// watchRead bounds the storage reads of a rebase or poll (prompts/191).
// They hold the commit slot, so a stall there held up the commit's retries
// and the user's "Try again now" (host, 2026-12-16: a rebase sat in
// repo.Refresh for 8 min). No completed storage call for the stall
// threshold cancels the returned context; nothing is shown to the user, and
// the next rebase or poll tries again. end returns errReadStalled in place
// of the cancellation it caused. prompts/195 moves these reads out of the
// slot instead.
func (s *Session) watchRead(parent context.Context, what string) (context.Context, func(error) error) {
	cfg := s.watchConfig()
	pace := s.uploadPace()
	w := &readWatch{last: time.Now()}

	ctx, cancel := context.WithCancelCause(gokopiafp.WithStorageObserver(parent, w))
	done := make(chan struct{})

	go func() {
		t := time.NewTicker(cfg.tick)
		defer t.Stop()

		for {
			select {
			case <-done:
				return
			case <-t.C:
				limit := cfg.threshold(pace)
				if idle := w.idle(); idle >= limit {
					log.Printf("[%s] %s: no repository progress for %v; giving up until the next one", tag, what, idle.Round(time.Second))
					cancel(errors.Wrapf(errReadStalled, "%s: no repository storage call completed for %v (limit %v)",
						what, idle.Round(time.Second), limit.Round(time.Second)))

					return
				}
			}
		}
	}()

	return ctx, func(err error) error {
		close(done)

		cause := context.Cause(ctx)
		cancel(nil)

		if err != nil && parent.Err() == nil && errors.Is(cause, errReadStalled) {
			return cause
		}

		return err
	}
}

// readWatch is a rebase's or poll's gokopiafp.StorageObserver: any
// completed call is progress. Writes don't feed the upload pace.
type readWatch struct {
	mu   sync.Mutex
	last time.Time
}

var _ gokopiafp.StorageObserver = (*readWatch)(nil)

func (w *readWatch) Wrote(int64) { w.progress() }
func (w *readWatch) Answered()   { w.progress() }

func (w *readWatch) progress() {
	w.mu.Lock()
	w.last = time.Now()
	w.mu.Unlock()
}

func (w *readWatch) idle() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()

	return time.Since(w.last)
}
