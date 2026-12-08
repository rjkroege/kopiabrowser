package session

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestDebounceCoalesces verifies a burst of mutations fires exactly one
// snapshot after the quiet period.
func TestDebounceCoalesces(t *testing.T) {
	var (
		mu       sync.Mutex
		fires    int
		triggers []string
	)

	d := newDebouncer(40*time.Millisecond, time.Second, noRetry(func(tr string) {
		mu.Lock()
		fires++
		triggers = append(triggers, tr)
		mu.Unlock()
	}))

	// five mutations within the quiet window
	for i := 0; i < 5; i++ {
		d.schedule()
		time.Sleep(10 * time.Millisecond)
	}

	time.Sleep(120 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	if fires != 1 {
		t.Fatalf("fired %d times, want 1 (%v)", fires, triggers)
	}

	if triggers[0] != "debounce" {
		t.Errorf("trigger = %q, want debounce", triggers[0])
	}
}

// TestDebounceMaxLatencyCap verifies a steady trickle still fires by the cap.
func TestDebounceMaxLatencyCap(t *testing.T) {
	var (
		mu    sync.Mutex
		fired bool
	)

	// quiet longer than the test; cap forces a fire
	d := newDebouncer(10*time.Second, 80*time.Millisecond, noRetry(func(string) {
		mu.Lock()
		fired = true
		mu.Unlock()
	}))

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		d.schedule() // keeps resetting the quiet timer, but the cap wins
		time.Sleep(15 * time.Millisecond)

		mu.Lock()
		done := fired
		mu.Unlock()

		if done {
			return
		}
	}

	t.Fatal("max-latency cap never fired the snapshot")
}

// TestDebounceCoalescesWhileSnapshotInFlight verifies that mutations arriving
// while a snapshot is in flight are not lost: their debounce timers fire during
// the running snapshot and coalesce into exactly one follow-up snapshot once it
// completes. This is the "slow upload, badges stuck" bug — a long upload used
// to swallow those timers and never re-arm.
func TestDebounceCoalescesWhileSnapshotInFlight(t *testing.T) {
	var (
		mu    sync.Mutex
		fires int
	)

	release := make(chan struct{})
	started := make(chan struct{}, 1)

	d := newDebouncer(20*time.Millisecond, time.Second, noRetry(func(string) {
		mu.Lock()
		fires++
		n := fires
		mu.Unlock()

		if n == 1 {
			started <- struct{}{}
			<-release // hold the first snapshot "in flight"
		}
	}))

	d.schedule()
	<-started // first snapshot is now running and blocked

	// Three mutations arrive during the in-flight snapshot. Each arms a timer
	// that fires (40ms > 20ms quiet) while the snapshot is still running, so all
	// three must coalesce into a single follow-up.
	for i := 0; i < 3; i++ {
		d.schedule()
		time.Sleep(40 * time.Millisecond)
	}

	close(release) // first snapshot completes → coalesced follow-up should arm

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := fires
		mu.Unlock()

		if n >= 2 {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	// Give any (erroneous) extra snapshots a chance to fire before asserting.
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	if fires != 2 {
		t.Fatalf("fires = %d; want exactly 2 (one in-flight + one coalesced follow-up)", fires)
	}
}

// TestDebounceSnapshotIsAsynchronous verifies that a snapshot in flight never
// blocks the caller path: scheduling further mutations (and, in the real
// session, polling) returns immediately while the upload runs on its own
// goroutine.
func TestDebounceSnapshotIsAsynchronous(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)

	d := newDebouncer(10*time.Millisecond, time.Second, noRetry(func(string) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}))

	d.schedule()
	<-started // snapshot in flight, fire callback blocked

	done := make(chan struct{})
	go func() {
		d.schedule() // must not block on the in-flight snapshot
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("schedule() blocked while a snapshot was in flight")
	}

	close(release)
	d.flushAndClose()
}

// TestFlushAndCloseBoundedByContextCancel models the close() teardown bound: a
// snapshot upload that blocks on a stalled backend must not make flushAndClose
// (and hence session close) hang forever. Once the session snapshot context is
// cancelled — which close() does after a grace period — the fire callback
// returns and flushAndClose completes. This is the fix for the wedged extension
// that had to be force-killed.
func TestFlushAndCloseBoundedByContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{}, 1)

	d := newDebouncer(10*time.Millisecond, time.Second, noRetry(func(string) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done() // a "stalled upload": returns only when the context is cancelled
	}))

	d.schedule()
	<-started // the snapshot is running and blocked

	// Mimic close()'s grace timer cancelling the snapshot context.
	grace := time.AfterFunc(50*time.Millisecond, cancel)
	defer grace.Stop()

	done := make(chan struct{})
	go func() {
		d.flushAndClose()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("flushAndClose hung despite the snapshot context being cancelled")
	}
}

