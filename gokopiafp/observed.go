package gokopiafp

// Storage calls that completed, reported to a commit attempt (prompts/191).
//
// A commit to repository storage that can't be reached doesn't fail soon:
// kopia and the S3 client retry each call for about a minute, kopia carries
// on past failed writes, and a stuck DNS lookup can hold a call for
// minutes. To tell a commit that is getting somewhere from one that isn't,
// the session watches the storage calls that complete. The repository's
// storage is wrapped in observedStorage (a blob storage type of its own, so
// kopia builds it like any other), which reports each completed call to
// the StorageObserver in the call's context. Calls made for anything else
// (reads for Finder, another session's commit) carry no observer and are
// not reported.
//
// kopia's own WriteSessionOptions.OnUpload is no use here: it runs before
// each pack write and before each try at the session marker, so it keeps
// coming while every write fails.

import (
	"context"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob"
	"github.com/pkg/errors"
)

// StorageObserver hears of the storage calls of one commit attempt that
// completed. It must not block.
type StorageObserver interface {
	// Wrote: a blob of n bytes was written.
	Wrote(n int64)
	// Answered: a read or listing got an answer (a "not found" included).
	Answered()
}

type storageObserverKey struct{}

// WithStorageObserver returns ctx with o receiving its storage calls.
func WithStorageObserver(ctx context.Context, o StorageObserver) context.Context {
	return context.WithValue(ctx, storageObserverKey{}, o)
}

// StorageObserverFrom returns the observer of ctx, or nil. Tests use it to
// stand in for storage.
func StorageObserverFrom(ctx context.Context) StorageObserver {
	o, _ := ctx.Value(storageObserverKey{}).(StorageObserver)

	return o
}

// observedStorageType is the blob storage type of the wrapper.
const observedStorageType = "kopiabrowser-observed"

// observedConfig is the wrapper's configuration: the real storage's.
type observedConfig struct {
	Inner blob.ConnectionInfo `json:"inner"`
}

func init() {
	blob.AddSupportedStorage(observedStorageType, observedConfig{},
		func(ctx context.Context, c *observedConfig, isCreate bool) (blob.Storage, error) {
			st, err := blob.NewStorage(ctx, c.Inner, isCreate)
			if err != nil {
				return nil, err
			}

			return &observedStorage{Storage: st}, nil
		})
}

// observed returns a copy of lc whose storage is wrapped in observedStorage.
func observed(lc *repo.LocalConfig) *repo.LocalConfig {
	if lc.Storage == nil || lc.Storage.Type == observedStorageType {
		return lc
	}

	out := *lc
	out.Storage = &blob.ConnectionInfo{Type: observedStorageType, Config: &observedConfig{Inner: *lc.Storage}}

	return &out
}

// observedStorage reports completed calls to the context's observer.
type observedStorage struct {
	blob.Storage
}

func answered(ctx context.Context, err error) {
	if err != nil && !errors.Is(err, blob.ErrBlobNotFound) {
		return
	}

	if o := StorageObserverFrom(ctx); o != nil {
		o.Answered()
	}
}

func (s *observedStorage) PutBlob(ctx context.Context, id blob.ID, data blob.Bytes, opts blob.PutOptions) error {
	err := s.Storage.PutBlob(ctx, id, data, opts)
	if err == nil {
		if o := StorageObserverFrom(ctx); o != nil {
			o.Wrote(int64(data.Length()))
		}
	}

	return err //nolint:wrapcheck
}

func (s *observedStorage) GetBlob(ctx context.Context, id blob.ID, offset, length int64, output blob.OutputBuffer) error {
	err := s.Storage.GetBlob(ctx, id, offset, length, output)
	answered(ctx, err)

	return err //nolint:wrapcheck
}

func (s *observedStorage) GetMetadata(ctx context.Context, id blob.ID) (blob.Metadata, error) {
	m, err := s.Storage.GetMetadata(ctx, id)
	answered(ctx, err)

	return m, err //nolint:wrapcheck
}

func (s *observedStorage) ListBlobs(ctx context.Context, prefix blob.ID, cb func(blob.Metadata) error) error {
	err := s.Storage.ListBlobs(ctx, prefix, cb)
	answered(ctx, err)

	return err //nolint:wrapcheck
}

func (s *observedStorage) DeleteBlob(ctx context.Context, id blob.ID) error {
	err := s.Storage.DeleteBlob(ctx, id)
	answered(ctx, err)

	return err //nolint:wrapcheck
}
