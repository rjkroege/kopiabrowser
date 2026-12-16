package gokopiafp

// prompts/191: the wrapped storage reports completed calls to the observer
// of the call's context, and only those.

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob"
	"github.com/pkg/errors"
)

type countingObserver struct {
	wrote    atomic.Int64
	answered atomic.Int64
}

func (o *countingObserver) Wrote(n int64) { o.wrote.Add(n) }
func (o *countingObserver) Answered()     { o.answered.Add(1) }

// stubStorage answers PutBlob and GetBlob with putErr and getErr.
type stubStorage struct {
	blob.Storage
	putErr, getErr error
}

func (s *stubStorage) PutBlob(context.Context, blob.ID, blob.Bytes, blob.PutOptions) error {
	return s.putErr
}

func (s *stubStorage) GetBlob(context.Context, blob.ID, int64, int64, blob.OutputBuffer) error {
	return s.getErr
}

type stubBytes struct {
	blob.Bytes
	n int
}

func (b stubBytes) Length() int { return b.n }

func TestObservedStorageReportsCompletedCalls(t *testing.T) {
	inner := &stubStorage{}
	st := &observedStorage{Storage: inner}
	o := &countingObserver{}
	ctx := WithStorageObserver(context.Background(), o)

	if err := st.PutBlob(ctx, "p1", stubBytes{n: 100}, blob.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	inner.getErr = blob.ErrBlobNotFound
	_ = st.GetBlob(ctx, "missing", 0, -1, nil) //nolint:errcheck

	if o.wrote.Load() != 100 || o.answered.Load() != 1 {
		t.Fatalf("wrote=%d answered=%d, want 100 and 1 (a not-found is an answer)", o.wrote.Load(), o.answered.Load())
	}

	// Failed calls are not progress.
	inner.putErr = errors.New("dial tcp: lookup host: no such host")
	inner.getErr = errors.New("connection refused")
	_ = st.PutBlob(ctx, "p2", stubBytes{n: 50}, blob.PutOptions{}) //nolint:errcheck
	_ = st.GetBlob(ctx, "b", 0, -1, nil)                           //nolint:errcheck

	if o.wrote.Load() != 100 || o.answered.Load() != 1 {
		t.Fatalf("failed calls were reported: wrote=%d answered=%d", o.wrote.Load(), o.answered.Load())
	}

	// A call whose context has no observer is reported to nobody.
	inner.putErr, inner.getErr = nil, nil
	_ = st.PutBlob(context.Background(), "p3", stubBytes{n: 7}, blob.PutOptions{}) //nolint:errcheck

	if o.wrote.Load() != 100 {
		t.Fatalf("a call without the observer was reported: wrote=%d", o.wrote.Load())
	}
}

// A repository opened from an in-memory config has its storage wrapped: a
// refresh under an observer is reported.
func TestOpenFromConfigObservesStorage(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	lc, err := repo.LoadConfigFromFile(testConfig)
	if err != nil {
		t.Fatal(err)
	}

	lc.Caching.CacheDirectory = t.TempDir()

	ctx := context.Background()

	r, err := OpenRepositoryFromConfig(ctx, lc, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(ctx) //nolint:errcheck

	if lc.Storage.Type == observedStorageType {
		t.Fatal("OpenRepositoryFromConfig changed the caller's config")
	}

	o := &countingObserver{}
	if err := r.upload.Refresh(WithStorageObserver(ctx, o)); err != nil {
		t.Fatal(err)
	}

	if o.answered.Load() == 0 {
		t.Fatal("a refresh under an observer reported no storage calls")
	}
}
