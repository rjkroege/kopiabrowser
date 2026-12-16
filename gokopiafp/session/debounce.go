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
//
// prompts/191: a failed commit is retried. The fire reports a fireOutcome;
// a retryable failure carries the backoff delay (commitretry.go decides it)
// and run() re-arms the same single timer with trigger "retry". A new edit
// re-arms it with the normal quiet period, which restarts the sequence.
// The network state (net.state, from the KopiaWriter's NWPathMonitor)
// reaches run() too: offline, a fire doesn't try (doSnapshot); when the
// network comes back, a stalled commit fires after networkSettle; on an
// expensive network the quiet period and max latency are longer. While the
// user has stopped uploads (snapshot.stop), doSnapshot tries nothing and
// stopRetries disarms a pending retry.

import (
	"log"
	"time"

	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

const (
	defaultQuietPeriod = 30 * time.Second
	defaultMaxLatency  = 5 * time.Minute

	// prompts/191 knobs. On an expensive or constrained network (cellular,
	// a Personal Hotspot, Low Data Mode) a burst waits expensiveQuietPeriod
	// and the max latency is multiplied by expensiveLatencyFactor, so a
	// stream of edits makes fewer, larger commits.
	expensiveQuietPeriod   = 5 * time.Minute
	expensiveLatencyFactor = 2
	// networkSettle is how long after the network comes back a commit
	// that waited for it (or failed) is tried again, so the route can
	// settle first.
	networkSettle = time.Minute
)

// Snapshot triggers the debouncer itself fires with (prompts/191), besides
// "debounce" (a burst went quiet) and "shutdown" (the close flush).
const (
	triggerRetry   = "retry"   // a failed commit's backoff ran out
	triggerNetwork = "network" // the network came back
)

// errActorClosed is returned by acquire when the session is closing and will
// never grant the execution slot again.
var errActorClosed = errors.New("session actor closed")

// fireOutcome is what a commit attempt reports back to the debouncer
// (prompts/191). The zero value means "nothing to follow up".
type fireOutcome struct {
	// ran: a commit was attempted, or skipped for the network. A
	// release() from poll/rebase carries ran=false and changes nothing.
	ran bool
	// failed: the commit failed, so edits are left uncommitted.
	failed bool
	// retryIn > 0: try again after this long (backoff). 0 with failed
	// means no automatic retry: the error has its own recovery.
	retryIn time.Duration
	// offline: nothing was tried because the network is down; the edits
	// wait for it.
	offline bool
	// stopped: the user stopped uploads; the edits wait for a manual
	// commit or the network coming back.
	stopped bool
}

// netUpdate is a network state change passed to run().
type netUpdate struct {
	online bool
	slow   bool // expensive or constrained
}

// debounceConfig holds the debouncer's timings. Tests shrink them.
type debounceConfig struct {
	quiet      time.Duration
	maxLatency time.Duration
	// On an expensive network: the quiet period, and the max latency's
	// multiplier.
	slowQuiet         time.Duration
	slowLatencyFactor int
	// settle is the delay of the "network" fire after the network comes
	// back.
	settle time.Duration
}

func defaultDebounceConfig(quiet, maxLatency time.Duration) debounceConfig {
	return debounceConfig{
		quiet:             quiet,
		maxLatency:        maxLatency,
		slowQuiet:         expensiveQuietPeriod,
		slowLatencyFactor: expensiveLatencyFactor,
		settle:            networkSettle,
	}
}

type debouncer struct {
	cfg  debounceConfig
	fire func(trigger string) fireOutcome

	scheduleCh chan struct{}
	closeCh    chan struct{}
	fireDone   chan fireOutcome
	netCh      chan netUpdate
	stopCh     chan struct{}
	done       chan struct{} // closed by run() right before it returns

	// grantCh/releaseCh implement acquire/release (see package comment
	// above). grantCh carries a reply channel that run() closes to signal
	// the grant; releaseCh carries the outcome of a manual commit made
	// while the slot was held (the zero value for anything else).
	grantCh   chan chan struct{}
	releaseCh chan fireOutcome

	// The fields below are touched only inside run() (and the helpers it
	// calls, arm/startFire) — never from another goroutine — so they need no
	// lock.
	timer        *time.Timer
	timerC       <-chan time.Time // nil while no timer is armed
	timerTrigger string           // what the armed timer fires
	firstDirty   time.Time
	running      bool
	closing      bool
	// online/slow: the network state last reported (prompts/191); online
	// until told otherwise.
	online bool
	slow   bool
	// stalled: the last commit attempt left edits uncommitted (it failed,
	// or waited for the network). The network coming back retries it.
	stalled bool
}

func newDebouncer(quiet, maxLatency time.Duration, fire func(string) fireOutcome) *debouncer {
	return newDebouncerConfig(defaultDebounceConfig(quiet, maxLatency), fire)
}

func newDebouncerConfig(cfg debounceConfig, fire func(string) fireOutcome) *debouncer {
	d := &debouncer{
		cfg:        cfg,
		fire:       fire,
		scheduleCh: make(chan struct{}),
		closeCh:    make(chan struct{}),
		fireDone:   make(chan fireOutcome),
		netCh:      make(chan netUpdate),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
		grantCh:    make(chan chan struct{}),
		releaseCh:  make(chan fireOutcome),
		online:     true,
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

		case n := <-d.netCh:
			d.setNet(n)

		case <-d.stopCh:
			// The user stopped uploads: no retry; the network coming back
			// tries again (stalled).
			d.stalled = true
			if d.timerTrigger == triggerRetry || d.timerTrigger == triggerNetwork {
				d.stopTimer()
			}

		case <-timerC:
			d.timerC = nil
			d.startFire(d.timerTrigger)

		case reply := <-grantCh:
			d.running = true
			close(reply)

		case o := <-d.releaseCh:
			d.running = false

			if o.ran {
				d.afterOutcome(o)
			}

			d.afterSlotFreed()

			if d.closing {
				return
			}

		case o := <-d.fireDone:
			d.running = false
			d.afterOutcome(o)
			d.afterSlotFreed()

			if d.closing {
				return
			}

		case <-d.closeCh:
			d.closing = true

			d.stopTimer()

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

// afterOutcome follows up a commit attempt (prompts/191): it arms the
// backoff retry a failure asked for, unless an edit arrived meanwhile, whose
// own debounce then runs and restarts the sequence. Anything else (a
// success, an error with its own recovery, waiting for the network, the
// user's stop) cancels a pending retry. Called only from run().
func (d *debouncer) afterOutcome(o fireOutcome) {
	d.stalled = o.failed || o.offline || o.stopped

	if d.closing || !d.firstDirty.IsZero() {
		return // a new edit's debounce is armed: it wins
	}

	switch {
	case o.retryIn > 0:
		d.armFor(o.retryIn, triggerRetry)
	case d.timerTrigger == triggerRetry || d.timerTrigger == triggerNetwork:
		d.stopTimer()
	}
}

// setNet applies a network state change. The network coming back retries
// a commit that waited for it or failed, after cfg.settle, unless an
// edit's debounce is already armed; that restarts the backoff sequence.
// Called only from run().
func (d *debouncer) setNet(n netUpdate) {
	back := !d.online && n.online
	d.online, d.slow = n.online, n.slow

	if back && d.stalled && !d.closing && d.firstDirty.IsZero() {
		d.armFor(d.cfg.settle, triggerNetwork)
	}
}

// arm (re)arms the quiet/cap timer. The snapshot fires when the tree has been
// quiet for `quiet`, but no later than `maxLatency` after the first mutation
// of the burst. On an expensive network both are longer (prompts/191). It
// replaces a pending backoff retry: a new edit restarts the sequence.
// Called only from run().
func (d *debouncer) arm() {
	now := time.Now()
	if d.firstDirty.IsZero() {
		d.firstDirty = now
	}

	quiet, maxLatency := d.cfg.quiet, d.cfg.maxLatency
	if d.slow {
		quiet = d.cfg.slowQuiet
		maxLatency *= time.Duration(d.cfg.slowLatencyFactor)
	}

	deadline := now.Add(quiet)
	if capped := d.firstDirty.Add(maxLatency); capped.Before(deadline) {
		deadline = capped
	}

	delay := time.Until(deadline)
	if delay < 0 {
		delay = 0
	}

	d.armFor(delay, "debounce")
}

// armFor sets the single timer to fire trigger after delay, replacing
// whatever it was armed for. Called only from run().
func (d *debouncer) armFor(delay time.Duration, trigger string) {
	d.stopTimer()

	d.timer = time.NewTimer(delay)
	d.timerC = d.timer.C
	d.timerTrigger = trigger
}

// stopTimer disarms the timer. Called only from run().
func (d *debouncer) stopTimer() {
	if d.timer != nil {
		d.timer.Stop()
	}

	d.timerC = nil
	d.timerTrigger = ""
}

// startFire runs the snapshot asynchronously so run() stays responsive to new
// schedules (and the close request) while an upload that can take minutes is
// in flight. Completion is reported back via fireDone, handled by run(). Called
// only from run().
func (d *debouncer) startFire(trigger string) {
	d.running = true
	d.firstDirty = time.Time{}
	d.timerTrigger = ""

	go func() {
		d.fireDone <- d.fire(trigger)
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

// setNetwork passes the network state to run() (prompts/191). It never
// blocks past the actor's exit. No-op on a nil receiver.
func (d *debouncer) setNetwork(online, slow bool) {
	if d == nil {
		return
	}

	select {
	case d.netCh <- netUpdate{online: online, slow: slow}:
	case <-d.done:
	}
}

// stopRetries disarms a pending retry: the user stopped uploads
// (snapshot.stop). It never blocks past the actor's exit. No-op on a nil
// receiver.
func (d *debouncer) stopRetries() {
	if d == nil {
		return
	}

	select {
	case d.stopCh <- struct{}{}:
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
	d.releaseWith(fireOutcome{})
}

// releaseWith is release for a caller that attempted a commit while holding
// the slot (a manual Snapshot Now): o is followed up as a debounce-fire's
// would be, so a retryable failure starts the backoff (prompts/191).
func (d *debouncer) releaseWith(o fireOutcome) {
	if d == nil {
		return
	}

	select {
	case d.releaseCh <- o:
	case <-d.done:
	}
}

// doSnapshot is the debouncer's fire callback: it snapshots the dirty tree,
// surfacing conflicts (Q8) and emitting completion events. Its outcome tells
// the debouncer whether to retry (prompts/191).
func (s *Session) doSnapshot(trigger string) fireOutcome {
	if s.readOnly || s.st.DirtyCount() == 0 {
		return fireOutcome{}
	}

	// prompts/075 E2: no commit can succeed; don't retry on every flush.
	if s.commitsBlocked() {
		return fireOutcome{}
	}

	// prompts/191: the user stopped uploads. Nothing commits on its own,
	// not even the shutdown flush; the edits stay on this Mac until a
	// manual commit or the network coming back.
	if s.uploadsStopped() {
		log.Printf("[%s] snapshot (trigger %s) skipped: uploads are stopped; %d unsaved items stay on this Mac", tag, trigger, s.st.DirtyCount())

		return fireOutcome{ran: true, stopped: true}
	}

	// prompts/191: no network, no try. The edits stay dirty and wait;
	// the network coming back fires again.
	if s.offline() {
		s.noteWaitingOffline(trigger)

		return fireOutcome{ran: true, offline: true}
	}

	// Large items still being written stay at their committed version
	// (hold.go, prompts/181). If nothing else changed, there's nothing to
	// commit yet; try again when the earliest hold expires.
	held := s.heldItems(trigger)
	if len(held) > 0 {
		defer s.armHoldWake(held)

		if s.onlyHeldModified(held) {
			return fireOutcome{}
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

	// The commit rebases onto the source's latest first (prompts/126);
	// createSnapshotChecked reports that rebase's conflicts per item.
	res, err := s.createSnapshotChecked(ctx, trigger, held)
	if err != nil {
		s.rec.Record(stats.SnapshotEvent{Trigger: trigger, Err: err.Error()})

		return s.commitFailed(ctx, trigger, err)
	}

	s.commitSucceeded()

	// The push is done and the affected items are clean; re-report them so the
	// working-set change feed clears their "waiting to upload" badge / spinner.
	s.uploading.Store(false)
	s.markItemsChanged(affected...)

	s.emit("snapshot.completed", map[string]any{
		"manifest":  res.Manifest.ID,
		"source":    res.Manifest.Source,
		"trigger":   trigger,
		"committed": res.Committed,
	})

	return fireOutcome{ran: true}
}
