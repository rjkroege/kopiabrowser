package session

// P4 (followup): repo.validate opens the repository the app just configured,
// warms the shared cache (listing the source's latest snapshot), and closes —
// validating credentials/reachability before a domain is added, and emitting
// connect.stage events the app renders as staged progress.

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
)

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
