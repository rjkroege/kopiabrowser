package session

// Error-path coverage (design P8): repo.open failures must produce the
// actionable codes the extension maps to user-facing messages.

import (
	"encoding/json"
	"os"
	"testing"
)

func openError(t *testing.T, m *Manager, args map[string]any) *errorBody {
	t.Helper()

	data, _ := json.Marshal(map[string]any{"op": "repo.open", "args": args}) //nolint:errcheck

	var resp response
	if err := json.Unmarshal(m.Call(data), &resp); err != nil {
		t.Fatalf("decoding: %v", err)
	}

	if resp.Error == nil {
		t.Fatal("repo.open unexpectedly succeeded")
	}

	return resp.Error
}

func TestOpenWrongPassword(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	e := openError(t, NewManager(), map[string]any{
		"configPath": testConfig,
		"password":   "definitely-wrong",
		"source":     testSource,
		"stateDir":   t.TempDir(),
	})

	if e.Code != CodeBadPassword {
		t.Errorf("code = %q (%s), want %q", e.Code, e.Message, CodeBadPassword)
	}
}

func TestOpenMissingConfig(t *testing.T) {
	e := openError(t, NewManager(), map[string]any{
		"configPath": filepathJoin(t.TempDir(), "does-not-exist"),
		"password":   "x",
		"source":     testSource,
		"stateDir":   t.TempDir(),
	})

	if e.Code != CodeRepoNotFound && e.Code != CodeOpFailed {
		t.Errorf("code = %q (%s), want repo-not-found/op-failed", e.Code, e.Message)
	}
}

func TestUnreachableClassification(t *testing.T) {
	// unit-check the heuristic used for offline backends (e.g. Storj offline)
	for _, msg := range []string{
		"dial tcp: lookup gateway.storjshare.io: no such host",
		"Get \"https://…\": dial tcp 1.2.3.4:443: connect: connection refused",
		"context deadline exceeded (i/o timeout)",
	} {
		if !isUnreachable(errString2(msg)) {
			t.Errorf("message %q not classified unreachable", msg)
		}
	}

	if isUnreachable(errString2("invalid repository password")) {
		t.Error("password error misclassified as unreachable")
	}
}

// small helpers to avoid extra imports in this file
func filepathJoin(a, b string) string { return a + "/" + b }

type stringError string

func (e stringError) Error() string { return string(e) }

func errString2(s string) error { return stringError(s) }
