package session

// prompts/152: a request that is running when its session closes must never
// answer not-found. fileproviderd reads not-found (Swift: .noSuchItem) as
// "the item has been removed from the domain" and deletes its disk copy
// (NSFileProviderReplicatedExtension.h, itemForIdentifier). Every close path
// (repo.close, repo.closeDomain, a reconfigured repo.open, the idle close,
// Manager.Close) goes through opRepoClose or reapIdle, so:
//
//   - close waits for the requests already running on the session (an
//     in-flight count taken in withSession/Read under Manager.mu);
//   - a request still running after the wait gave up, or one holding a stale
//     *Session, sees store.ErrClosed, which the ops answer as op-failed
//     (transient), never not-found, and never as item.delete's "already gone"
//     success.

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type closingFixture struct {
	m      *Manager
	handle uint64
	fake   *fakeRepo
	fileID string
	dirID  string
}

// newClosingFixture: a fake session with a committed file and directory, so
// content.ensure has a clean file to read.
func newClosingFixture(t *testing.T) closingFixture {
	t.Helper()

	m := NewManager()
	handle, fake := newFakeSession(t, m)

	var file, dir struct {
		Item Item `json:"item"`
	}

	mustUnmarshal(t, call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "a.txt", "type": "f", "contentPath": writeTemp(t, "hello")}}), &file)
	mustUnmarshal(t, call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "d", "type": "d"}}), &dir)
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "test"}})

	return closingFixture{m: m, handle: handle, fake: fake, fileID: file.Item.ID, dirID: dir.Item.ID}
}

func decodeResponse(t *testing.T, raw []byte) response {
	t.Helper()

	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("decoding response %s: %v", raw, err)
	}

	return r
}

// Task 1: take the *Session, repo.close its handle, then run the ops on the
// stale pointer. None may answer not-found, and item.delete may not answer
// success.
func TestOpsOnClosedSessionNeverAnswerNotFound(t *testing.T) {
	f := newClosingFixture(t)
	ctx := context.Background()

	s, ok := f.m.session(f.handle)
	if !ok {
		t.Fatal("no session")
	}

	if r := decodeResponse(t, f.m.opRepoClose(ctx, f.handle)); r.Error != nil {
		t.Fatalf("repo.close: %s", r.Error.Message)
	}

	args := func(kv ...any) json.RawMessage {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}

		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	ops := []struct {
		name string
		run  func() []byte
	}{
		{"item.get", func() []byte { return s.opItemGet(ctx, args("itemID", f.fileID)) }},
		{"item.get root", func() []byte { return s.opItemGet(ctx, args("itemID", "root")) }},
		{"dir.enumerate", func() []byte { return s.opDirEnumerate(ctx, args("itemID", f.dirID)) }},
		{"dir.enumerate root", func() []byte { return s.opDirEnumerate(ctx, args("itemID", "root")) }},
		{"content.ensure", func() []byte {
			return s.opContentEnsure(ctx, args("itemID", f.fileID, "offset", 0, "length", 5))
		}},
		{"hierarchy.evictable", func() []byte { return s.opHierarchyEvictable(args("itemID", "root")) }},
		{"debug.subtree", func() []byte { return s.opDebugSubtree(ctx, args("itemID", "root")) }},
		{"package.materialize", func() []byte {
			return s.opPackageMaterialize(ctx, args("itemID", f.dirID, "destPath", t.TempDir()+"/pkg"))
		}},
		{"item.create", func() []byte {
			return s.opItemCreate(ctx, args("parentID", "root", "name", "new.txt", "type", "f", "contentPath", writeTemp(t, "x")))
		}},
		{"item.create in dir", func() []byte {
			return s.opItemCreate(ctx, args("parentID", f.dirID, "name", "sub", "type", "d"))
		}},
		{"item.modify rename", func() []byte {
			return s.opItemModify(ctx, args("itemID", f.fileID, "newName", "b.txt"))
		}},
		{"item.modify content", func() []byte {
			return s.opItemModify(ctx, args("itemID", f.fileID, "contentPath", writeTemp(t, "v2")))
		}},
		{"item.delete", func() []byte { return s.opItemDelete(args("itemID", f.fileID)) }},
	}

	for _, op := range ops {
		r := decodeResponse(t, op.run())

		switch {
		case r.Error == nil:
			t.Errorf("%s on a closed session succeeded; want a transient error", op.name)
		case r.Error.Code == CodeNotFound:
			t.Errorf("%s on a closed session answered not-found (%s): fileproviderd would delete the item's disk copy", op.name, r.Error.Message)
		case r.Error.Code != CodeOpFailed:
			t.Errorf("%s on a closed session answered %s (%s); want %s", op.name, r.Error.Code, r.Error.Message, CodeOpFailed)
		}
	}
}

