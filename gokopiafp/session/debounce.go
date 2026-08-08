package session

// Snapshot debounce (documents/design.md Q7): after a burst of mutations the session
// takes a single snapshot once the tree has been quiet for a short period,
// with a hard cap so a steady trickle of edits still gets captured. The timer
// lives here in Go (per the Q2 op table); Swift just performs mutations.
//
// All debounce state is owned by a single goroutine (run). Every external
// interaction — a mutation, a close request, an in-flight snapshot finishing —
// arrives as a message on a channel and is handled inside that goroutine's
// select loop, so nothing needs a mutex.

import (
	"context"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

const (
	defaultQuietPeriod = 30 * time.Second
	defaultMaxLatency  = 5 * time.Minute
)

type debouncer struct {
	quiet      time.Duration
	maxLatency time.Duration
	fire       func(trigger string)

	scheduleCh chan struct{}
	closeCh    chan struct{}
	fireDone   chan struct{}
	done       chan struct{} // closed by run() right before it returns

	// The fields below are touched only inside run() (and the helpers it
	// calls, arm/startFire) — never from another goroutine — so they need no
	// lock.
	timer      *time.Timer
	timerC     <-chan time.Time // nil while no timer is armed
	firstDirty time.Time
	running    bool
	// pending records that a snapshot became due (a debounce timer fired)
	// while one was already in flight. A snapshot upload can take minutes
	// over a slow network; mutations made during that window must not be
	// lost. It is coalesced into a single follow-up snapshot when the
	// in-flight one finishes, no matter how many timers fired meanwhile.
	pending bool
	closing bool
}

func newDebouncer(quiet, maxLatency time.Duration, fire func(string)) *debouncer {
	d := &debouncer{
		quiet:      quiet,
		maxLatency: maxLatency,
		fire:       fire,
		scheduleCh: make(chan struct{}),
		closeCh:    make(chan struct{}),
		fireDone:   make(chan struct{}),
		done:       make(chan struct{}),
	}

	go d.run()

	return d
}

// run is the debouncer: it owns every piece of debounce state and processes
// schedule/close requests and timer/fire-completion events one at a time.
func (d *debouncer) run() {
	defer close(d.done)

	for {
		select {
		case <-d.scheduleCh:
			if d.closing {
				continue
			}

			d.arm()

		case <-d.timerC:
			d.timerC = nil

			if d.running {
				d.pending = true
				continue
			}

			d.startFire("debounce")

		case <-d.fireDone:
			d.running = false

			if d.closing {
				// A snapshot became due while this one ran, or a burst was
				// scheduled but never fired: capture it before exiting.
				if !d.firstDirty.IsZero() || d.pending {
					d.fire("shutdown")
				}

				return
			}

			// A snapshot became due while this one ran: re-arm so the
			// coalesced follow-up captures those mutations. doSnapshot no-ops
			// when the store is already clean, so a spurious re-arm is
			// harmless.
			if d.pending {
				d.pending = false
				d.arm()
			}

		case <-d.closeCh:
			d.closing = true

			if d.timer != nil {
				d.timer.Stop()
				d.timerC = nil
			}

			if d.running {
				continue // finish up once fireDone arrives
			}

			if !d.firstDirty.IsZero() || d.pending {
				d.fire("shutdown")
			}

			return
		}
	}
}

// arm (re)arms the quiet/cap timer. The snapshot fires when the tree has been
// quiet for `quiet`, but no later than `maxLatency` after the first mutation
// of the burst. Called only from run().
func (d *debouncer) arm() {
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

	d.timer = time.NewTimer(delay)
	d.timerC = d.timer.C
}

// startFire runs the snapshot asynchronously so run() stays responsive to new
// schedules (and the close request) while an upload that can take minutes is
// in flight. Completion is reported back via fireDone, handled by run(). Called
// only from run().
func (d *debouncer) startFire(trigger string) {
	d.running = true
	d.pending = false
	d.firstDirty = time.Time{}

	go func() {
		d.fire(trigger)
		d.fireDone <- struct{}{}
	}()
}

// schedule (re)arms the debounce after a mutation. It never blocks: once
// run() has exited, done is closed and the send is skipped as a no-op.
func (d *debouncer) schedule() {
	select {
	case d.scheduleCh <- struct{}{}:
	case <-d.done:
	}
}

// flushAndClose stops the timer, waits for any in-flight snapshot, and takes a
// final synchronous snapshot if mutations are still pending (design Q7
// snapshot-on-shutdown). After this the debouncer ignores further schedules.
func (d *debouncer) flushAndClose() {
	select {
	case d.closeCh <- struct{}{}:
	case <-d.done:
		return // already closed
	}

	<-d.done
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
