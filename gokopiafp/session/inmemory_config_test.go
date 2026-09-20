package session

// prompts/096: the ops accept `config` (storage + caching, in memory) instead of
// `configPath`, so storage credentials need never touch disk.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/kopia/kopia/repo"
)

// inMemoryConfig is what the app will pass: the fixture's storage + caching,
// nothing else (client options default per device).
func inMemoryConfig(t *testing.T) json.RawMessage {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	lc, err := repo.LoadConfigFromFile(testConfig)
	if err != nil {
		t.Fatal(err)
	}

	b, err := json.Marshal(map[string]any{"storage": lc.Storage, "caching": lc.Caching})
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func TestOpRepoOpenFromInMemoryConfigMatchesFileOpen(t *testing.T) {
	cfg := inMemoryConfig(t)

	openWith := func(extra map[string]any) map[string]Item {
		m := NewManager()
		args := map[string]any{"password": testPassword, "source": testSource, "stateDir": t.TempDir()}

		for k, v := range extra {
			args[k] = v
		}

		res := call(t, m, map[string]any{"op": "repo.open", "args": args})

		var out struct {
			Handle uint64 `json:"handle"`
		}

		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}

		return enumerate(t, m, out.Handle, "root")
	}

	fromFile := openWith(map[string]any{"configPath": testConfig})
	fromMem := openWith(map[string]any{"config": cfg})

	if len(fromFile) == 0 || len(fromMem) != len(fromFile) {
		t.Fatalf("root entries: file=%d in-memory=%d", len(fromFile), len(fromMem))
	}

	for name := range fromFile {
		if _, ok := fromMem[name]; !ok {
			t.Fatalf("in-memory open is missing %q", name)
		}
	}
}

func TestOpsAcceptInMemoryConfig(t *testing.T) {
	cfg := inMemoryConfig(t)
	m := NewManager()

	call(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"config": cfg, "password": testPassword, "source": testSource},
	})

	sources := call(t, m, map[string]any{
		"op":   "repo.sources",
		"args": map[string]any{"config": cfg, "password": testPassword},
	})
	if !strings.Contains(string(sources), testSource) {
		t.Fatalf("repo.sources did not list %q: %s", testSource, sources)
	}

	call(t, m, map[string]any{
		"op":   "source.listDir",
		"args": map[string]any{"config": cfg, "password": testPassword, "source": testSource},
	})
}

func TestInMemoryConfigErrors(t *testing.T) {
	cfg := inMemoryConfig(t)
	m := NewManager()

	// neither configPath nor config
	callExpectError(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"password": testPassword, "source": testSource},
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op":   "repo.open",
		"args": map[string]any{"password": testPassword, "source": testSource, "stateDir": t.TempDir()},
	}, CodeInvalidRequest)

	// wrong password is classified exactly as for a config file
	callExpectError(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"config": cfg, "password": "wrong-password", "source": testSource},
	}, CodeBadPassword)

	// malformed config
	callExpectError(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"config": json.RawMessage(`{"storage": 7}`), "password": testPassword, "source": testSource},
	}, CodeOpFailed)
}

// The in-memory config holds credentials: describe() feeds log lines and must
// never include it.
func TestRepoSourceDescribeNeverLeaksTheConfig(t *testing.T) {
	s := repoSource{Config: json.RawMessage(`{"storage":{"config":{"secretAccessKey":"SHHH-SECRET"}}}`)}

	if d := s.describe(); strings.Contains(d, "SHHH") || strings.Contains(d, "secretAccessKey") {
		t.Fatalf("describe leaks the config: %q", d)
	}
}

func TestOpenFromInMemoryConfigCreatesNoFilesInWorkingDirectory(t *testing.T) {
	cfg := inMemoryConfig(t)

	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { os.Chdir(old) }) //nolint:errcheck

	m := NewManager()
	call(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"config": cfg, "password": testPassword, "source": testSource},
	})

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Fatalf("in-memory open left files in the working directory: %v", entries)
	}
}