// TestDebounceFlushOnClose verifies pending mutations snapshot at close.
func TestDebounceFlushOnClose(t *testing.T) {
	var (
		mu       sync.Mutex
		triggers []string
	)

	d := newDebouncer(10*time.Second, 10*time.Second, noRetry(func(tr string) {
		mu.Lock()
		triggers = append(triggers, tr)
		mu.Unlock()
	}))

	d.schedule() // pending, quiet period won't elapse
	d.flushAndClose()

	mu.Lock()
	defer mu.Unlock()

	if len(triggers) != 1 || triggers[0] != "shutdown" {
		t.Fatalf("close triggers = %v, want [shutdown]", triggers)
	}

	// scheduling after close is a no-op
	d.schedule()
	if len(triggers) != 1 {
		t.Errorf("schedule after close fired: %v", triggers)
	}
}

// TestActorAcquireExcludesDebounceFire is prompts/047's core single-writer
// invariant at the debouncer/actor level: while a manual acquire() holds the
// execution slot, a debounce timer that becomes due must not fire until
// release() — the mechanism that stops opSnapshotCreate and the debounce
// timer from ever running CreateSnapshot concurrently.
func TestActorAcquireExcludesDebounceFire(t *testing.T) {
	var (
		mu    sync.Mutex
		fires int
	)

	d := newDebouncer(20*time.Millisecond, time.Second, noRetry(func(string) {
		mu.Lock()
		fires++
		mu.Unlock()
	}))

	if err := d.acquire(); err != nil {
		t.Fatalf("acquire: %v", err)
	}

	d.schedule() // arms a timer that would fire in 20ms if free

	time.Sleep(120 * time.Millisecond) // well past the quiet period

	mu.Lock()
	got := fires
	mu.Unlock()

	if got != 0 {
		t.Fatalf("debounce fired %d times while the slot was held by acquire(), want 0", got)
	}

	d.release()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got = fires
		mu.Unlock()

		if got >= 1 {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	if got != 1 {
		t.Fatalf("fires after release = %d, want exactly 1 (the coalesced follow-up)", got)
	}
}

// TestActorGrantsAreMutuallyExclusive races many concurrent acquire()rs
// (modeling opSnapshotCreate and rebase/poll calls arriving concurrently)
// and asserts the actor never grants the slot to more than one at a time.
func TestActorGrantsAreMutuallyExclusive(t *testing.T) {
	d := newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	const n = 20

	var (
		mu        sync.Mutex
		holders   int
		maxHolder int
	)

	var wg sync.WaitGroup

	wg.Add(n)

	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()

			if err := d.acquire(); err != nil {
				t.Errorf("acquire: %v", err)
				return
			}

			mu.Lock()
			holders++
			if holders > maxHolder {
				maxHolder = holders
			}
			mu.Unlock()

			time.Sleep(time.Millisecond)

			mu.Lock()
			holders--
			mu.Unlock()

			d.release()
		}()
	}

	wg.Wait()

	if maxHolder != 1 {
		t.Errorf("max concurrent holders = %d, want 1", maxHolder)
	}
}

// TestActorAcquireErrorsAfterClose confirms a caller blocked trying to
// acquire the slot during/after flushAndClose gets errActorClosed rather than
// hanging forever or, worse, being granted access to a session that's
// tearing down.
func TestActorAcquireErrorsAfterClose(t *testing.T) {
	d := newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	d.flushAndClose()

	if err := d.acquire(); err == nil {
		t.Fatal("acquire after close = nil error, want errActorClosed")
	}

	// release on a closed actor must not hang or panic.
	d.release()
}

// TestActorNilDebouncerIsANoop confirms acquire/release tolerate a nil
// receiver — some tests (and, historically, any code path that constructs a
// *Session directly rather than through repo.open) build a Session without
// setting .deb.
func TestActorNilDebouncerIsANoop(t *testing.T) {
	var d *debouncer

	if err := d.acquire(); err != nil {
		t.Errorf("acquire on nil debouncer = %v, want nil", err)
	}

	d.release() // must not panic
}
