package session

// prompts/149 (120 sub-prompt G step 1, invariant I8): a property test over
// (size, location, length, alignment) for fetchPartialContents' clean path.
// Extension.swift passes fileproviderd's minimal range and alignment to
// content.ensure as they arrive and reports the region it returns. The
// header (NSFileProviderPartialContentFetching) asks for a range that
// covers the requested one, starts on the alignment, has a length that is a
// multiple of it except at EOF, and holds the right bytes at the same
// offsets in the returned file.
//
// Requests mix alignments on the same files, as fileproviderd may after a
// reboot ("The alignment value should not be expected to be stable across
// reboots") while the prefetch cache's regions persist.

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type partialResult struct {
	RegionStart int64 `json:"regionStart"`
	RegionEnd   int64 `json:"regionEnd"`
}

// contentEnsurePartial is the fetchPartialContents call: the minimal range
// and alignment as fileproviderd gave them, a fresh destPath for the clone.
func contentEnsurePartial(t *testing.T, m *Manager, handle uint64, itemID string, location, length, alignment int64) (partialResult, string) {
	t.Helper()

	dest := filepath.Join(t.TempDir(), "partial")

	res := call(t, m, map[string]any{
		"op": "content.ensure", "handle": handle,
		"args": map[string]any{
			"itemID": itemID, "offset": location, "length": length,
			"alignment": alignment, "destPath": dest,
		},
	})

	var out partialResult
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out, dest
}

func TestContentEnsurePartialRangeProperty(t *testing.T) {
	const window = 16 << 10

	m := NewManager()
	handle, _ := newFakeSession(t, m)
	s, _ := m.session(handle)
	attachTestPrefetch(t, s, window)

	sizes := []int64{0, 1, 511, 512, 4095, 4096, 4097, 3*window + 17, 10 * window}
	alignments := []int64{1, 512, 4096, 16384}

	content := map[string][]byte{}
	ids := map[int64]string{}

	for _, size := range sizes {
		b := []byte(strings.Repeat("0123456789abcdefghijklmnopqrstuvwxyz", int(size)/36+1)[:size])
		id := createItemForTest(t, m, handle, "root", fmt.Sprintf("f%d.bin", size), "f", writeBytes(t, b))
		ids[size] = id
		content[id] = b
	}

	// Clean files take content.ensure; dirty ones are read directly.
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "seed"}})

	rng := rand.New(rand.NewSource(1491))

	for it := 0; it < 400; it++ {
		size := sizes[rng.Intn(len(sizes))]
		align := alignments[rng.Intn(len(alignments))]
		id := ids[size]

		// Mostly inside the file; some at EOF and some past it.
		var loc, length int64

		switch rng.Intn(6) {
		case 0:
			loc, length = size, 1+rng.Int63n(2*align)
		case 1:
			loc, length = size+rng.Int63n(3*align+1), 1+rng.Int63n(align)
		default:
			if size > 0 {
				loc = rng.Int63n(size)
			}

			length = 1 + rng.Int63n(max(size-loc, 1))
		}

		what := fmt.Sprintf("iteration %d: size %d, request [%d,%d), alignment %d", it, size, loc, loc+length, align)

		got, dest := contentEnsurePartial(t, m, handle, id, loc, length, align)
		checkPartial(t, what, content[id], got, dest, loc, length, align)
	}
}

func checkPartial(t *testing.T, what string, file []byte, got partialResult, dest string, loc, length, align int64) {
	t.Helper()

	size := int64(len(file))
	rs, re := got.RegionStart, got.RegionEnd

	if rs < 0 || rs > re || re > size {
		t.Fatalf("%s: range [%d,%d) is not within [0,%d]", what, rs, re, size)
	}

	// The part of the request that exists; a request past EOF needs only
	// the range to reach EOF.
	wantStart, wantEnd := min(loc, size), min(loc+length, size)
	if rs > wantStart || re < wantEnd {
		t.Fatalf("%s: range [%d,%d) does not cover [%d,%d)", what, rs, re, wantStart, wantEnd)
	}

	if rs%align != 0 {
		t.Fatalf("%s: range [%d,%d) does not start on the alignment", what, rs, re)
	}

	if re != size && (re-rs)%align != 0 {
		t.Fatalf("%s: range [%d,%d) ends before EOF off the alignment", what, rs, re)
	}

	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("%s: returned file: %v", what, err)
	}

	if fi.Size() < re {
		t.Fatalf("%s: returned file is %d bytes, shorter than the range end %d", what, fi.Size(), re)
	}

	if re > rs && string(readRegion(t, dest, rs, re)) != string(file[rs:re]) {
		t.Fatalf("%s: returned file does not hold the item's bytes over [%d,%d)", what, rs, re)
	}
}

func writeBytes(t *testing.T, b []byte) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}
