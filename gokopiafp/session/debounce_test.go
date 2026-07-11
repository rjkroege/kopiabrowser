package session

import (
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

	d := newDebouncer(40*time.Millisecond, time.Second, func(tr string) {
		mu.Lock()
		fires++
		triggers = append(triggers, tr)
		mu.Unlock()
	})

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
	d := newDebouncer(10*time.Second, 80*time.Millisecond, func(string) {
		mu.Lock()
		fired = true
		mu.Unlock()
	})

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

// TestDebounceFlushOnClose verifies pending mutations snapshot at close.
func TestDebounceFlushOnClose(t *testing.T) {
	var (
		mu       sync.Mutex
		triggers []string
	)

	d := newDebouncer(10*time.Second, 10*time.Second, func(tr string) {
		mu.Lock()
		triggers = append(triggers, tr)
		mu.Unlock()
	})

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
