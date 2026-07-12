package session

// Switching the active repository (runbook §1 / this change): the App Group
// container holds ONE kopia config + cache, and DomainSession.open resolves it
// through a single shared path. This test proves the session/FFI layer cleanly
// supports pointing successive domains at *different* repositories, provided
// each open gets its own config path and its own per-domain state directory —
// the invariant the Swift switch flow must preserve. It builds two independent
// filesystem repositories in-process (distinct content), opens each through the
// Manager, and asserts each session sees only its own repo's content and that
// neither repo's snapshots leak into the other.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/kopia/kopia/fs/localfs"
	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob/filesystem"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/snapshotfs"
)

// buildRepo creates a fresh filesystem-backed kopia repository holding one
// snapshot of `files`, and returns the config path, source string, and
// password needed to open it (the same three the extension threads into
// repo.open). Everything lives under t.TempDir(), so repos are fully isolated.
func buildRepo(t *testing.T, files map[string]string) (configPath, source, password string) {
	t.Helper()

	ctx := context.Background()
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	srcDir := filepath.Join(dir, "source")
	cacheDir := filepath.Join(dir, "cache")

	for _, d := range []string{repoDir, srcDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	for name, body := range files {
		p := filepath.Join(srcDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	password = "switch-test-pw"
	configPath = filepath.Join(dir, "config")

	st, err := filesystem.New(ctx, &filesystem.Options{Path: repoDir}, false)
	if err != nil {
		t.Fatalf("filesystem.New: %v", err)
	}

	if err := repo.Initialize(ctx, st, nil, password); err != nil {
		t.Fatalf("repo.Initialize: %v", err)
	}

	// Non-zero cache sizes: a set cache dir with zero size builds a nil
	// persistent cache that crashes on first fetch (the bug fixed alongside
	// this test). Mirror the app's import defaults.
	opt := &repo.ConnectOptions{
		CachingOptions: content.CachingOptions{
			CacheDirectory:         cacheDir,
			ContentCacheSizeBytes:  100 << 20,
			MetadataCacheSizeBytes: 100 << 20,
		},
	}
	if err := repo.Connect(ctx, configPath, st, password, opt); err != nil {
		t.Fatalf("repo.Connect: %v", err)
	}

	source = fmt.Sprintf("test@switch:%s", srcDir)

	rep, err := repo.Open(ctx, configPath, password, nil)
	if err != nil {
		t.Fatalf("repo.Open: %v", err)
	}
	defer rep.Close(ctx) //nolint:errcheck

	si, err := snapshot.ParseSourceInfo(source, "", "")
	if err != nil {
		t.Fatalf("ParseSourceInfo: %v", err)
	}

	err = repo.WriteSession(ctx, rep, repo.WriteSessionOptions{Purpose: "switch-test seed"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			ent, err := localfs.NewEntry(srcDir)
			if err != nil {
				return err
			}

			policyTree, err := policy.TreeForSource(ctx, w, si)
			if err != nil {
				return err
			}

			man, err := snapshotfs.NewUploader(w).Upload(ctx, ent, policyTree, si)
			if err != nil {
				return err
			}

			man.Source = si
			_, err = snapshot.SaveSnapshot(ctx, w, man)

			return err
		})
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	return configPath, source, password
}

// openHandle opens a repo.open session through the Manager with its own state
// directory, returning the handle. Mirrors what DomainSession.open does.
func openHandle(t *testing.T, m *Manager, configPath, source, password string) uint64 {
	t.Helper()

	resp := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": configPath,
			"password":   password,
			"source":     source,
			"stateDir":   t.TempDir(), // per-domain state, as in production
		},
	})

	var out struct {
		Handle uint64 `json:"handle"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		t.Fatalf("decode repo.open: %v", err)
	}

	return out.Handle
}

func TestSwitchRepositories(t *testing.T) {
	ctx := context.Background()

	configA, sourceA, pwA := buildRepo(t, map[string]string{"alpha.txt": "ALPHA repo A"})
	configB, sourceB, pwB := buildRepo(t, map[string]string{"bravo.txt": "BRAVO repo B"})

	m := NewManager()

	// --- open repo A, verify only A's content is visible ---
	hA := openHandle(t, m, configA, sourceA, pwA)
	rootA := enumerate(t, m, hA, "root")

	if _, ok := rootA["alpha.txt"]; !ok {
		t.Errorf("repo A root missing alpha.txt; got %v", keys(rootA))
	}
	if _, ok := rootA["bravo.txt"]; ok {
		t.Error("repo A leaked repo B's bravo.txt")
	}

	// close A (releases its state), as the extension does when its domain goes
	call(t, m, map[string]any{"op": "repo.close", "handle": hA})

	// --- switch: open repo B, verify only B's content is visible ---
	hB := openHandle(t, m, configB, sourceB, pwB)
	rootB := enumerate(t, m, hB, "root")

	if _, ok := rootB["bravo.txt"]; !ok {
		t.Errorf("repo B root missing bravo.txt; got %v", keys(rootB))
	}
	if _, ok := rootB["alpha.txt"]; ok {
		t.Error("repo B leaked repo A's alpha.txt — switch did not isolate repos")
	}

	// --- both repos remain independent: neither lists the other's source ---
	sB, ok := m.session(hB)
	if !ok {
		t.Fatal("no session B")
	}

	infosB, err := sB.repo.ListSnapshotManifests(ctx, sourceA)
	if err != nil {
		t.Fatalf("list A's source in repo B: %v", err)
	}
	if len(infosB) != 0 {
		t.Errorf("repo B knows repo A's source (%d manifests) — repos not isolated", len(infosB))
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": hB})
}

func keys(m map[string]Item) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	return out
}
