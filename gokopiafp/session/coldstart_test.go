package session

// Tests for the self-reported graceful-shutdown/cold-start logging
// (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md):
// replaces prompts/087's indirect unified-log PID-scraping technique with a
// direct signal the extension logs about its own restarts, distinguishing a
// normal graceful reload from a crash.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// openSessionAt is openSession with a caller-supplied stateDir, so the same
// on-disk store can be reopened across a close/reopen cycle — openSession
// itself always uses a fresh t.TempDir(), which can only ever exercise the
// "first open ever" (graceful=false) case.
func openSessionAt(t *testing.T, m *Manager, stateDir string) uint64 {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig,
			"password":   testPassword,
			"source":     testSource,
			"stateDir":   stateDir,
		},
	})

	var out struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Handle
}

func TestColdStartLoggingDistinguishesGracefulFromCrash(t *testing.T) {
	stateDir := t.TempDir()

	// First-ever open against this stateDir: no prior graceful-close marker
	// can possibly exist yet.
	m1 := NewManager()
	buf1 := captureStatsLog(t)
	h1 := openSessionAt(t, m1, stateDir)

	if !strings.Contains(buf1.Snapshot().String(), "cold start: graceful=false") {
		t.Errorf("first-ever open: log missing graceful=false cold start line; log:\n%s", buf1.Snapshot().String())
	}

	// Graceful close, then reopen the same stateDir: the marker Session.close
	// wrote must be picked up.
	call(t, m1, map[string]any{"op": "repo.close", "handle": h1})

	m2 := NewManager()
	buf2 := captureStatsLog(t)
	h2 := openSessionAt(t, m2, stateDir)

	log2 := buf2.Snapshot().String()
	if !strings.Contains(log2, "cold start: graceful=true") {
		t.Errorf("reopen after graceful close: log missing graceful=true cold start line; log:\n%s", log2)
	}
	if strings.Contains(log2, "graceful=false") {
		t.Errorf("reopen after graceful close: log unexpectedly still shows graceful=false; log:\n%s", log2)
	}

	// Simulate a crash: release both bbolt file locks (store + prefetch
	// cache — same as a process exit would) *without* going through
	// Session.close(), so the graceful-close marker is never written.
	m2.mu.Lock()
	m2.sessions[h2].st.Close()       //nolint:errcheck
	m2.sessions[h2].prefetch.Close() //nolint:errcheck
	m2.mu.Unlock()

	// A third open, after that non-graceful "crash," must fall back to
	// graceful=false rather than replaying the second open's now-stale
	// marker (which was already consumed/cleared when the second open read
	// it, per logColdStart's doc comment).
	m3 := NewManager()
	buf3 := captureStatsLog(t)
	openSessionAt(t, m3, stateDir)

	log3 := buf3.Snapshot().String()
	if !strings.Contains(log3, "cold start: graceful=false") {
		t.Errorf("reopen after a non-graceful prior session: log missing graceful=false cold start line; log:\n%s", log3)
	}
}
