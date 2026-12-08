package session

// prompts/164 decision 21 (146 D2): a symlink whose target can't be read
// from the repository fails the op as retryable (op-failed, Swift
// .serverUnreachable), never answers the symlink without its target (the
// prompts/065 failure shape).

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// symlinkFailRepo fails ReadSymlink while fail is set.
type symlinkFailRepo struct {
	repoBackend
	fail atomic.Bool
}

func (r *symlinkFailRepo) ReadSymlink(ctx context.Context, deJSON []byte) (string, error) {
	if r.fail.Load() {
		return "", errors.New("injected: repository unreachable")
	}

	return r.repoBackend.ReadSymlink(ctx, deJSON)
}

func TestSymlinkTargetReadFailureIsRetryable(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	repo := &symlinkFailRepo{repoBackend: s.repo}
	repo.fail.Store(true)
	s.repo = repo

	enumReq := map[string]any{"op": "dir.enumerate", "handle": handle, "args": map[string]any{"itemID": store.RootID}}

	// First listing: the symlink is registered from its DirEntry
	// (itemFromDirEntry).
	callExpectError(t, m, enumReq, CodeOpFailed)

	linkID := ""
	for _, kid := range s.st.ChildrenOf(store.RootID) {
		if kid.Name == "link-to-readme" {
			linkID = kid.ID
		}
	}

	if linkID == "" {
		t.Fatal("the failed listing did not register link-to-readme")
	}

	// Second listing, from the record (itemFromRecordLive).
	callExpectError(t, m, enumReq, CodeOpFailed)

	// item.get, and a rename's answer.
	callExpectError(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": linkID}}, CodeOpFailed)
	renameReq := map[string]any{"op": "item.modify", "handle": handle, "args": map[string]any{"itemID": linkID, "newName": "link-renamed"}}
	callExpectError(t, m, renameReq, CodeOpFailed)

	// The working-set feed leaves it out and keeps it owed.
	s.markItemsChanged(linkID)

	for _, it := range feedOf(t, m, handle).Added {
		if it.ID == linkID {
			t.Fatalf("working-set feed reported %+v while its target can't be read", it)
		}
	}

	// The repository is back: every answer carries the target.
	repo.fail.Store(false)

	if link := enumerate(t, m, handle, store.RootID)["link-renamed"]; link.ID != linkID || link.SymlinkTarget != "README.txt" {
		t.Fatalf("dir.enumerate after recovery: link-renamed = %+v, want %s -> README.txt", link, linkID)
	}

	if got := itemGet(t, m, handle, linkID); got.SymlinkTarget != "README.txt" {
		t.Fatalf("item.get after recovery = %+v, want target README.txt", got)
	}

	// fileproviderd's retry of the rename.
	if got := itemFrom(t, call(t, m, renameReq)); got.Name != "link-renamed" || got.SymlinkTarget != "README.txt" {
		t.Fatalf("item.modify retry = %+v, want link-renamed -> README.txt", got)
	}

	found := false
	for _, it := range feedOf(t, m, handle).Added {
		if it.ID == linkID {
			found = true

			if it.SymlinkTarget != "README.txt" {
				t.Fatalf("working-set feed after recovery: %+v, want target README.txt", it)
			}
		}
	}

	if !found {
		t.Fatal("working-set feed after recovery did not report the symlink it owed")
	}
}
