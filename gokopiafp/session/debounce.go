package session

// Snapshot debounce (design.md Q7): after a burst of mutations the session
// takes a single snapshot once the tree has been quiet for a short period,
// with a hard cap so a steady trickle of edits still gets captured. The timer
// lives here in Go (per the Q2 op table); Swift just performs mutations.

import (
	"context"
	"sync"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

const (
	defaultQuietPeriod = 30 * time.Second
	defaultMaxLatency  = 5 * time.Minute
)

type debouncer struct {
	mu         sync.Mutex
	quiet      time.Duration
	maxLatency time.Duration
	timer      *time.Timer
	firstDirty time.Time
	running    bool
	// pending records that a snapshot became due (a debounce timer fired, or a
	// mutation scheduled) while one was already in flight. A snapshot upload can
	// take minutes over a slow network; mutations made during that window must
	// not be lost. It is coalesced into a single follow-up snapshot when the
	// in-flight one finishes, no matter how many requests arrived meanwhile.
	pending bool
	closed  bool
	fire    func(trigger string)
	wg      sync.WaitGroup
}

func newDebouncer(quiet, maxLatency time.Duration, fire func(string)) *debouncer {
	return &debouncer{quiet: quiet, maxLatency: maxLatency, fire: fire}
}

// schedule (re)arms the debounce after a mutation. The snapshot fires when the
// tree has been quiet for `quiet`, but no later than `maxLatency` after the
// first mutation of the burst.
func (d *debouncer) schedule() {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return
	}

	d.armLocked()
}

// armLocked (re)arms the quiet/cap timer. The caller holds d.mu.
func (d *debouncer) armLocked() {
	now := time.Now()
	if d.firstDirty.IsZero() {
		d.firstDirty = now
	}

	deadline := now.Add(d.quiet)
	if capped := d.firstDirty.Add(d.maxLatency); capped.Before(deadline) {
		deadline = capped
	}

	delay := time.Until(deadline)
	if delay < 0 {
		delay = 0
	}

	if d.timer != nil {
		d.timer.Stop()
	}

	d.timer = time.AfterFunc(delay, func() { d.trigger("debounce") })
}

// trigger runs the snapshot asynchronously. If one is already running it does
// not drop the request: it records that a follow-up is due (coalescing any
// number of concurrent requests into one) and the completing goroutine re-arms
// the debounce so the newly-dirty items are captured. Without this, mutations
// made during a long in-flight upload would sit un-snapshotted — "not uploaded
// yet" forever — until the next mutation or an extension restart.
func (d *debouncer) trigger(trigger string) {
	d.mu.Lock()

	if d.closed {
		d.mu.Unlock()
		return
	}

	if d.running {
		d.pending = true
		d.mu.Unlock()

		return
	}

	d.running = true
	d.pending = false
	d.firstDirty = time.Time{}

	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}

	d.mu.Unlock()

	d.wg.Add(1)

	go func() {
		defer d.wg.Done()
		defer func() {
			d.mu.Lock()
			d.running = false

			// A snapshot became due while this one ran: re-arm so the coalesced
			// follow-up captures those mutations. doSnapshot no-ops when the store
			// is already clean, so a spurious re-arm is harmless.
			if d.pending && !d.closed {
				d.pending = false
				d.armLocked()
			}

			d.mu.Unlock()
		}()

		d.fire(trigger)
	}()
}

// flushAndClose stops the timer, waits for any in-flight snapshot, and takes a
// final synchronous snapshot if mutations are still pending (design Q7
// snapshot-on-shutdown). After this the debouncer ignores further schedules.
func (d *debouncer) flushAndClose() {
	d.mu.Lock()

	if d.closed {
		d.mu.Unlock()
		return
	}

	d.closed = true

	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}

	// Pending work is anything not yet captured: a scheduled-but-unfired burst
	// (firstDirty set) or a snapshot that came due while one was in flight.
	pending := !d.firstDirty.IsZero() || d.pending
	d.mu.Unlock()

	d.wg.Wait() // let any running snapshot finish (its re-arm is suppressed: closed)

	if pending {
		d.fire("shutdown")
	}
}

// doSnapshot is the debouncer's fire callback: it snapshots the dirty tree,
// surfacing conflicts (Q8) and emitting completion events.
func (s *Session) doSnapshot(trigger string) {
	if s.readOnly || s.st.DirtyCount() == 0 {
		return
	}

	// Items whose Finder badge changes across this push: dirty now (→ spinner),
	// clean when it completes (→ badge clears). Captured before the upload so the
	// SAME items can be re-reported as clean afterwards, even though they've left
	// the modified set by then.
	affected := s.dirtyItemIDs()

	// Mark the push in flight so currently-dirty items report `uploading`
	// (P2 spinner), and re-report them through the working-set change feed so
	// Finder re-reads them and the spinner appears.
	s.uploading.Store(true)
	s.markItemsChanged(affected...)
	s.emit("snapshot.started", map[string]any{"trigger": trigger})

	defer func() {
		s.uploading.Store(false)
	}()

	// Scope the upload to the session so close() can abort a wedged one.
	ctx := s.snapshotContext()

	conflict := s.detectConflict(ctx)

	res, err := s.repo.CreateSnapshot(ctx, s.st, s.source, trigger, s.rec)
	if err != nil {
		s.rec.Record(stats.SnapshotEvent{Trigger: trigger, Err: err.Error()})
		s.emit("snapshot.failed", map[string]any{"trigger": trigger, "error": err.Error()})

		return
	}

	if conflict {
		s.emit("conflict.detected", map[string]any{
			"manifest": res.Manifest.ID,
			"source":   res.Manifest.Source,
			"note":     "an external snapshot advanced the source while local edits were pending; kept both (last-writer-wins)",
		})
		s.rec.Record(stats.ConflictEvent{Manifest: res.Manifest.ID, Trigger: trigger})
	}

	// The push is done and the affected items are clean; re-report them so the
	// working-set change feed clears their "waiting to upload" badge / spinner.
	s.uploading.Store(false)
	s.markItemsChanged(affected...)

	s.emit("snapshot.completed", map[string]any{
		"manifest": res.Manifest.ID,
		"source":   res.Manifest.Source,
		"trigger":  trigger,
	})
}

// detectConflict reports whether the source's latest snapshot has advanced
// past the base this session snapshots against — i.e. another client wrote a
// snapshot while we held local edits (design Q8, last-writer-wins).
func (s *Session) detectConflict(ctx context.Context) bool {
	base := s.st.GetMeta("baseManifest")
	if base == "" {
		return false
	}

	latest, err := s.repo.LatestSnapshot(ctx, s.source)
	if err != nil {
		return false
	}

	return latest.ID != base
}
