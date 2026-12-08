package session

// prompts/190: package.materialize and content.ensure stop when their
// request is cancelled (the writer cancels the calls of a Provider that
// died; the Provider cancels when fileproviderd does), and leave nothing at
// destPath, since a gone caller can't remove it.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
)

// callAndCancel runs req with requestId id, cancels it once started is
// closed, and returns the response and how long the call took after the
// cancel.
func callAndCancel(t *testing.T, m *Manager, req map[string]any, id string, started <-chan struct{}) (response, time.Duration) {
	t.Helper()

	req["requestId"] = id

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan []byte, 1)

	go func() { done <- m.Call(data) }()

	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the call never started reading")
	}

	var cancelled struct {
		Canceled bool `json:"canceled"`
	}

	if err := json.Unmarshal(call(t, m, map[string]any{
		"op": "request.cancel", "args": map[string]any{"requestId": id},
	}), &cancelled); err != nil {
		t.Fatal(err)
	}

	if !cancelled.Canceled {
		t.Fatalf("request.cancel found no request %q", id)
	}

	at := time.Now()

	var raw []byte

	select {
	case raw = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the call did not return after its cancel")
	}

	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decoding response: %v", err)
	}

	return resp, time.Since(at)
}

// slowHook returns a hook that closes started on its first call and sleeps
// d on every call (a slow repository that ignores ctx), and the number of
// calls so far.
func slowHook(d time.Duration) (hook func(), started chan struct{}, calls *atomic.Int64) {
	started = make(chan struct{})
	calls = &atomic.Int64{}

	var once sync.Once

	return func() {
		calls.Add(1)
		once.Do(func() { close(started) })
		time.Sleep(d)
	}, started, calls
}

func TestPackageMaterializeCancelledMidway(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	files := map[string]string{}
	for k, v := range nibFiles {
		files[k] = v
	}

	big := strings.Repeat("0123456789abcdef", 1<<20) // 16 MiB
	files["Data/disk.img"] = big

	it := createPackageItem(t, m, handle, writeBundle(t, files))

	hook, started, calls := slowHook(20 * time.Millisecond)
	clear := gokopiafp.SetMaterializeReadHookForTest(hook)

	dest := filepath.Join(t.TempDir(), "out.nib")
	resp, after := callAndCancel(t, m, map[string]any{
		"op": "package.materialize", "handle": handle,
		"args": map[string]any{"itemID": it.ID, "destPath": dest},
	}, "mat-1", started)

	clear()

	if resp.Error == nil || resp.Error.Code != CodeCanceled {
		t.Fatalf("response = %+v, want error %s", resp, CodeCanceled)
	}

	if after > time.Second {
		t.Errorf("returned %v after the cancel, want under 1 s", after)
	}

	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Errorf("destPath still there after the cancel (lstat err %v)", err)
	}

	t.Logf("%d reads before the cancel took", calls.Load())

	// The package lock was released, and nothing was left half-done: the
	// next materialize gives the whole tree.
	got := materialize(t, m, handle, it.ID)
	if got["Data/disk.img"] != big {
		t.Errorf("Data/disk.img after a cancelled materialize: %d bytes, want %d", len(got["Data/disk.img"]), len(big))
	}
}

func TestContentEnsureCancelledMidway(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	media := enumerate(t, m, handle, enumerate(t, m, handle, "root")["media"].ID)
	big := media["bigasset.bin"] // 64 MiB: 16 chunks of 4 MiB

	hook, started, calls := slowHook(300 * time.Millisecond)
	clear := prefetch.SetGrowChunkHookForTest(hook)

	dest := filepath.Join(t.TempDir(), "clone")
	resp, after := callAndCancel(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": big.ID, "offset": 0, "length": big.Size, "destPath": dest},
	}, "ensure-1", started)

	clear()

	if resp.Error == nil || resp.Error.Code != CodeCanceled {
		t.Fatalf("response = %+v, want error %s", resp, CodeCanceled)
	}

	if after > time.Second {
		t.Errorf("returned %v after the cancel, want under 1 s", after)
	}

	if n := calls.Load(); n >= 16 {
		t.Errorf("%d chunk reads, want the growth to stop before all 16", n)
	}

	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Errorf("destPath still there after the cancel (lstat err %v)", err)
	}

	// The cancelled growth recorded no region: the next call fetches the
	// whole file and serves the right bytes.
	ref, err := os.ReadFile(testRepoDir + "/source/media/bigasset.bin")
	if err != nil {
		t.Fatal(err)
	}

	dest2 := filepath.Join(t.TempDir(), "clone2")
	call(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": big.ID, "offset": 0, "length": big.Size, "destPath": dest2},
	})

	got, err := os.ReadFile(dest2)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, ref) {
		t.Error("content after a cancelled ensure differs from the repository fixture")
	}
}
