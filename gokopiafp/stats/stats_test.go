package stats

// White-box tests for Recorder and the logging gate. Two concerns:
// (1) event capture (opt-in retention for tests, nil-receiver safety,
// concurrency); (2) the logging gate controls durable output, and emitted
// events are pretty-printed JSON. Per-kind aggregation is tested separately in
// stats/statstest.
//
// These tests mutate process-global state (the loggingEnabled flag and the
// standard logger's output), so none of them use t.Parallel.

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"testing"
)

// captureLog routes the standard logger through a GatedWriter at a buffer with
// logging enabled, restoring everything (and disabling logging) on cleanup.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(GatedWriter{W: &buf})
	log.SetFlags(0)
	SetLoggingEnabled(true)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
		SetLoggingEnabled(false)
	})

	return &buf
}

// --- capture ------------------------------------------------------------------

// A nil *Recorder is documented as valid and inert: Record drops, Captured is
// nil, CaptureForTest is a no-op. Guards at call sites depend on this.
func TestNilRecorderIsInert(t *testing.T) {
	var r *Recorder

	r.CaptureForTest()             // must not panic
	r.Record(FetchEvent{Bytes: 1}) // must not panic
	if got := r.Captured(); got != nil {
		t.Errorf("nil Captured = %v, want nil", got)
	}
}

// Capture is off by default: a Recorder retains nothing unless asked.
func TestCaptureOffByDefault(t *testing.T) {
	r := New()

	r.Record(FetchEvent{Bytes: 1})

	if got := r.Captured(); len(got) != 0 {
		t.Errorf("default Captured = %v, want empty", got)
	}
}

// With capture on, Record retains each event in order, preserving its concrete
// type and fields.
func TestCaptureRetainsEvents(t *testing.T) {
	r := New()
	r.CaptureForTest()

	r.Record(SnapshotEvent{Trigger: "a", FilesHashed: 3})
	r.Record(FetchEvent{Bytes: 20})

	got := r.Captured()
	if len(got) != 2 {
		t.Fatalf("Captured len = %d, want 2", len(got))
	}
	if se, ok := got[0].(SnapshotEvent); !ok || se.FilesHashed != 3 {
		t.Errorf("event 0 = %#v, want SnapshotEvent{FilesHashed:3}", got[0])
	}
	if fe, ok := got[1].(FetchEvent); !ok || fe.Bytes != 20 {
		t.Errorf("event 1 = %#v, want FetchEvent{Bytes:20}", got[1])
	}
}

// Record is safe under concurrent writers with capture on: every event is
// retained exactly once.
func TestRecordConcurrent(t *testing.T) {
	r := New()
	r.CaptureForTest()

	const goroutines, per = 8, 100

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				r.Record(StoreEvent{Op: "drain", Batch: 1})
			}
		}()
	}
	wg.Wait()

	if got, want := len(r.Captured()), goroutines*per; got != want {
		t.Errorf("captured = %d, want %d", got, want)
	}
}

// Captured returns an independent copy: mutating it must not corrupt the
// recorder's retained slice.
func TestCapturedReturnsIndependentCopy(t *testing.T) {
	r := New()
	r.CaptureForTest()
	r.Record(FetchEvent{Bytes: 1})

	first := r.Captured()
	first[0] = FetchEvent{Bytes: 999}

	if second := r.Captured(); second[0].(FetchEvent).Bytes != 1 {
		t.Errorf("internal slice corrupted by caller mutation: %v", second[0])
	}
}

// --- logging gate -------------------------------------------------------------

// With logging on, Record emits "stats <kind>" plus indented (pretty) JSON that
// round-trips to the event's fields.
func TestRecordLogsPrettyJSON(t *testing.T) {
	buf := captureLog(t)

	r := New()
	r.Record(SnapshotEvent{Trigger: "unit-test", FilesHashed: 1})

	out := buf.String()
	if !strings.HasPrefix(out, "stats snapshot\n") {
		t.Fatalf("missing header line: %q", out)
	}
	if !strings.Contains(out, "\n  \"trigger\": \"unit-test\"") {
		t.Errorf("output is not pretty-printed JSON: %q", out)
	}

	payload := strings.TrimPrefix(out, "stats snapshot\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("payload not valid JSON: %v\n%s", err, payload)
	}
	if m["trigger"] != "unit-test" {
		t.Errorf("trigger = %v, want unit-test", m["trigger"])
	}
}

// With logging off, Record writes nothing to the logger but still captures.
func TestRecordSilentWhenLoggingDisabled(t *testing.T) {
	var buf bytes.Buffer

	oldOut := log.Writer()
	log.SetOutput(GatedWriter{W: &buf})
	SetLoggingEnabled(false)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		SetLoggingEnabled(false)
	})

	r := New()
	r.CaptureForTest()
	r.Record(SnapshotEvent{Trigger: "quiet", FilesHashed: 2})

	if buf.Len() != 0 {
		t.Errorf("logging disabled but wrote: %q", buf.String())
	}
	if got := len(r.Captured()); got != 1 {
		t.Errorf("capture gated by logging flag: captured = %d, want 1", got)
	}
}

// GatedWriter reports a full write (so the standard logger never errors) but
// only forwards bytes while logging is enabled.
func TestGatedWriterDropsWhenDisabled(t *testing.T) {
	var buf bytes.Buffer
	w := GatedWriter{W: &buf}

	SetLoggingEnabled(false)
	t.Cleanup(func() { SetLoggingEnabled(false) })

	n, err := w.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("Write while disabled = (%d, %v), want (5, nil)", n, err)
	}
	if buf.Len() != 0 {
		t.Errorf("bytes leaked while disabled: %q", buf.String())
	}

	SetLoggingEnabled(true)
	if _, err := w.Write([]byte("hi")); err != nil {
		t.Fatalf("Write while enabled: %v", err)
	}
	if buf.String() != "hi" {
		t.Errorf("forwarded = %q, want %q", buf.String(), "hi")
	}
}
