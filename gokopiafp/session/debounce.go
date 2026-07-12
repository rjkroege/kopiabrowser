package session

// Snapshot debounce (design.md Q7): after a burst of mutations the session
// takes a single snapshot once the tree has been quiet for a short period,
// with a hard cap so a steady trickle of edits still gets captured. The timer
// lives here in Go (per the Q2 op table); Swift just performs mutations.

import (
	"context"
	"sync"
	"time"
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
	closed     bool
	fire       func(trigger string)
	wg         sync.WaitGroup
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

// trigger runs the snapshot asynchronously unless one is already running.
func (d *debouncer) trigger(trigger string) {
	d.mu.Lock()

	if d.running || d.closed {
		d.mu.Unlock()
		return
	}

	d.running = true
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

	pending := !d.firstDirty.IsZero()
	d.mu.Unlock()

	d.wg.Wait() // let any running snapshot finish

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

	// Mark the push in flight so currently-dirty items report `uploading`
	// (P2 spinner), and tell Swift to re-fetch them so the spinner appears.
	s.uploading.Store(true)
	s.emit("snapshot.started", map[string]any{"trigger": trigger})

	defer func() {
		s.uploading.Store(false)
	}()

	ctx := context.Background()

	conflict := s.detectConflict(ctx)

	res, err := s.repo.CreateSnapshot(ctx, s.st, s.source, trigger, s.rec)
	if err != nil {
		s.rec.Event("snapshot", map[string]any{"trigger": trigger, "err": err.Error()})
		s.emit("snapshot.failed", map[string]any{"trigger": trigger, "error": err.Error()})

		return
	}

	if conflict {
		s.emit("conflict.detected", map[string]any{
			"manifest": res.Manifest.ID,
			"source":   res.Manifest.Source,
			"note":     "an external snapshot advanced the source while local edits were pending; kept both (last-writer-wins)",
		})
		s.rec.Event("conflict", map[string]any{"manifest": res.Manifest.ID, "trigger": trigger})
	}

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
