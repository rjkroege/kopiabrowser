package session

// A failed commit is retried, and commits and reads follow the network
// state (prompts/191).
//
//   - Retry: a debounce commit that fails with the network up is retried
//     retryDelays after each failure (1, 2 and 5 minutes). After the last
//     retry fails the session gives up: the app shows a warning with a
//     button that makes one more attempt (Snapshot Now), which starts the
//     sequence again, as do a new edit and the network coming back.
//   - State: the store meta commitFailure records the failing sequence, so
//     it survives a writer restart and repo.open reports it. Events:
//     snapshot.failed carries attempts, gaveUp and nextRetryIn.
//   - Network: the KopiaWriter runs an NWPathMonitor and reports it with
//     net.state. Offline, a debounce commit doesn't try (snapshot.waiting),
//     and a read that needs the repository fails at once (repo-unreachable,
//     .serverUnreachable in Swift) instead of after kopia's timeouts. On an
//     expensive network commits wait longer and the prefetch read-ahead is
//     off. Without net.state (an in-process Provider, tests) the network
//     counts as up and not expensive.

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
)

// defaultRetryDelays are the waits before each retry of a failed commit.
// The session gives up once the last one has failed too.
var defaultRetryDelays = []time.Duration{1 * time.Minute, 2 * time.Minute, 5 * time.Minute}

// metaCommitFailure holds the JSON commitFailure of the failing commit
// sequence, or "" after a success.
const metaCommitFailure = "commitFailure"

// maxFailureError bounds the error text kept in the store and shown in the
// app.
const maxFailureError = 400

// errOffline: a read needs the repository and the network is down.
var errOffline = errors.New("no network: this content is not on this Mac")

// commitFailure is the state of a failing commit sequence.
type commitFailure struct {
	// Since is the first failure since the last successful commit.
	Since time.Time `json:"since"`
	// LastAt is the latest failure.
	LastAt time.Time `json:"lastAt"`
	// Attempts counts the failures of the current sequence: 1 for the
	// attempt that started it (an edit's debounce, the network coming
	// back, a manual Snapshot Now), plus one per failed retry.
	Attempts int    `json:"attempts"`
	Error    string `json:"error"`
	// GaveUp: every retry failed; nothing is tried until an edit, the
	// network coming back, or Snapshot Now.
	GaveUp bool `json:"gaveUp"`
}

// netState is the network state net.state reported (zero value: up, not
// expensive).
type netState struct {
	offline     atomic.Bool
	expensive   atomic.Bool
	constrained atomic.Bool
}

func (n *netState) slow() bool { return n.expensive.Load() || n.constrained.Load() }

// offline reports whether the writer said the network is down.
func (s *Session) offline() bool {
	return s.net != nil && s.net.offline.Load()
}

// applyNet passes the current network state to the session's debouncer
// and prefetch cache.
func (s *Session) applyNet() {
	if s.net == nil {
		return
	}

	slow := s.net.slow()

	if s.prefetch != nil {
		s.prefetch.SetReadAhead(!slow)
	}

	if !s.readOnly {
		s.deb.setNetwork(!s.net.offline.Load(), slow)
	}
}