// Task 2: close waits for a request already running on the session; the
// request then finishes normally.
func TestCloseWaitsForInFlightRequest(t *testing.T) {
	f := newClosingFixture(t)

	blocked, release := make(chan struct{}), make(chan struct{})
	f.fake.mu.Lock()
	f.fake.blockReadDir, f.fake.releaseReadDir = blocked, release
	f.fake.mu.Unlock()

	reply := make(chan []byte, 1)

	go func() {
		data, _ := json.Marshal(map[string]any{"op": "dir.enumerate", "handle": f.handle, //nolint:errcheck
			"args": map[string]any{"itemID": f.dirID}})
		reply <- f.m.Call(data)
	}()

	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("dir.enumerate never reached ReadDir")
	}

	closed := make(chan []byte, 1)

	go func() { closed <- f.m.opRepoClose(context.Background(), f.handle) }()

	select {
	case <-closed:
		t.Error("repo.close returned while a dir.enumerate was still running on the session")
	case <-time.After(300 * time.Millisecond):
	}

	close(release)

	r := decodeResponse(t, <-reply)
	if r.Error != nil {
		t.Errorf("in-flight dir.enumerate answered %s (%s); want success", r.Error.Code, r.Error.Message)
	}

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("repo.close did not return after the request finished")
	}

	// A request arriving after the close finds no session.
	callExpectError(t, f.m, map[string]any{"op": "item.get", "handle": f.handle,
		"args": map[string]any{"itemID": f.fileID}}, CodeBadHandle)
}

// The wait is bounded: a request stuck past inflightCloseGrace doesn't hold
// the close, and when it resumes on the closed store it answers op-failed,
// not not-found.
func TestCloseGivesUpOnStuckRequestWhichThenFailsTransiently(t *testing.T) {
	old := inflightCloseGrace
	inflightCloseGrace = 200 * time.Millisecond

	t.Cleanup(func() { inflightCloseGrace = old })

	f := newClosingFixture(t)

	blocked, release := make(chan struct{}), make(chan struct{})
	f.fake.mu.Lock()
	f.fake.blockReadDir, f.fake.releaseReadDir = blocked, release
	f.fake.mu.Unlock()

	reply := make(chan []byte, 1)

	go func() {
		data, _ := json.Marshal(map[string]any{"op": "dir.enumerate", "handle": f.handle, //nolint:errcheck
			"args": map[string]any{"itemID": f.dirID}})
		reply <- f.m.Call(data)
	}()

	<-blocked

	done := make(chan struct{})

	go func() {
		f.m.opRepoClose(context.Background(), f.handle)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("repo.close did not give up on the stuck request")
	}

	close(release)

	r := decodeResponse(t, <-reply)
	switch {
	case r.Error == nil:
		t.Error("dir.enumerate on the store closed under it succeeded; want op-failed")
	case r.Error.Code != CodeOpFailed:
		t.Errorf("dir.enumerate on the store closed under it answered %s (%s); want %s", r.Error.Code, r.Error.Message, CodeOpFailed)
	}
}
