package session

// repo.poll must emit added/removed as JSON arrays, never null: a nil slice
// marshals to null, which the extension's non-optional Swift [String] cannot
// decode ("data couldn't be read because it is missing"), silently breaking the
// 15-minute external-change peek.

import (
	"strings"
	"testing"
)

func TestPollEmitsEmptyArraysNotNull(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	// First poll establishes the baseline (every manifest reads as "added").
	call(t, m, map[string]any{"op": "repo.poll", "handle": handle})

	// Second poll sees no change: added/removed must be [] rather than null.
	resp := call(t, m, map[string]any{"op": "repo.poll", "handle": handle})
	s := string(resp)

	if strings.Contains(s, `"added":null`) || strings.Contains(s, `"removed":null`) {
		t.Errorf("poll emitted a null slice (Swift cannot decode it): %s", s)
	}

	if !strings.Contains(s, `"added":[]`) || !strings.Contains(s, `"removed":[]`) {
		t.Errorf("poll did not emit empty arrays: %s", s)
	}
}
