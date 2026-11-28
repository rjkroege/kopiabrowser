package session

// Snapshot debounce (prompts/design.md Q7): after a burst of mutations the session
// takes a single snapshot once the tree has been quiet for a short period,
// with a hard cap so a steady trickle of edits still gets captured. The timer
// lives here in Go (per the Q2 op table); Swift just performs mutations.
//
// All debounce state is owned by a single goroutine (run). Every external
// interaction — a mutation, a close request, an in-flight snapshot finishing —
// arrives as a message on a channel and is handled inside that goroutine's
// select loop, so nothing needs a mutex.
//
// prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md
// generalizes this beyond debounce scheduling: acquire/release hand out the
// same single execution slot (running, below) to a manual "snapshot now"
// (opSnapshotCreate) and to poll/rebase (Session.poll/rebaseToLatest), so at
// most one of {debounce-fire, manual snapshot, rebase/poll} ever runs at a
// time per session — the fix for two concurrent CreateSnapshot calls (the
// debounce timer firing while a manual "Snapshot Now" is also in flight, or
// vice versa) each reading an overlapping-but-different dirty-state snapshot
// and racing to commit. Unlike a debounce-fire (which run() executes itself,
// asynchronously, reporting completion via fireDone), acquire/release don't
// run anything themselves — the caller does its own work after acquiring the
// slot and releases it when done; run() only ever grants one at a time.

import (
	"context"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

const (
	defaultQuietPeriod = 30 * time.Second
	defaultMaxLatency  = 5 * time.Minute
)

// errActorClosed is returned by acquire when the session is closing and will
// never grant the execution slot again.
var errActorClosed = errors.New("session actor closed")

type debouncer struct {
	quiet      time.Duration
	maxLatency time.Duration
	fire       func(trigger string)

	scheduleCh chan struct{}
	closeCh    chan struct{}
	fireDone   chan struct{}
	done       chan struct{} // closed by run() right before it returns

	// grantCh/releaseCh implement acquire/release (see package comment
	// above). grantCh carries a reply channel that run() closes to signal
	// the grant; releaseCh carries no data.
	grantCh   chan chan struct{}
	releaseCh chan struct{}

	// The fields below are touched only inside run() (and the helpers it
	// calls, arm/startFire) — never from another goroutine — so they need no
	// lock.
	timer      *time.Timer
	timerC     <-chan time.Time // nil while no timer is armed
	firstDirty time.Time
	running    bool
	closing    bool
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
		grantCh:    make(chan chan struct{}),
		releaseCh:  make(chan struct{}),
	}

	go d.run()

	return d
}

// run is the debouncer/actor: it owns every piece of debounce and
// execution-slot state and processes schedule/grant/release/close requests
// and timer/fire-completion events one at a time.
func (d *debouncer) run() {
	defer close(d.done)

	for {
		// grantCh/timerC are only listened to while the execution slot is
		// free and the actor isn't closing — the standard Go "nil channel
		// disables this select case" idiom. A caller blocked sending to
		// grantCh while busy simply waits until a release (or fireDone)
		// makes it free again; the debounce timer firing while busy is
		// handled the same way — its already-fired value just sits unread on
		// d.timerC until the next iteration where it's listened to again.
		var grantCh chan chan struct{}

		var timerC <-chan time.Time

		if !d.running && !d.closing {
			grantCh = d.grantCh
			timerC = d.timerC
		}

		select {
		case <-d.scheduleCh:
			if d.closing {
				continue
			}

			d.arm()

		case <-timerC:
			d.timerC = nil
			d.startFire("debounce")

		case reply := <-grantCh:
			d.running = true
			close(reply)

		case <-d.releaseCh:
			d.running = false
			d.afterSlotFreed()

			if d.closing {
				return
			}

		case <-d.fireDone:
			d.running = false
			d.afterSlotFreed()

			if d.closing {
				return
			}

		case <-d.closeCh:
			d.closing = true

			if d.timer != nil {
				d.timer.Stop()
				d.timerC = nil
			}

			if d.running {
				continue // finish up once fireDone/releaseCh arrives
			}

			if !d.firstDirty.IsZero() {
				d.fire("shutdown")
			}

			return
		}
	}
}