// opNetState backs net.state {available, expensive, constrained}: the
// KopiaWriter's NWPathMonitor reports every path change.
func (m *Manager) opNetState(args json.RawMessage) []byte {
	var a struct {
		Available   bool `json:"available"`
		Expensive   bool `json:"expensive"`
		Constrained bool `json:"constrained"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding net.state args: %v", err)
	}

	wasOffline := m.net.offline.Swap(!a.Available)
	wasExpensive := m.net.expensive.Swap(a.Expensive)
	wasConstrained := m.net.constrained.Swap(a.Constrained)

	if wasOffline == !a.Available && wasExpensive == a.Expensive && wasConstrained == a.Constrained {
		return okResponse(map[string]any{})
	}

	log.Printf("[%s] net.state: available=%v expensive=%v constrained=%v", tag, a.Available, a.Expensive, a.Constrained)

	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	// Outside m.mu: setNetwork waits for the debouncer, which may be
	// running a close flush.
	for _, s := range sessions {
		if a.Available {
			s.waitingOffline.Store(false)
		}

		s.applyNet()
	}

	return okResponse(map[string]any{})
}

// noteWaitingOffline reports once per offline period that the session's
// edits wait for the network.
func (s *Session) noteWaitingOffline(trigger string) {
	if !s.waitingOffline.CompareAndSwap(false, true) {
		return
	}

	n := s.st.DirtyCount()
	log.Printf("[%s] snapshot: no network; %d unsaved items wait on this Mac (trigger %s)", tag, n, trigger)

	if s.emit != nil {
		s.emit("snapshot.waiting", map[string]any{"reason": "offline", "trigger": trigger, "dirty": n})
	}
}

// retryDelays is the session's backoff schedule.
func (s *Session) retryDelays() []time.Duration {
	if s.retry != nil {
		return s.retry
	}

	return defaultRetryDelays
}

// commitFailure returns the failing sequence the store records, if any.
func (s *Session) commitFailure() (commitFailure, bool) {
	v := s.st.GetMeta(metaCommitFailure)
	if v == "" {
		return commitFailure{}, false
	}

	var f commitFailure
	if err := json.Unmarshal([]byte(v), &f); err != nil {
		log.Printf("[%s] dropping unreadable %s %q: %v", tag, metaCommitFailure, v, err)
		return commitFailure{}, false
	}

	return f, true
}

// commitFailing is repo.open's answer: the failing sequence, only once the
// session gave up (the app shows a warning then), else nil.
func (s *Session) commitFailing() *commitFailure {
	if f, ok := s.commitFailure(); ok && f.GaveUp {
		return &f
	}

	return nil
}

// retryable reports whether a failed commit is retried: not when its error
// has its own recovery (075 E2, 142), not when the session is closing, and
// not when only records stuck past StuckRecordThreshold are left (088),
// which would retry forever.
func (s *Session) retryable(ctx context.Context, err error) bool {
	switch {
	case errors.Is(err, ErrCommitsBlocked), errors.Is(err, ErrSubpathGone):
		return false
	case ctx.Err() != nil, errors.Is(err, context.Canceled):
		return false
	}

	return s.st.DirtyCountExcludingStuck(gokopiafp.StuckRecordThreshold, time.Now()) > 0
}

// commitFailed records a failed commit, emits snapshot.failed and returns
// the outcome for the debouncer. A retry continues the sequence; any other
// trigger starts a new one.
func (s *Session) commitFailed(ctx context.Context, trigger string, err error) fireOutcome {
	o := fireOutcome{ran: true, failed: true}
	fields := map[string]any{"trigger": trigger, "error": err.Error()}

	if s.retryable(ctx, err) {
		prev, _ := s.commitFailure()
		now := time.Now().UTC()

		f := commitFailure{Since: prev.Since, LastAt: now, Attempts: 1, Error: truncate(err.Error(), maxFailureError)}
		if f.Since.IsZero() {
			f.Since = now
		}

		if trigger == triggerRetry {
			f.Attempts = prev.Attempts + 1
		}

		delays := s.retryDelays()
		if f.Attempts <= len(delays) {
			o.retryIn = delays[f.Attempts-1]
		} else {
			f.GaveUp = true
		}

		if data, merr := json.Marshal(f); merr == nil {
			s.st.SetMeta(metaCommitFailure, string(data))
		}

		fields["attempts"] = f.Attempts
		fields["gaveUp"] = f.GaveUp
		fields["since"] = f.Since.Format(time.RFC3339)

		if o.retryIn > 0 {
			fields["nextRetryIn"] = o.retryIn.String()
			log.Printf("[%s] snapshot failed (trigger %s, attempt %d); retrying in %v: %v", tag, trigger, f.Attempts, o.retryIn, err)
		} else {
			log.Printf("[%s] snapshot failed (trigger %s, attempt %d); giving up until an edit, the network coming back or Snapshot Now: %v", tag, trigger, f.Attempts, err)
		}
	} else {
		log.Printf("[%s] snapshot failed (trigger %s), not retried: %v", tag, trigger, err)
	}

	if s.emit != nil {
		s.emit("snapshot.failed", fields)
	}

	return o
}

// commitSucceeded ends a failing sequence.
func (s *Session) commitSucceeded() {
	if f, ok := s.commitFailure(); ok {
		log.Printf("[%s] snapshot succeeded after %d failed attempts since %s", tag, f.Attempts, f.Since.Format(time.RFC3339))
		s.st.SetMeta(metaCommitFailure, "")
	}
}

func truncate(v string, n int) string {
	if len(v) <= n {
		return v
	}

	return v[:n] + "…"
}

// repoReader is the prefetch cache's view of the repository for a read:
// the repository itself, or offlineReader while the network is down, so a
// cache miss fails at once and the cache still serves what it holds.
func (s *Session) repoReader() prefetch.Reader {
	if s.offline() {
		return offlineReader{}
	}

	return s.repo
}

// offlineReader fails every repository read with errOffline. It has
// OpenFile, so the prefetch cache doesn't fall back to ReadFile per chunk.
type offlineReader struct{}

func (offlineReader) ReadFile(context.Context, []byte, int64, []byte) (int, error) {
	return 0, errOffline
}

func (offlineReader) OpenFile(context.Context, []byte) (io.ReadSeekCloser, error) {
	return nil, errOffline
}
