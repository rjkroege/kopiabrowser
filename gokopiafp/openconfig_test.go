package gokopiafp

// prompts/096: opening a repository from an in-memory config. Runs against the
// P0 fixture (tools/mkrepo.sh) and skips with an instruction when it is absent.

import (
	"context"
	"os"
	"testing"

	"github.com/kopia/kopia/repo"
)

func TestOpenRepositoryFromConfigMatchesFileOpen(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := context.Background()

	// The same configuration the file holds, but handed over in memory.
	lc, err := repo.LoadConfigFromFile(testConfig)
	if err != nil {
		t.Fatal(err)
	}

	fromFile, err := OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	defer fromFile.Close(ctx) //nolint:errcheck

	fromMem, err := OpenRepositoryFromConfig(ctx, lc, testPassword)
	if err != nil {
		t.Fatalf("OpenRepositoryFromConfig: %v", err)
	}
	defer fromMem.Close(ctx) //nolint:errcheck

	want, err := fromFile.ListSnapshotManifests(ctx, testSource)
	if err != nil {
		t.Fatal(err)
	}

	got, err := fromMem.ListSnapshotManifests(ctx, testSource)
	if err != nil {
		t.Fatal(err)
	}

	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("manifests: file=%d in-memory=%d", len(want), len(got))
	}

	for i := range want {
		if got[i].ID != want[i].ID {
			t.Fatalf("manifest %d: in-memory %s != file %s", i, got[i].ID, want[i].ID)
		}
	}
}

func TestOpenRepositoryFromConfigRejectsBadInput(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := context.Background()

	lc, err := repo.LoadConfigFromFile(testConfig)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := OpenRepositoryFromConfig(ctx, lc, "wrong-password"); err == nil {
		t.Fatal("wrong password opened the repository")
	}

	if _, err := OpenRepositoryFromConfig(ctx, nil, testPassword); err == nil {
		t.Fatal("nil config opened a repository")
	}

	if _, err := OpenRepositoryFromConfig(ctx, &repo.LocalConfig{}, testPassword); err == nil {
		t.Fatal("config without storage opened a repository")
	}

	relative := *lc
	ci := *lc.Storage
	relative.Storage = &ci
	relative.Caching = lc.Caching.CloneOrDefault()
	relative.Caching.CacheDirectory = "relative/cache"

	if _, err := OpenRepositoryFromConfig(ctx, &relative, testPassword); err == nil {
		t.Fatal("relative cache directory accepted without a config file")
	}

}
