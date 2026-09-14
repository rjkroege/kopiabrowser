package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func requireSqlite3(t *testing.T) {
	t.Helper()

	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 CLI not found on PATH, skipping")
	}
}

// createTestReconciliationDB creates a real sqlite database at path with an
// empty reconciliation_table — enough for sanityCheckReconciliationDB's
// query to succeed, matching what a genuine (if otherwise empty)
// fileproviderd database looks like.
func createTestReconciliationDB(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sqlite3", path, "CREATE TABLE reconciliation_table (is_pending INTEGER);")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("creating test db at %s: %v: %s", path, err, out)
	}
}

// withFakeHome points os.UserHomeDir() (which reads $HOME directly on
// Unix) at a fresh temp directory for the duration of the test, so
// discoverReconciliationDB's glob under
// "$HOME/Library/Application Support/FileProvider/" is fully sandboxed
// from this machine's real, live FileProvider state.
func withFakeHome(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)

	return home
}

func fileProviderDBPath(home, uuid string) string {
	return filepath.Join(home, "Library", "Application Support", "FileProvider", uuid, "database", "db")
}

func TestDiscoverReconciliationDBPicksFreshestValidCandidate(t *testing.T) {
	requireSqlite3(t)

	home := withFakeHome(t)

	stalePath := fileProviderDBPath(home, "STALE-UUID")
	freshPath := fileProviderDBPath(home, "FRESH-UUID")

	createTestReconciliationDB(t, stalePath)

	// Distinct, later mtime — some filesystems only resolve mtime to the
	// second, so sleep past that rather than relying on sub-second
	// ordering.
	time.Sleep(1100 * time.Millisecond)
	createTestReconciliationDB(t, freshPath)

	src, err := discoverReconciliationDB(context.Background())
	if err != nil {
		t.Fatalf("discoverReconciliationDB: %v", err)
	}

	if src.Path != freshPath {
		t.Errorf("discovered %q, want the freshest candidate %q", src.Path, freshPath)
	}

	if !src.AutoDiscovered {
		t.Error("AutoDiscovered = false, want true")
	}

	if !src.OK {
		t.Error("OK = false, want true")
	}
}

func TestDiscoverReconciliationDBSkipsInvalidDatabases(t *testing.T) {
	requireSqlite3(t)

	home := withFakeHome(t)

	junkPath := fileProviderDBPath(home, "JUNK-UUID")
	if err := os.MkdirAll(filepath.Dir(junkPath), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(junkPath, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := discoverReconciliationDB(context.Background()); err == nil {
		t.Error("discoverReconciliationDB found a candidate among only-invalid databases, want an error")
	}
}

func TestDiscoverReconciliationDBSkipsDatabaseMissingReconciliationTable(t *testing.T) {
	requireSqlite3(t)

	home := withFakeHome(t)

	path := fileProviderDBPath(home, "WRONG-SCHEMA-UUID")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sqlite3", path, "CREATE TABLE some_other_table (x INTEGER);")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("creating test db: %v: %s", err, out)
	}

	if _, err := discoverReconciliationDB(context.Background()); err == nil {
		t.Error("discoverReconciliationDB found a candidate whose schema has no reconciliation_table, want an error")
	}
}

func TestDiscoverReconciliationDBNoCandidates(t *testing.T) {
	withFakeHome(t)

	if _, err := discoverReconciliationDB(context.Background()); err == nil {
		t.Error("discoverReconciliationDB with no FileProvider directory at all found something, want an error")
	}
}

func TestSetAndGetReconciliationSource(t *testing.T) {
	s := NewStore(10)

	if got := s.ReconciliationSource(); got.OK {
		t.Errorf("fresh Store's ReconciliationSource = %+v, want OK=false", got)
	}

	src := ReconciliationSource{Path: "/some/path", AutoDiscovered: true, OK: true}
	s.SetReconciliationSource(src)

	if got := s.ReconciliationSource(); got != src {
		t.Errorf("ReconciliationSource() = %+v, want %+v", got, src)
	}

	if got := s.Summary().ReconciliationSource; got != src {
		t.Errorf("Summary().ReconciliationSource = %+v, want %+v", got, src)
	}
}
