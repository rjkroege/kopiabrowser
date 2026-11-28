package prefetch

// prompts/187: the fetchPartialContents reply rule. TestReplyModelMatchesGuest
// pins the acceptance model (replyAccepted) to what fileproviderd did on the
// guest; the other tests check ReplyRange against that model.

import (
	"fmt"
	"math/rand"
	"testing"
)

const mib = 1 << 20

func mr(start, end int64) Region { return Region{Start: start * mib, End: end * mib} }

// Every reply sequence run on the guest on 2026-11-28 (prompts/187 updates),
// with what fileproviderd did with the last reply. Sizes in MiB; the file
// is 1024 MiB unless noted. Runs with an evict between replies are
// modelled as if there were none: fileproviderd keeps its ranges.
func TestReplyModelMatchesGuest(t *testing.T) {
	cases := []struct {
		name    string
		size    int64
		held    []Region
		reply   Region
		accepts bool
	}{
		{"first reply, cache window", 1024, nil, mr(668, 732), true},
		{"first reply, 64 KiB", 1024, nil, Region{700 * mib, 700*mib + 64<<10}, false},
		{"first reply, 4 MiB", 1024, nil, mr(700, 704), false},
		{"first reply, 31 MiB + 64 KiB", 1024, nil, Region{700 * mib, 731*mib + 64<<10}, false},
		{"first reply, 32 MiB + 64 KiB", 1024, nil, Region{700 * mib, 732*mib + 64<<10}, true},
		{"first reply, 32 MiB below the request", 1024, nil, Region{668 * mib, 700*mib + 64<<10}, true},
		{"first reply, head", 1024, nil, mr(0, 32), true},
		{"short last chunk at EOF", 1000, nil, mr(992, 1000), true},
		{"above with a gap", 1024, []Region{mr(0, 32)}, mr(64, 96), true},
		{"far above", 1024, []Region{mr(0, 32)}, mr(512, 544), true},
		{"adjacent chunk", 1024, []Region{mr(0, 32)}, mr(32, 64), false},
		{"grow by 32", 1024, []Region{mr(0, 32)}, mr(0, 64), false},
		{"grow by 56", 1024, []Region{mr(0, 32)}, mr(0, 88), false},
		{"grow by 64", 1024, []Region{mr(0, 32)}, mr(0, 96), true},
		{"grow by 80", 1024, []Region{mr(0, 32)}, mr(0, 112), true},
		{"below a held range", 1024, []Region{mr(512, 544)}, mr(0, 32), false},
		{"below, covering it", 1024, []Region{mr(512, 544)}, mr(0, 544), true},
		{"below, window", 1024, []Region{mr(668, 732)}, mr(268, 332), false},
		{"hole fill ending at the hole", 1024, []Region{mr(0, 32), mr(512, 544)}, mr(256, 288), false},
		{"hole fill to the top", 1024, []Region{mr(0, 32), mr(512, 544)}, mr(256, 544), true},
		{"grow a held range above a gap by 32", 1024, []Region{mr(0, 32), mr(512, 544)}, mr(512, 576), false},
		{"cache window from 0 after a far range", 1024, []Region{mr(0, 32), mr(480, 544)}, mr(0, 96), false},
		{"stride growth", 1024, []Region{mr(0, 608)}, mr(0, 672), true},
		{"after evict, exactly the held run", 1024, []Region{mr(0, 96)}, mr(0, 96), true},
		{"after evict, held run plus 64", 1024, []Region{mr(0, 96)}, mr(0, 160), true},
		{"after evict, inside the held file", 1024, []Region{mr(0, 1024)}, mr(268, 332), false},
		{"whole file over anything", 1024, []Region{mr(0, 32), mr(480, 544)}, mr(0, 1024), true},
	}

	for _, tc := range cases {
		got := replyAccepted(tc.held, tc.reply, tc.size*mib, DefaultReplyChunk, DefaultReplyGrowth)
		if got != tc.accepts {
			t.Errorf("%s: model says %v, fileproviderd said %v", tc.name, got, tc.accepts)
		}
	}
}

