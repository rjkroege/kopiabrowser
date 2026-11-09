package gokopiafp

// Per-repository kopia cache folders (prompts/137).
//
// The in-memory config names one cache directory per container, shared by every
// domain. kopia keys nothing in it by repository: a repository recreated at the
// same storage location (the VM test fixture, `make vm-fixture`) or a different
// repository attached in its place leaves the old repository's cached format
// blob and index blobs behind, and kopia then fails with "decrypt blob" /
// "message authentication failed" until the cache is deleted by hand.
//
// So OpenRepositoryFromConfig treats the configured directory as a base and
// gives kopia <base>/<hex uniqueID>, the repository's own random ID read fresh
// from its format blob. A different repository can never read another's cache,
// and folders left by other repositories are removed.

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/format"
	"github.com/kopia/kopia/repo/logging"
)

var cacheLog = logging.Module("kopiabrowser/repocache")

// byteBuffer is a blob.OutputBuffer (kopia's own gather buffer is internal).
type byteBuffer struct{ bytes.Buffer }

func (b *byteBuffer) Length() int { return b.Len() }

// readUniqueID reads the repository's unique ID from its format blob, straight
// from storage (never from a cache, since a cached copy may be the stale one).
// The ID is stored in the clear, so no password is needed. A missing format
// blob reports repo.ErrRepositoryNotInitialized, as kopia's own open does.
func readUniqueID(ctx context.Context, si blob.ConnectionInfo) ([]byte, error) {
	st, err := blob.NewStorage(ctx, si, false)
	if err != nil {
		return nil, errors.Wrap(err, "cannot open storage")
	}
	defer st.Close(ctx) //nolint:errcheck

	var b byteBuffer

	if err := st.GetBlob(ctx, format.KopiaRepositoryBlobID, 0, -1, &b); err != nil {
		if errors.Is(err, blob.ErrBlobNotFound) {
			return nil, repo.ErrRepositoryNotInitialized
		}

		return nil, errors.Wrap(err, "reading format blob")
	}

	f, err := format.ParseKopiaRepositoryJSON(b.Bytes())
	if err != nil {
		return nil, err
	}

	if len(f.UniqueID) == 0 {
		return nil, errors.New("format blob has no unique ID")
	}

	return f.UniqueID, nil
}

// repoCacheDirName is the folder name under the base cache directory for a
// repository with this unique ID.
func repoCacheDirName(uniqueID []byte) string { return hex.EncodeToString(uniqueID) }

// isRepoCacheDirName reports whether name is shaped like a repoCacheDirName
// (the hex of a format.UniqueIDLengthBytes ID). Only such names are ever
// pruned, so pruning cannot touch anything kopia or anyone else put in base.
func isRepoCacheDirName(name string) bool {
	if len(name) != 2*format.UniqueIDLengthBytes {
		return false
	}

	_, err := hex.DecodeString(name)

	return err == nil
}

// pruneOtherRepoCaches removes base's per-repository folders other than keep.
// Best effort: a failure leaves a stale folder that can never be read by the
// wrong repository, so it only costs disk space.
func pruneOtherRepoCaches(ctx context.Context, base, keep string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}

	for _, e := range entries {
		if !e.IsDir() || e.Name() == keep || !isRepoCacheDirName(e.Name()) {
			continue
		}

		if err := os.RemoveAll(filepath.Join(base, e.Name())); err != nil {
			cacheLog(ctx).Warnf("removing another repository's cache %v: %v", e.Name(), err)
		} else {
			cacheLog(ctx).Infof("removed another repository's cache %v", e.Name())
		}
	}
}

// withRepoCacheDir returns a copy of lc whose cache directory is the
// per-repository folder under lc's configured one, and prunes the folders of
// other repositories. lc is returned unchanged when it has no cache directory.
func withRepoCacheDir(ctx context.Context, lc *repo.LocalConfig) (*repo.LocalConfig, error) {
	if lc.Caching == nil || lc.Caching.CacheDirectory == "" {
		return lc, nil
	}

	id, err := readUniqueID(ctx, *lc.Storage)
	if err != nil {
		return nil, err
	}

	base := lc.Caching.CacheDirectory
	name := repoCacheDirName(id)

	pruneOtherRepoCaches(ctx, base, name)

	out := *lc
	out.Caching = lc.Caching.CloneOrDefault()
	out.Caching.CacheDirectory = filepath.Join(base, name)

	return &out, nil
}
