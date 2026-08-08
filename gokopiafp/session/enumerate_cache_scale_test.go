package session

// TestDirEnumerateReplayTouchesNoRepoAtScale is the scale-test half of
// documents/kopia-repo-backed-index.md Step 5: it reproduces the shape of a
// reconciliation storm (fileproviderd re-enumerating a domain it already
// fully knows, per documents/fileproviderd-runs-forever.md) and asserts the second
// full walk costs zero additional repo round trips. Without the cache, every
// directory pays a live repo.ReadDir on every re-enumeration, which is
// exactly the cost the incidents measured at ~7 items/sec against a remote
// backend.

import (
	"fmt"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

func TestDirEnumerateReplayTouchesNoRepoAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped in -short mode")
	}

	const nDirs = 2000
	const filesPerDir = 5

	fake := newFakeRepo()
	source := "test@kopiabrowser:/fake/" + t.Name()

	rootChildren := make([][]byte, 0, nDirs)

	for i := 0; i < nDirs; i++ {
		dOID := mintOID('d', []byte(fmt.Sprintf("dir%d", i)))
		dName := fmt.Sprintf("d%05d", i)

		children := make([][]byte, 0, filesPerDir)

		for j := 0; j < filesPerDir; j++ {
			fOID := mintOID('f', []byte(fmt.Sprintf("dir%d-file%d", i, j)))
			content := []byte(fmt.Sprintf("content-%d-%d", i, j))
			fake.files[fOID.String()] = content
			children = append(children, fileEntryJSON(fmt.Sprintf("f%02d.txt", j), fOID, int64(len(content)), time.Now()))
		}

		fake.dirs[dOID.String()] = children
		rootChildren = append(rootChildren, dirEntryJSON(dName, dOID))
	}

	rootOID := mintOID('d', []byte("root"))
	fake.dirs[rootOID.String()] = rootChildren

	fake.seq++
	fake.snaps = append(fake.snaps, gokopiafp.ManifestInfo{
		ID:        fmt.Sprintf("s%03d", fake.seq),
		Source:    source,
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", rootOID),
	})

	m := NewManager()
	handle := openOnFake(t, m, fake, source)

	// First (cold) walk: root, then every subdirectory. This is what
	// populates the store — and what a real reconciliation would already
	// have done before a storm re-drives it. Root also carries the synthetic
	// (non-store) .snapshots entry, which is out of scope here.
	subdirs := enumerate(t, m, handle, "root")
	delete(subdirs, SnapshotsName)

	if len(subdirs) != nDirs {
		t.Fatalf("root has %d children (excluding .snapshots), want %d", len(subdirs), nDirs)
	}

	for _, it := range subdirs {
		enumerate(t, m, handle, it.ID)
	}

	totalReadDirCalls := func() int {
		n := fake.readDirCallCount(rootOID.String())
		for i := 0; i < nDirs; i++ {
			n += fake.readDirCallCount(mintOID('d', []byte(fmt.Sprintf("dir%d", i))).String())
		}

		return n
	}

	if got := totalReadDirCalls(); got != nDirs+1 {
		t.Fatalf("ReadDir calls after cold walk = %d, want %d (one per directory)", got, nDirs+1)
	}

	// Replay: re-enumerate the exact same tree, as fileproviderd does during
	// a reconciliation storm. Every directory's Base ObjectID is unchanged,
	// so this must cost zero additional repo round trips.
	enumerate(t, m, handle, "root")

	for _, it := range subdirs {
		enumerate(t, m, handle, it.ID)
	}

	if got := totalReadDirCalls(); got != nDirs+1 {
		t.Errorf("ReadDir calls after replay = %d, want unchanged %d (replay must be repo-free)", got, nDirs+1)
	}
}
