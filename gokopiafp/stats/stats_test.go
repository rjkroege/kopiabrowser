package stats

// White-box tests for Recorder: a nil receiver is inert, and every recorded
// event emits a single `stats <kind> <json>` line on the standard logger.
// Per-kind aggregation is tested separately in stats/statstest.
//
// These tests mutate process-global state (the standard logger's output), so
// none of them use t.Parallel.

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
)

// captureLog routes the standard logger at a buffer, restoring everything on
// cleanup. This mirrors what the FFI does with a non-empty log path.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	return &buf
}

// A nil *Recorder is documented as valid and inert: Record drops the event
// without panicking. Guards at call sites depend on this.
func TestNilRecorderIsInert(t *testing.T) {
	buf := captureLog(t)

	var r *Recorder
	r.Record(FetchEvent{Bytes: 1}) // must not panic

	if buf.Len() != 0 {
		t.Errorf("nil Recorder wrote %q, want nothing", buf.String())
	}
}

// Record emits a single line "stats <kind> <json>", with a compact (one-line)
// JSON payload that round-trips to the event's fields.
func TestRecordLogsJSONLine(t *testing.T) {
	buf := captureLog(t)

	r := New()
	r.Record(SnapshotEvent{Trigger: "unit-test", FilesHashed: 1})

	out := strings.TrimRight(buf.String(), "\n")
	if strings.Count(out, "\n") != 0 {
		t.Fatalf("event spans multiple lines, want one: %q", out)
	}

	const prefix = "stats snapshot "
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("missing header prefix: %q", out)
	}

	payload := strings.TrimPrefix(out, prefix)
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("payload not valid JSON: %v\n%s", err, payload)
	}
	if m["trigger"] != "unit-test" {
		t.Errorf("trigger = %v, want unit-test", m["trigger"])
	}
}
