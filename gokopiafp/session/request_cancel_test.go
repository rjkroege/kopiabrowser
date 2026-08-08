package session

// Tests for the requestId/request.cancel wiring in Manager.Call (session.go):
// Call registers a per-request context.CancelFunc in m.requests before
// dispatching the op and removes it via defer once that same call returns;
// request.cancel (a separate, concurrent Call invocation) looks the func up by
// requestId and invokes it. This mechanism was previously completely
// untested — see session.go's Call doc comment for why m.requests has to be
// shared Manager state rather than a local variable.

import (
	"encoding/json"
	"testing"
	"time"
)

func cancelResult(t *testing.T, res json.RawMessage) bool {
	t.Helper()

	var out struct {
		Canceled bool `json:"canceled"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Canceled
}

func TestRequestCancelUnknownID(t *testing.T) {
	m := NewManager()

	res := call(t, m, map[string]any{
		"op":   "request.cancel",
		"args": map[string]any{"requestId": "no-such-request"},
	})

	if cancelResult(t, res) {
		t.Error("canceled = true; want false for a requestId nothing registered")
	}
}

func TestRequestCancelBadArgs(t *testing.T) {
	m := NewManager()

	// Missing requestId key entirely.
	callExpectError(t, m, map[string]any{
		"op":   "request.cancel",
		"args": map[string]any{},
	}, CodeInvalidRequest)

	// Present but empty.
	callExpectError(t, m, map[string]any{
		"op":   "request.cancel",
		"args": map[string]any{"requestId": ""},
	}, CodeInvalidRequest)

	// Args that don't decode into the expected shape at all.
	callExpectError(t, m, map[string]any{
		"op":   "request.cancel",
		"args": "not an object",
	}, CodeInvalidRequest)
}

// TestRequestCancelInvokesRegisteredFunc is white-box (this file is
// package session, so m.requests is directly reachable): it stashes a fake
// context.CancelFunc under a known requestId and proves opRequestCancel
// really invokes it — not just echoes back ok=true — by observing the side
// effect (a closed channel) rather than only the response.
func TestRequestCancelInvokesRegisteredFunc(t *testing.T) {
	m := NewManager()

	canceled := make(chan struct{})
	m.mu.Lock()
	m.requests["id1"] = func() { close(canceled) }
	m.mu.Unlock()

	res := call(t, m, map[string]any{
		"op":   "request.cancel",
		"args": map[string]any{"requestId": "id1"},
	})

	if !cancelResult(t, res) {
		t.Error("canceled = false; want true for a registered requestId")
	}

	select {
	case <-canceled:
	default:
		t.Error("request.cancel reported canceled=true but never invoked the registered cancel func")
	}
}

// TestCallWithoutRequestIDTouchesNothing guards the `if req.RequestID != ""`
// branch in Call: a request with no requestId at all must never touch
// m.requests, regardless of which op it names or how that op resolves.
func TestCallWithoutRequestIDTouchesNothing(t *testing.T) {
	m := NewManager()

	if len(m.requests) != 0 {
		t.Fatalf("requests non-empty before any call: %v", m.requests)
	}

	data, err := json.Marshal(map[string]any{"op": "stats.get"}) // no requestId; bad handle is fine, unchecked
	if err != nil {
		t.Fatal(err)
	}

	m.Call(data)

	if len(m.requests) != 0 {
		t.Errorf("requests non-empty after a call with no requestId: %v", m.requests)
	}
}

// TestRequestCancelEndToEnd is the real integration test: it proves a
// concurrent, cross-call cancellation actually unblocks a slow in-flight op,
// the exact scenario m.requests exists to serve (documents/design.md §3-Q2) and the one
// no other test in this package exercises — every other test drives
// Manager.Call from a single goroutine at a time.
func TestRequestCancelEndToEnd(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	blocked := make(chan struct{})
	fake.mu.Lock()
	fake.blockReadDir = blocked
	fake.mu.Unlock()

	done := make(chan json.RawMessage, 1)
	go func() {
		data, err := json.Marshal(map[string]any{
			"op": "dir.enumerate", "handle": handle, "requestId": "r1",
			"args": map[string]any{"itemID": "root"},
		})
		if err != nil {
			t.Error(err)
			return
		}
		done <- m.Call(data)
	}()

	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("dir.enumerate never reached the blocked ReadDir")
	}

	// A separate, concurrent Call invocation cancels the one still in flight.
	cancelResp := call(t, m, map[string]any{
		"op":   "request.cancel",
		"args": map[string]any{"requestId": "r1"},
	})

	if !cancelResult(t, cancelResp) {
		t.Error("canceled = false; want true for the in-flight dir.enumerate")
	}

	select {
	case resp := <-done:
		var r response
		if err := json.Unmarshal(resp, &r); err != nil {
			t.Fatal(err)
		}
		if r.Error == nil {
			t.Errorf("dir.enumerate succeeded after cancellation; want an error reflecting context cancellation: %s", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dir.enumerate did not return promptly after cancellation")
	}

	m.mu.Lock()
	_, stillRegistered := m.requests["r1"]
	m.mu.Unlock()

	if stillRegistered {
		t.Error(`m.requests["r1"] still present after the call completed; Call's defer should have removed it`)
	}
}
