// Package gokopiafp is the Go core of the KopiaBrowser FileProvider
// extension (prompts/design.md §3): it exposes the small slice of the kopia API the
// Swift layer needs, with types shaped for the C FFI added in P3 (DirEntry
// values travel as shallow-placeholder-compatible JSON, file content fills
// caller-provided buffers).
package gokopiafp

import (
	"context"
	"io"
	"path/filepath"
	"sort"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/manifest"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/snapshotfs"
)

// Repo is an open kopia repository. It holds two independent handles to the
// same repository so a minutes-long upload doesn't contend with content
// reification on one shared handle (perf-improvement #3): read serves
// reification, enumeration, history and polling; upload serves snapshot
// creation (WriteSession/Upload) and the reads that commit its result.
type Repo struct {
	read   repo.Repository
	upload repo.Repository
}

// ManifestInfo describes one snapshot manifest, FFI-ready.
type ManifestInfo struct {
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	StartTime   time.Time `json:"startTime"`
	Description string    `json:"description,omitempty"`
	// Parent is the manifest ID this snapshot's store base was built from
	// (tagLineageParent, set by Repo.CreateSnapshot), empty for a manifest
	// KopiaBrowser didn't create (e.g. CLI-made) or that predates this
	// tagging. Used by rebaseDir's lineage descent check
	// (prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md)
	// to tell a legitimate downstream recreation of a deleted name apart from
	// a stale second writer's manifest that never saw the delete.
	Parent string `json:"parent,omitempty"`
	// RootEntry is the snapshot root as placeholder-compatible DirEntry JSON.
	RootEntry []byte `json:"rootEntry"`
}

// tagLineageParent is the manifest.Tags key Repo.CreateSnapshot sets to the
// store's baseManifest at the moment it started the upload (see ManifestInfo.Parent).
const tagLineageParent = "kb.parent"

// OpenRepository opens the kopia repository described by the config file,
// establishing the separate read and upload handles (perf-improvement #3).
func OpenRepository(ctx context.Context, configPath, password string) (*Repo, error) {
	read, err := repo.Open(ctx, configPath, password, &repo.Options{})
	if err != nil {
		return nil, errors.Wrap(err, "opening repository (read)")
	}

	upload, err := repo.Open(ctx, configPath, password, &repo.Options{})
	if err != nil {
		read.Close(ctx) //nolint:errcheck
		return nil, errors.Wrap(err, "opening repository (upload)")
	}

	return &Repo{read: read, upload: upload}, nil
}

// OpenRepositoryFromConfig is OpenRepository for a configuration that exists
// only in memory (prompts/096): no config file is read or written, so the
// storage credentials never touch disk. lc carries `storage` and `caching`
// (its cache directory must be absolute); client options default per device.
// The cache directory is a base: kopia gets a folder under it named after the
// repository's unique ID, and other repositories' folders are removed (see
// withRepoCacheDir, prompts/137).
func OpenRepositoryFromConfig(ctx context.Context, lc *repo.LocalConfig, password string) (*Repo, error) {
	if lc == nil || lc.Storage == nil {
		return nil, errors.New("in-memory config needs a storage section")
	}

	if lc.Caching != nil && lc.Caching.CacheDirectory != "" && !filepath.IsAbs(lc.Caching.CacheDirectory) {
		return nil, errors.New("cache directory must be absolute when there is no config file")
	}

	lc, err := withRepoCacheDir(ctx, lc)
	if err != nil {
		return nil, errors.Wrap(err, "opening repository (cache)")
	}

	read, err := repo.OpenWithLocalConfig(ctx, lc, password, &repo.Options{})
	if err != nil {
		return nil, errors.Wrap(err, "opening repository (read)")
	}

	upload, err := repo.OpenWithLocalConfig(ctx, lc, password, &repo.Options{})
	if err != nil {
		read.Close(ctx) //nolint:errcheck
		return nil, errors.Wrap(err, "opening repository (upload)")
	}

	return &Repo{read: read, upload: upload}, nil
}

// Close releases both repository handles.
func (r *Repo) Close(ctx context.Context) error {
	rerr := r.read.Close(ctx)
	uerr := r.upload.Close(ctx)

	if rerr != nil {
		return errors.Wrap(rerr, "closing repository (read)")
	}

	return errors.Wrap(uerr, "closing repository (upload)")
}

// UniqueID returns the repository's own persistent identity
// (repo.Repository.UniqueID()), independent of the config file path. Tools
// that cache derived data per-repository (e.g. kopia-paths, prompts/028-kopia-paths-cli.md
// §10) key on this instead of the config path so that "switch repository"
// (prompts/runbook.md §1, which overwrites the config file in place) starts a fresh
// cache rather than serving stale results through a reused path.
func (r *Repo) UniqueID() ([]byte, error) {
	dr, ok := r.read.(repo.DirectRepository)
	if !ok {
		return nil, errors.New("repository handle does not expose UniqueID (not a direct repository)")
	}

	return dr.UniqueID(), nil
}