// afterSlotFreed runs whenever the execution slot becomes free (a
// debounce-fire completed, or a manual/rebase caller released it) and the
// actor is closing: captures anything still dirty before run() returns.
// (When not closing, nothing to do here: a debounce timer that became due
// while the slot was held is picked up automatically — its already-fired
// value just sits unread on d.timerC, which the top of the loop starts
// listening to again the moment the slot frees up. Called only from run().
func (d *debouncer) afterSlotFreed() {
	if !d.closing {
		return
	}

	// A snapshot became due while the slot was held (see above), or a burst
	// was scheduled but never fired: capture it before exiting.
	if !d.firstDirty.IsZero() {
		d.fire("shutdown")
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

// acquire blocks until the caller holds the actor's single execution slot —
// exclusive of a debounce-fire and of any other acquire()'d caller — or
// returns errActorClosed if the session is closing and will never grant it.
// Callers MUST call release() exactly once after a nil return, and must not
// call CreateSnapshot/rebase/poll against the session without holding it
// (prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md). A
// nil receiver (a Session constructed directly by a test, bypassing
// repo.open) is a no-op: nothing to gate.
func (d *debouncer) acquire() error {
	if d == nil {
		return nil
	}

	reply := make(chan struct{})

	select {
	case d.grantCh <- reply:
		<-reply // run() closes reply immediately after accepting the send
		return nil
	case <-d.done:
		return errActorClosed
	}
}

// release hands the execution slot back. No-op on a nil receiver or an
// already-closed actor, matching acquire.
func (d *debouncer) release() {
	if d == nil {
		return
	}

	select {
	case d.releaseCh <- struct{}{}:
	case <-d.done:
	}
}

// doSnapshot is the debouncer's fire callback: it snapshots the dirty tree,
// surfacing conflicts (Q8) and emitting completion events.
func (s *Session) doSnapshot(trigger string) {
	if s.readOnly || s.st.DirtyCount() == 0 {
		return
	}

	// prompts/075 E2: no commit can succeed; don't retry on every flush.
	if s.commitsBlocked() {
		return
	}

	// Large items still being written stay at their committed version
	// (hold.go, prompts/181). If nothing else changed, there's nothing to
	// commit yet; try again when the earliest hold expires.
	held := s.heldItems(trigger)
	if len(held) > 0 {
		defer s.armHoldWake(held)

		if s.onlyHeldModified(held) {
			return
		}
	}

	// Items whose Finder badge changes across this push: dirty now (→ spinner),
	// clean when it completes (→ badge clears). Captured before the upload so the
	// SAME items can be re-reported as clean afterwards, even though they've left
	// the modified set by then. A held item's badge doesn't change.
	affected := s.dirtyItemIDsExcept(gokopiafp.HeldSubtree(s.st, held))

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

	res, err := s.createSnapshotChecked(ctx, trigger, held)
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

	if latest.ID == base {
		return false
	}

	if s.subpath == "" {
		return true
	}

	return s.sliceMoved(ctx, base, latest)
}

// sliceMoved reports whether this subpath slice's subtree differs between
// the base manifest and latest (prompts/183). Sibling slices share one
// lineage (091), so a sibling's commit advances the source without touching
// this slice; that is not a conflict. When the answer can't be worked out
// (base aged out of the repository, slice missing from either manifest),
// it reports true, the full-source answer.
func (s *Session) sliceMoved(ctx context.Context, base string, latest gokopiafp.ManifestInfo) bool {
	baseInfo, err := s.repo.LoadManifestInfo(ctx, base)
	if err != nil {
		return true
	}

	was, err := sliceObjectID(ctx, s.repo, baseInfo.RootEntry, s.subpath)
	if err != nil {
		return true
	}

	now, err := sliceObjectID(ctx, s.repo, latest.RootEntry, s.subpath)
	if err != nil {
		return true
	}

	return was != now
}

func sliceObjectID(ctx context.Context, dl gokopiafp.DirLister, rootJSON []byte, subpath string) (string, error) {
	entryJSON, err := gokopiafp.DescendVia(ctx, dl, rootJSON, subpath)
	if err != nil {
		return "", err
	}

	de, err := gokopiafp.DecodeDirEntry(entryJSON)
	if err != nil {
		return "", err
	}

	return de.ObjectID.String(), nil
}
