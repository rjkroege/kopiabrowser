package session

// A failed commit is retried, and commits and reads follow the network
// state (prompts/191).
//
//   - Retry: a commit that fails with the network up is retried 4 minutes
//     later, then every 30 minutes, with no end (retryDelays: the last
//     delay repeats). A new edit's debounce, Snapshot Now and the network
//     coming back start the sequence again. An attempt with no progress
//     ends as a failure too (uploadwatch.go).
//   - Stop: the app's "Stop trying for now?" (snapshot.stop) ends a running
//     attempt and stops all commits but a manual one ("Try again now",
//     Snapshot Now) until that one, or macOS reporting the network back,
//     clears it. New edits stay on this Mac meanwhile.
//   - State: the store meta commitFailure records the failing sequence and
//     the stop, so they survive a writer restart and repo.open reports
//     them. Go tells the app with upload.state {ok, failing, slow,
//     stopped} whenever a session's state changes; snapshot.failed carries
//     attempts and nextRetryIn for the log.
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

// defaultRetryDelays are the waits before each retry of a failed commit;
// the last one repeats with no end.
var defaultRetryDelays = []time.Duration{4 * time.Minute, 30 * time.Minute}

// Upload states the app shows (upload.state).
const (
	uploadOK      = "ok"
	uploadFailing = "failing"
	uploadSlow    = "slow"
	uploadStopped = "stopped"
)

// metaCommitFailure holds the JSON commitFailure of the failing commit
// sequence, or "" after a success.
const metaCommitFailure = "commitFailure"

// maxFailureError bounds the error text kept in the store and shown in the
// app.
const maxFailureError = 400

// errOffline: a read needs the repository and the network is down.
var errOffline = errors.New("no network: this content is not on this Mac")