// Refresh makes externally-created snapshots (e.g. taken by another kopia
// client) visible to the read handle, which serves listing/history/polling.
// Kopia caches the manifest set at open, so listing without a refresh misses
// manifests created since (design Q4 polling relies on this).
func (r *Repo) Refresh(ctx context.Context) error {
	return errors.Wrap(r.read.Refresh(ctx), "refreshing repository")
}

// ListSnapshotManifests returns the manifests for source (fully qualified
// "user@host:/path"), oldest first. An empty source lists all manifests in
// the repository.
func (r *Repo) ListSnapshotManifests(ctx context.Context, source string) ([]ManifestInfo, error) {
	var (
		manifests []*snapshot.Manifest
		err       error
	)

	if source == "" {
		ids, lerr := snapshot.ListSnapshotManifests(ctx, r.read, nil, nil)
		if lerr != nil {
			return nil, errors.Wrap(lerr, "listing snapshot manifests")
		}

		manifests, err = snapshot.LoadSnapshots(ctx, r.read, ids)
		if err != nil {
			return nil, errors.Wrap(err, "loading snapshot manifests")
		}
	} else {
		si, perr := snapshot.ParseSourceInfo(source, "", "")
		if perr != nil {
			return nil, errors.Wrapf(perr, "parsing source %q", source)
		}

		manifests, err = snapshot.ListSnapshots(ctx, r.read, si)
		if err != nil {
			return nil, errors.Wrapf(err, "listing snapshots for %q", source)
		}
	}

	sort.Slice(manifests, func(i, j int) bool {
		if manifests[i].StartTime != manifests[j].StartTime {
			return manifests[i].StartTime < manifests[j].StartTime
		}

		return manifests[i].ID < manifests[j].ID
	})

	infos := make([]ManifestInfo, 0, len(manifests))

	for _, m := range manifests {
		rootJSON, eerr := EncodeDirEntry(m.RootEntry)
		if eerr != nil {
			return nil, eerr
		}

		infos = append(infos, ManifestInfo{
			ID:          string(m.ID),
			Source:      m.Source.String(),
			StartTime:   m.StartTime.ToTime(),
			Description: m.Description,
			Parent:      m.Tags[tagLineageParent],
			RootEntry:   rootJSON,
		})
	}

	return infos, nil
}

// ManifestRoot returns the root DirEntry (placeholder-compatible JSON) of a
// single snapshot manifest, identified by its manifest ID.
func (r *Repo) ManifestRoot(ctx context.Context, manifestID string) ([]byte, error) {
	m, err := snapshot.LoadSnapshot(ctx, r.read, manifest.ID(manifestID))
	if err != nil {
		return nil, errors.Wrapf(err, "loading manifest %q", manifestID)
	}

	return EncodeDirEntry(m.RootEntry)
}

// LoadManifestInfo loads a single manifest by ID, including its lineage
// Parent tag — used to walk a manifest's ancestry one hop at a time (rebaseDir's
// lineage descent check) without needing it present in any particular listing.
func (r *Repo) LoadManifestInfo(ctx context.Context, manifestID string) (ManifestInfo, error) {
	m, err := snapshot.LoadSnapshot(ctx, r.read, manifest.ID(manifestID))
	if err != nil {
		return ManifestInfo{}, errors.Wrapf(err, "loading manifest %q", manifestID)
	}

	rootJSON, err := EncodeDirEntry(m.RootEntry)
	if err != nil {
		return ManifestInfo{}, err
	}

	return ManifestInfo{
		ID:          string(m.ID),
		Source:      m.Source.String(),
		StartTime:   m.StartTime.ToTime(),
		Description: m.Description,
		Parent:      m.Tags[tagLineageParent],
		RootEntry:   rootJSON,
	}, nil
}

// ErrNoSnapshots means a listing succeeded and the source has no snapshots
// in the repository (prompts/075). A failed listing never returns it.
var ErrNoSnapshots = errors.New("source has no snapshots in the repository")

// LatestSnapshot returns the most recent manifest for the source.
func (r *Repo) LatestSnapshot(ctx context.Context, source string) (ManifestInfo, error) {
	infos, err := r.ListSnapshotManifests(ctx, source)
	if err != nil {
		return ManifestInfo{}, err
	}

	if len(infos) == 0 {
		return ManifestInfo{}, errors.Wrapf(ErrNoSnapshots, "source %q", source)
	}

	return infos[len(infos)-1], nil
}

