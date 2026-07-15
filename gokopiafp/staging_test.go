package gokopiafp

// SweepStaging reclaims a snapshot staging directory left behind by a run that
// was killed mid-upload (its hard links keep the frozen 140 MB inode alive even
// after the delta file is committed). It runs at domain open, when no snapshot
// is in flight, so removing the whole tree is safe.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestSweepStaging(t *testing.T) {
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close() //nolint:errcheck

	root := filepath.Join(filepath.Dir(st.DeltaDir()), "staging")
	leftover := filepath.Join(root, "1784109646107466000")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "i893"), []byte("frozen"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SweepStaging(st); err != nil {
		t.Fatalf("SweepStaging: %v", err)
	}

	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("staging root not removed: %v", err)
	}

	// Sweeping when nothing is there is a no-op, not an error.
	if err := SweepStaging(st); err != nil {
		t.Errorf("SweepStaging on absent dir: %v", err)
	}
}