// The guest's failing shapes, replayed through ReplyRange: every reply must
// be one the model accepts, and must cover the read.
func TestReplyRangeGuestShapes(t *testing.T) {
	const size = 1024 * mib
	const align = 16 << 10

	shapes := map[string][]int64{ // 64 KiB reads at these MiB offsets
		"down":       {512, 0},
		"down-mid":   {700, 300},
		"forward":    {0, 32, 64, 96},
		"hole":       {0, 512, 256},
		"tail":       {992, 0},
		"stride":     {0, 32, 64, 96, 128, 160, 192, 224},
		"zigzag":     {600, 100, 900, 50, 950},
		"short last": {995, 0},
	}

	for name, reads := range shapes {
		var held []Region

		for _, at := range reads {
			s, e := at*mib, at*mib+64<<10
			r := ReplyRange(held, size, s, e, DefaultReplyChunk, DefaultReplyGrowth, align)
			checkReply(t, name, held, r, size, s, e, align, DefaultReplyChunk, DefaultReplyGrowth)
			held = mergeAdjacent(append(held, r))
		}
	}

	// Expected replies for two shapes, so a change in cost shows up.
	var held []Region
	for _, want := range []Region{mr(512, 544), mr(0, 544)} {
		at := want.Start
		if at == 0 {
			at = 0
		}
		r := ReplyRange(held, size, at, at+64<<10, DefaultReplyChunk, DefaultReplyGrowth, align)
		if r != want {
			t.Fatalf("down: reply %v, want %v", r, want)
		}
		held = mergeAdjacent(append(held, r))
	}

	held = nil
	for i, want := range []Region{mr(0, 32), mr(0, 96), mr(0, 160)} {
		at := int64(i) * 32 * mib
		if i == 2 {
			at = 96 * mib
		}
		r := ReplyRange(held, size, at, at+64<<10, DefaultReplyChunk, DefaultReplyGrowth, align)
		if r != want {
			t.Fatalf("forward step %d: reply %v, want %v", i, r, want)
		}
		held = mergeAdjacent(append(held, r))
	}
}

func checkReply(t *testing.T, what string, held []Region, r Region, size, s, e, align, chunk, growth int64) {
	t.Helper()

	if r.Start > s || r.End < e {
		t.Fatalf("%s: reply %v doesn't cover the request [%d, %d) (held %v)", what, r, s, e, held)
	}

	if r.Start%align != 0 || (r.End%align != 0 && r.End != size) {
		t.Fatalf("%s: reply %v is off the alignment %d (size %d)", what, r, align, size)
	}

	if !replyAccepted(held, r, size, max64(chunk, align), max64(growth, align)) {
		t.Fatalf("%s: fileproviderd would reject reply %v (held %v, size %d, request [%d, %d))", what, r, held, size, s, e)
	}
}

// Random request sequences over random sizes and alignments (small chunk
// and growth, so files span many chunks): every reply is accepted by the
// model, covers its request and stays aligned. Whole-file fetches
// (fetchContents) and evicts (which fileproviderd doesn't forget) are mixed
// in.
func TestReplyRangeProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(187))

	for it := 0; it < 3000; it++ {
		chunk := int64(1) << (12 + rng.Intn(4)) // 4–32 KiB
		growth := chunk * int64(1+rng.Intn(3))
		align := int64(1) << (9 + rng.Intn(4)) // 512 B – 4 KiB
		size := rng.Int63n(40 * chunk)

		var held, history []Region

		for step := 0; step < 1+rng.Intn(12); step++ {
			if rng.Intn(10) == 0 {
				held = mergeAdjacent(append(held, Region{0, size})) // fetchContents
				continue
			}

			var loc, length int64
			if size > 0 {
				loc = rng.Int63n(size + align) // now and then past EOF
				length = 1 + rng.Int63n(4*align)
			}

			// alignedRequest's arithmetic (session/partialrange.go).
			s := min64(loc/align*align, size/align*align)
			e := max64(min64((loc+length+align-1)/align*align, size), s)

			r := ReplyRange(held, size, s, e, chunk, growth, align)
			history = append(history, r)

			checkReply(t, fmt.Sprintf("iteration %d (size %d, chunk %d, growth %d, align %d, replies %v)", it, size, chunk, growth, align, history),
				held, r, size, s, e, align, chunk, growth)

			held = mergeAdjacent(append(held, r))
		}
	}
}

func TestReplyRangeSmallFileIsWhole(t *testing.T) {
	for _, size := range []int64{0, 1, 4096, 32 * mib} {
		if r := ReplyRange([]Region{mr(0, 1)}, size, 0, min64(size, 4096), DefaultReplyChunk, DefaultReplyGrowth, 4096); r != (Region{0, size}) {
			t.Errorf("size %d: reply %v, want the whole file", size, r)
		}
	}
}