// commitFailure is the state of a failing commit sequence, and the user's
// stop.
type commitFailure struct {
	// Since is the first failure since the last successful commit (or when
	// the user stopped uploads, if nothing failed).
	Since time.Time `json:"since"`
	// LastAt is the latest failure.
	LastAt time.Time `json:"lastAt,omitzero"`
	// Attempts counts the failures of the current sequence: 1 for the
	// attempt that started it (an edit's debounce, the network coming
	// back, a manual Snapshot Now), plus one per failed retry. 0: nothing
	// failed (only Stopped).
	Attempts int    `json:"attempts"`
	Error    string `json:"error,omitempty"`
	// Stopped: the user stopped uploads; nothing commits on its own until
	// a manual commit or the network coming back.
	Stopped bool `json:"stopped,omitempty"`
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

	// Another network, another pace (uploadwatch.go).
	m.pace.reset()

	back := wasOffline && a.Available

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

		// macOS says the network is back: the user's stop ends, and the
		// debouncer (applyNet) tries the waiting edits after a minute.
		if back {
			s.clearStop("the network came back")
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

// retryDelay is the wait before the retry after the attempts-th failure:
// the session's schedule, whose last delay repeats.
func (s *Session) retryDelay(attempts int) time.Duration {
	delays := defaultRetryDelays
	if s.retry != nil {
		delays = s.retry
	}

	return delays[min(max(attempts, 1), len(delays))-1]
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

// setCommitFailure records f, or clears it (nil).
func (s *Session) setCommitFailure(f *commitFailure) {
	if f == nil {
		s.st.SetMeta(metaCommitFailure, "")
		return
	}

	if data, err := json.Marshal(f); err == nil {
		s.st.SetMeta(metaCommitFailure, string(data))
	}
}

// commitFailing is repo.open's answer: the failing sequence or the user's
// stop, else nil.
func (s *Session) commitFailing() *commitFailure {
	if f, ok := s.commitFailure(); ok {
		return &f
	}

	return nil
}

// uploadsStopped reports whether the user stopped uploads.
func (s *Session) uploadsStopped() bool {
	f, ok := s.commitFailure()

	return ok && f.Stopped
}

// stopUploads is the user's "Stop trying for now?": it records the stop,
// ends a running attempt and disarms the retry timer.
func (s *Session) stopUploads() {
	s.muFailure.Lock()
	f, ok := s.commitFailure()
	if !ok {
		f = commitFailure{Since: time.Now().UTC()}
	}

	f.Stopped = true
	s.setCommitFailure(&f)
	s.muFailure.Unlock()

	running := s.cancelAttempt(errUploadsStopped)
	s.deb.stopRetries()

	log.Printf("[%s] uploads stopped by the user (attempt running: %v); %d unsaved items stay on this Mac", tag, running, s.st.DirtyCount())
	s.publishUploadState()
}

// clearStop ends the user's stop (a manual commit, or the network back).
func (s *Session) clearStop(why string) {
	s.muFailure.Lock()
	f, ok := s.commitFailure()
	if !ok || !f.Stopped {
		s.muFailure.Unlock()
		return
	}

	f.Stopped = false
	if f.Attempts == 0 {
		s.setCommitFailure(nil)
	} else {
		s.setCommitFailure(&f)
	}
	s.muFailure.Unlock()

	log.Printf("[%s] uploads resume: %s", tag, why)
	s.publishUploadState()
}

// uploadState is what the app shows for the session: stopped, else slow,
// else failing, else ok; since and the error go with it.
func (s *Session) uploadState() (state string, since time.Time, errText string) {
	f, failing := s.commitFailure()

	s.muUpload.Lock()
	slow, slowSince := s.slow, s.slowSince
	s.muUpload.Unlock()

	switch {
	case failing && f.Stopped:
		return uploadStopped, f.Since, f.Error
	case slow:
		return uploadSlow, slowSince, ""
	case failing:
		return uploadFailing, f.Since, f.Error
	}

	return uploadOK, time.Time{}, ""
}

func (s *Session) uploadStateKey() string {
	state, since, errText := s.uploadState()

	return state + "|" + since.String() + "|" + errText
}

// baseUploadState records the state repo.open answers (commitFailing) as
// the one the app already has, so only a change from it is emitted.
func (s *Session) baseUploadState() {
	key := s.uploadStateKey()

	s.muUpload.Lock()
	s.lastUploadState = key
	s.muUpload.Unlock()
}

// publishUploadState emits upload.state when the session's state changed.
// Read-only sessions never commit and stay quiet.
func (s *Session) publishUploadState() {
	if s.readOnly || s.emit == nil {
		return
	}

	key := s.uploadStateKey()

	s.muUpload.Lock()
	same := key == s.lastUploadState
	s.lastUploadState = key
	s.muUpload.Unlock()

	if same {
		return
	}

	state, since, errText := s.uploadState()
	fields := map[string]any{"state": state}
	if !since.IsZero() {
		fields["since"] = since.UTC().Format(time.RFC3339)
	}

	if errText != "" {
		fields["error"] = errText
	}

	s.emit("upload.state", fields)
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
// trigger starts a new one. An attempt the user stopped isn't a failure.
func (s *Session) commitFailed(ctx context.Context, trigger string, err error) fireOutcome {
	if errors.Is(err, errUploadsStopped) {
		log.Printf("[%s] snapshot (trigger %s) ended: uploads stopped by the user", tag, trigger)
		s.publishUploadState()

		return fireOutcome{ran: true, stopped: true}
	}

	o := fireOutcome{ran: true, failed: true}
	fields := map[string]any{"trigger": trigger, "error": err.Error()}

	if s.retryable(ctx, err) {
		s.muFailure.Lock()
		prev, _ := s.commitFailure()
		now := time.Now().UTC()

		f := commitFailure{Since: prev.Since, LastAt: now, Attempts: 1, Error: truncate(err.Error(), maxFailureError), Stopped: prev.Stopped}
		if f.Since.IsZero() || prev.Attempts == 0 {
			f.Since = now
		}

		if trigger == triggerRetry {
			f.Attempts = prev.Attempts + 1
		}

		s.setCommitFailure(&f)
		s.muFailure.Unlock()

		fields["attempts"] = f.Attempts
		fields["since"] = f.Since.Format(time.RFC3339)

		if f.Stopped {
			o = fireOutcome{ran: true, stopped: true}
			log.Printf("[%s] snapshot failed (trigger %s, attempt %d); uploads are stopped, not retrying: %v", tag, trigger, f.Attempts, err)
		} else {
			o.retryIn = s.retryDelay(f.Attempts)
			fields["nextRetryIn"] = o.retryIn.String()
			log.Printf("[%s] snapshot failed (trigger %s, attempt %d); retrying in %v: %v", tag, trigger, f.Attempts, o.retryIn, err)
		}
	} else {
		log.Printf("[%s] snapshot failed (trigger %s), not retried: %v", tag, trigger, err)
	}

	if s.emit != nil {
		s.emit("snapshot.failed", fields)
	}

	s.publishUploadState()

	return o
}

// commitSucceeded ends a failing sequence. The user's stop, if any, stays:
// only a manual commit or the network coming back ends it.
func (s *Session) commitSucceeded() {
	s.muFailure.Lock()
	if f, ok := s.commitFailure(); ok {
		if f.Attempts > 0 {
			log.Printf("[%s] snapshot succeeded after %d failed attempts since %s", tag, f.Attempts, f.Since.Format(time.RFC3339))
		}

		if f.Stopped {
			s.setCommitFailure(&commitFailure{Since: f.Since, Stopped: true})
		} else {
			s.setCommitFailure(nil)
		}
	}
	s.muFailure.Unlock()

	s.publishUploadState()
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
