package session

// content.ensure op tests (documents/fetchPartialContents.md): the wiring risk not
// covered by gokopiafp/prefetch's own unit tests — DirEntry decoding, the
// dirty-item guard, and the real op dispatch/JSON round trip — driven
// against the P0 test repository like the rest of this package.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type contentEnsureResult struct {
	CachePath   string `json:"cachePath"`
	RegionStart int64  `json:"regionStart"`
	RegionEnd   int64  `json:"regionEnd"`
}

func contentEnsure(t *testing.T, m *Manager, handle uint64, itemID string, offset, length int64) contentEnsureResult {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": itemID, "offset": offset, "length": length},
	})

	var out contentEnsureResult
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

func TestOpContentEnsureServesCleanFile(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	media := enumerate(t, m, handle, enumerate(t, m, handle, "root")["media"].ID)
	big := media["bigasset.bin"]

	if big.Size != 64<<20 {
		t.Fatalf("bigasset size = %d, want %d", big.Size, 64<<20)
	}

	ref, err := os.ReadFile(testRepoDir + "/source/media/bigasset.bin")
	if err != nil {
		t.Fatal(err)
	}

	const (
		offset = 1<<20 + 7
		length = 64 << 10
	)

	out := contentEnsure(t, m, handle, big.ID, offset, length)

	if out.RegionStart > offset || out.RegionEnd < offset+length {
		t.Fatalf("region [%d,%d) does not cover requested [%d,%d)", out.RegionStart, out.RegionEnd, offset, offset+length)
	}

	cached, err := os.Open(out.CachePath)
	if err != nil {
		t.Fatalf("opening cache file: %v", err)
	}
	defer cached.Close()

	buf := make([]byte, length)
	if _, err := cached.ReadAt(buf, offset); err != nil {
		t.Fatalf("reading cache file: %v", err)
	}

	if string(buf) != string(ref[offset:offset+length]) {
		t.Error("content.ensure cache content mismatch against the repository fixture")
	}
}

func TestOpContentEnsureSecondCallIsAHit(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	media := enumerate(t, m, handle, enumerate(t, m, handle, "root")["media"].ID)
	big := media["bigasset.bin"]

	first := contentEnsure(t, m, handle, big.ID, 0, 1024)
	second := contentEnsure(t, m, handle, big.ID, 512, 1024) // fully inside the first region

	if second.RegionStart != first.RegionStart || second.RegionEnd != first.RegionEnd {
		t.Fatalf("expected the second call to reuse the same region, got [%d,%d) then [%d,%d)",
			first.RegionStart, first.RegionEnd, second.RegionStart, second.RegionEnd)
	}
}

func TestOpContentEnsureRejectsDirtyItem(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	tmp := filepath.Join(t.TempDir(), "new-readme")
	if err := os.WriteFile(tmp, []byte("dirtied via session\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "offset": 0, "length": 10},
	}, CodeUnimplemented)
}

func TestOpContentEnsureErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{},
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item", "offset": 0, "length": 10},
	}, CodeNotFound)

	callExpectError(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{"itemID": root["docs"].ID, "offset": 0, "length": 10}, // a directory
	}, CodeInvalidRequest)
}
