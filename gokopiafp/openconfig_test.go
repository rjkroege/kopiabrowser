package gokopiafp

// prompts/096: opening a repository from an in-memory config. Runs against the
// P0 fixture (tools/mkrepo.sh) and skips with an instruction when it is absent.

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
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

// prompts/137: the configured cache directory is a base; kopia gets a folder
// named after the repository's unique ID. A recreated repository at the same
// location used to read the old one's cached format/index blobs and fail with
// "decrypt blob". Here a bogus format blob sits where the old flat layout
// would have kept it (kopia trusts a cached one for 15 minutes), plus another
// repository's folder, which must be removed, and an unrelated folder, which
// must be left alone.
func TestOpenRepositoryFromConfigUsesPerRepositoryCache(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := context.Background()

	lc, err := repo.LoadConfigFromFile(testConfig)
	if err != nil {
		t.Fatal(err)
	}

	base := t.TempDir()
	lc.Caching = lc.Caching.CloneOrDefault()
	lc.Caching.CacheDirectory = base

	bogus := []byte(`{"tool":"x","uniqueID":"AAAA","keyAlgo":"scrypt-65536-8-1","encryption":"AES256_GCM","encryptedBlockFormat":"AAAA"}`)
	if err := os.WriteFile(filepath.Join(base, "kopia.repository"), bogus, 0o600); err != nil {
		t.Fatal(err)
	}

	other := filepath.Join(base, strings.Repeat("ab", 32))
	unrelated := filepath.Join(base, "not-a-repository")

	for _, d := range []string{other, unrelated} {
		if err := os.MkdirAll(filepath.Join(d, "indexes"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	r, err := OpenRepositoryFromConfig(ctx, lc, testPassword)
	if err != nil {
		t.Fatalf("OpenRepositoryFromConfig: %v", err)
	}
	defer r.Close(ctx) //nolint:errcheck

	if lc.Caching.CacheDirectory != base {
		t.Fatalf("caller's config changed: %q", lc.Caching.CacheDirectory)
	}

	if _, err := r.ListSnapshotManifests(ctx, testSource); err != nil {
		t.Fatal(err)
	}

	id, err := r.UniqueID()
	if err != nil {
		t.Fatal(err)
	}

	mine := filepath.Join(base, hex.EncodeToString(id))
	if _, err := os.Stat(filepath.Join(mine, "kopia.repository")); err != nil {
		t.Fatalf("format blob not cached in the per-repository folder: %v", err)
	}

	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("another repository's cache folder survived: %v", err)
	}

	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated folder removed: %v", err)
	}
}

func TestIsRepoCacheDirName(t *testing.T) {
	for name, want := range map[string]bool{
		strings.Repeat("0f", 32): true,
		strings.Repeat("0f", 16): false,
		strings.Repeat("zz", 32): false,
		"indexes":                false,
		"":                       false,
	} {
		if got := isRepoCacheDirName(name); got != want {
			t.Errorf("isRepoCacheDirName(%q) = %v, want %v", name, got, want)
		}
	}
}