// ReadDir lists the children of the directory described by
// dirEntryJSON (placeholder-compatible DirEntry JSON), each encoded the same
// way, in the repository's storage order (sorted by name).
func (r *Repo) ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error) {
	return readDirWith(ctx, r.read, dirEntryJSON)
}

// readDirWith is ReadDir against a specific handle. Browsing/history use the
// read handle; the snapshot commit reads the just-uploaded tree through the
// upload handle, which already has the new content.
func readDirWith(ctx context.Context, rep repo.Repository, dirEntryJSON []byte) ([][]byte, error) {
	de, err := DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return nil, err
	}

	if de.Type != snapshot.EntryTypeDirectory {
		return nil, errors.Errorf("ReadDir on non-directory entry %q (type %q)", de.Name, de.Type)
	}

	dir, ok := snapshotfs.EntryFromDirEntry(rep, de).(fs.Directory)
	if !ok {
		return nil, errors.Errorf("entry %q did not yield a directory", de.Name)
	}

	var children [][]byte

	err = fs.IterateEntries(ctx, dir, func(_ context.Context, e fs.Entry) error {
		hde, ok := e.(snapshot.HasDirEntry)
		if !ok {
			return errors.Errorf("child %q does not expose a DirEntry", e.Name())
		}

		childJSON, cerr := EncodeDirEntry(hde.DirEntry())
		if cerr != nil {
			return cerr
		}

		children = append(children, childJSON)

		return nil
	})
	if err != nil {
		return nil, errors.Wrapf(err, "iterating directory %q", de.Name)
	}

	return children, nil
}

// OpenFile opens the content object of the file described by dirEntryJSON
// once, for reading ranges with Seek and Read (prompts/128: a large file's
// object open loads its index object, so a reader that reopens per chunk
// pays that again for every chunk). The reader is not safe for concurrent
// use; open one per goroutine.
func (r *Repo) OpenFile(ctx context.Context, dirEntryJSON []byte) (io.ReadSeekCloser, error) {
	de, err := DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return nil, err
	}

	if de.Type != snapshot.EntryTypeFile {
		return nil, errors.Errorf("ReadFile on non-file entry %q (type %q)", de.Name, de.Type)
	}

	f, ok := snapshotfs.EntryFromDirEntry(r.read, de).(fs.File)
	if !ok {
		return nil, errors.Errorf("entry %q did not yield a file", de.Name)
	}

	reader, err := f.Open(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "opening %q", de.Name)
	}

	return reader, nil
}

// readAtFrom fills buf from reader starting at offset, with ReadFile's
// result convention: a short count (nil error) means the range extended past
// end of file, n == 0 means offset is at or past end of file.
func readAtFrom(reader io.ReadSeeker, offset int64, buf []byte) (int, error) {
	if _, err := reader.Seek(offset, io.SeekStart); err != nil {
		return 0, errors.Wrapf(err, "seeking to %d", offset)
	}

	n, err := io.ReadFull(reader, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, nil
	}

	return n, errors.Wrap(err, "reading")
}

// ReadFile fills buf with the content of the file described by dirEntryJSON,
// starting at offset. It returns the number of bytes read; a short count
// (with nil error) means the range extended past end of file, n == 0 means
// offset is at or past end of file. It opens the object on every call; for
// many ranges of one file use OpenFile.
func (r *Repo) ReadFile(ctx context.Context, dirEntryJSON []byte, offset int64, buf []byte) (int, error) {
	reader, err := r.OpenFile(ctx, dirEntryJSON)
	if err != nil {
		return 0, err
	}
	defer reader.Close() //nolint:errcheck

	return readAtFrom(reader, offset, buf)
}

// ReadSymlink returns the target path of the symlink described by
// dirEntryJSON. NSFileProviderItem.symlinkTargetPath (prompts/065) needs
// this for any item advertising contentType .symbolicLink — unlike a
// regular file's size/mtime/objectID, a symlink's target isn't in the
// DirEntry manifest metadata itself, so populating it requires this
// separate repo round trip (mirroring overlay.go's cleanSymlink.Readlink).
func (r *Repo) ReadSymlink(ctx context.Context, dirEntryJSON []byte) (string, error) {
	de, err := DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return "", err
	}

	if de.Type != snapshot.EntryTypeSymlink {
		return "", errors.Errorf("ReadSymlink on non-symlink entry %q (type %q)", de.Name, de.Type)
	}

	sym, ok := snapshotfs.EntryFromDirEntry(r.read, de).(fs.Symlink)
	if !ok {
		return "", errors.Errorf("entry %q did not yield a symlink", de.Name)
	}

	target, err := sym.Readlink(ctx)

	return target, errors.Wrapf(err, "reading symlink target %q", de.Name)
}
