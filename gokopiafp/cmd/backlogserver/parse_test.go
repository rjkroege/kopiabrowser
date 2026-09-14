package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// waitForEvents polls store until at least n events of kind (or n cold
// starts, if kind == "coldstart") are present, or t fails on timeout.
func waitForCount(t *testing.T, get func() int, n int) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if get() >= n {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for count >= %d, got %d", n, get())
}

func TestTailAndParseCompactStatsLine(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := NewStore(100)

	go tailAndParse(ctx, f.Name(), store) //nolint:errcheck

	// tailAndParse seeks to EOF on open; give it a moment to do so before
	// writing, then write a compact-form line.
	time.Sleep(50 * time.Millisecond)

	if _, err := f.WriteString("2026/09/14 06:03:26 stats op {\"op\":\"item.get\"}\n"); err != nil {
		t.Fatal(err)
	}

	waitForCount(t, func() int { return len(store.Events("op", time.Time{})) }, 1)

	got := store.Events("op", time.Time{})[0]
	if got.Kind != "op" {
		t.Errorf("Kind = %q, want %q", got.Kind, "op")
	}

	if got.Fields["op"] != "item.get" {
		t.Errorf("Fields[op] = %v, want %q", got.Fields["op"], "item.get")
	}

	wantTime := time.Date(2026, 9, 14, 6, 3, 26, 0, time.Local)
	if !got.Time.Equal(wantTime) {
		t.Errorf("Time = %v, want %v", got.Time, wantTime)
	}
}

func TestTailAndParseMultiLineStatsBlock(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := NewStore(100)

	go tailAndParse(ctx, f.Name(), store) //nolint:errcheck

	time.Sleep(50 * time.Millisecond)

	block := "2026/09/14 06:03:26 stats snapshot\n" +
		"{\n" +
		"  \"trigger\": \"debounce\",\n" +
		"  \"duration_ms\": 42\n" +
		"}\n"

	if _, err := f.WriteString(block); err != nil {
		t.Fatal(err)
	}

	waitForCount(t, func() int { return len(store.Events("snapshot", time.Time{})) }, 1)

	got := store.Events("snapshot", time.Time{})[0]
	if got.Fields["trigger"] != "debounce" {
		t.Errorf("Fields[trigger] = %v, want %q", got.Fields["trigger"], "debounce")
	}

	if dm, ok := got.Fields["duration_ms"].(float64); !ok || dm != 42 {
		t.Errorf("Fields[duration_ms] = %v, want 42", got.Fields["duration_ms"])
	}
}

func TestTailAndParseColdStart(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := NewStore(100)

	go tailAndParse(ctx, f.Name(), store) //nolint:errcheck

	time.Sleep(50 * time.Millisecond)

	lines := "2026/09/14 06:03:26 [session] cold start: graceful=true sinceLastShutdown=87.4s\n" +
		"2026/09/14 06:04:00 [session] cold start: graceful=false (no prior graceful-close marker found — first open, or the previous session did not close cleanly)\n"

	if _, err := f.WriteString(lines); err != nil {
		t.Fatal(err)
	}

	waitForCount(t, func() int { return len(store.ColdStarts()) }, 2)

	cs := store.ColdStarts()

	if !cs[0].Graceful {
		t.Errorf("cs[0].Graceful = false, want true")
	}

	if cs[0].SinceLastShutdown == nil || *cs[0].SinceLastShutdown != 87.4 {
		t.Errorf("cs[0].SinceLastShutdown = %v, want 87.4", cs[0].SinceLastShutdown)
	}

	if cs[1].Graceful {
		t.Errorf("cs[1].Graceful = true, want false")
	}

	if cs[1].SinceLastShutdown != nil {
		t.Errorf("cs[1].SinceLastShutdown = %v, want nil", *cs[1].SinceLastShutdown)
	}
}

// TestTailAndParseFollowsAppendedData confirms this is a genuine tail -f —
// data written well after the tailer started (not just buffered from
// before) is still picked up.
func TestTailAndParseFollowsAppendedData(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := NewStore(100)

	go tailAndParse(ctx, f.Name(), store) //nolint:errcheck

	time.Sleep(50 * time.Millisecond)

	for i := 0; i < 3; i++ {
		if _, err := f.WriteString("2026/09/14 06:03:26 stats op {\"op\":\"dir.enumerate\",\"source\":\"cache\"}\n"); err != nil {
			t.Fatal(err)
		}

		time.Sleep(600 * time.Millisecond) // > the tailer's EOF poll interval
	}

	waitForCount(t, func() int { return len(store.Events("op", time.Time{})) }, 3)
}
