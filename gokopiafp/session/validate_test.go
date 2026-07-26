package session

// P4 (followup): repo.validate opens the repository the app just configured,
// warms the shared cache (listing the source's latest snapshot), and closes —
// validating credentials/reachability before a domain is added, and emitting
// connect.stage events the app renders as staged progress.

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// captureLog redirects the standard logger to a buffer for the duration of fn
// and returns everything it wrote. Serialized by the caller (log's output is
// process-global); these connection tests do not run in parallel.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	fn()

	return buf.String()
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func requireTestRepo(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}
}

// collectStages runs repo.validate and returns the ordered connect.stage values
// plus the raw response.
func collectStages(t *testing.T, args map[string]any) ([]string, []byte) {
	t.Helper()

	m := NewManager()

	var (
		mu     sync.Mutex
		stages []string
	)
	m.SetEventSink(func(j string) {
		if strings.Contains(j, `"kind":"connect.stage"`) {
			mu.Lock()
			// crude extraction of the stage value for ordering assertions
			for _, s := range []string{"opening", "loading-index", "ready"} {
				if strings.Contains(j, `"stage":"`+s+`"`) {
					stages = append(stages, s)
				}
			}
			mu.Unlock()
		}
	})

	resp := m.Call(mustJSON(t, map[string]any{"op": "repo.validate", "args": args}))

	mu.Lock()
	defer mu.Unlock()

	return append([]string(nil), stages...), resp
}

func TestValidateSucceeds(t *testing.T) {
	requireTestRepo(t)

	stages, resp := collectStages(t, map[string]any{
		"configPath": testConfig,
		"password":   testPassword,
		"source":     testSource,
	})

	if strings.Contains(string(resp), `"error"`) {
		t.Fatalf("validate failed: %s", resp)
	}

	want := []string{"opening", "loading-index", "ready"}
	if strings.Join(stages, ",") != strings.Join(want, ",") {
		t.Errorf("stages = %v; want %v", stages, want)
	}
}

func TestValidateBadPassword(t *testing.T) {
	requireTestRepo(t)

	stages, resp := collectStages(t, map[string]any{
		"configPath": testConfig,
		"password":   "wrong-password",
		"source":     testSource,
	})

	if !strings.Contains(string(resp), CodeBadPassword) {
		t.Errorf("want %s error, got %s", CodeBadPassword, resp)
	}
	// it should have announced "opening" but never reached "ready".
	if len(stages) == 0 || stages[0] != "opening" {
		t.Errorf("stages = %v; want to start with opening", stages)
	}
	for _, s := range stages {
		if s == "ready" {
			t.Error("reached ready despite a bad password")
		}
	}
}

func TestValidateBadSource(t *testing.T) {
	requireTestRepo(t)

	stages, resp := collectStages(t, map[string]any{
		"configPath": testConfig,
		"password":   testPassword,
		"source":     "nobody@nowhere:/does/not/exist",
	})

	if !strings.Contains(string(resp), `"error"`) {
		t.Errorf("want an error for a missing source, got %s", resp)
	}
	for _, s := range stages {
		if s == "ready" {
			t.Error("reached ready despite a missing source snapshot")
		}
	}
}

// A successful connect logs the milestones that let us confirm from the durable
// log which stage was reached — and never writes the repository password.
func TestValidateLogsConnectionMilestonesWithoutPassword(t *testing.T) {
	requireTestRepo(t)

	out := captureLog(t, func() {
		collectStages(t, map[string]any{
			"configPath": testConfig,
			"password":   testPassword,
			"source":     testSource,
		})
	})

	for _, want := range []string{"repo.validate: opening", "credentials accepted", "ready", testSource} {
		if !strings.Contains(out, want) {
			t.Errorf("connect log missing %q; got:\n%s", want, out)
		}
	}
	// SECURITY: the password must never appear in the diagnostic log.
	if strings.Contains(out, testPassword) {
		t.Errorf("password leaked into the connection log:\n%s", out)
	}
}

// When the requested source has no snapshot (the classic "token and path were
// good but connect failed because the source differs per machine" case), the
// log enumerates the sources that DO exist so the user can see the right one.
func TestValidateBadSourceLogsAvailableSources(t *testing.T) {
	requireTestRepo(t)

	out := captureLog(t, func() {
		collectStages(t, map[string]any{
			"configPath": testConfig,
			"password":   testPassword,
			"source":     "nobody@nowhere:/does/not/exist",
		})
	})

	if !strings.Contains(out, "sources present in this repository") {
		t.Errorf("expected the log to enumerate available sources; got:\n%s", out)
	}
	// The real source is the one it should be steering the user toward.
	if !strings.Contains(out, testSource) {
		t.Errorf("expected the real source %q in the available-sources log; got:\n%s", testSource, out)
	}
	if strings.Contains(out, testPassword) {
		t.Errorf("password leaked into the connection log:\n%s", out)
	}
}
