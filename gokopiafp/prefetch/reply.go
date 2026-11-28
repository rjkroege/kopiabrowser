package prefetch

// The fetchPartialContents reply rule (prompts/187). fileproviderd rejects
// some partial replies, and one rejected reply leaves the file unreadable
// until the domain is remounted: every later read fails with ETIMEDOUT and
// fileproviderd logs update-item … cannotMaterialize (VFSFileError 33). The
// header says none of this. Measured on the guest (prompts/187, updates of
// 2026-11-28), a reply R is accepted when:
//
//  1. R is at least 32 MiB long, or ends at EOF (the whole file always is).
//  2. Every range H fileproviderd holds for the file is either strictly
//     below R with a gap, or inside R. A reply that starts below a held
//     range, abuts one, or lies inside one is rejected unless it covers it.
//  3. If R covers held data and ends past the highest held range it
//     covers, it ends at least 64 MiB past it (32–56 MiB were rejected), or
//     at EOF. Ending exactly where the held data ends is fine: a backward
//     reply up to the top of what's held was accepted, as was one exactly
//     covering a held run after an evict.
//
// fileproviderd keeps its ranges across an evict and a Provider restart,
// and we are never told about an evict, so "held" is everything we have
// ever reported for the item's current content: the merged union of the
// replies.

// Reply sizes. DefaultReplyChunk is the 32 MiB minimum of rule 1, and the
// grid a fresh reply is aligned to. DefaultReplyGrowth is rule 3's 64 MiB.
const (
	DefaultReplyChunk  = 32 << 20
	DefaultReplyGrowth = 64 << 20
)

// ReplyRange is the range to report for a partial fetch of the aligned
// request [start, end) in a file of size bytes, given the ranges already
// reported (held, any order, may touch). chunk and growth are rule 1's
// and rule 3's sizes. align is fetchPartialContents' alignment, a power of
// two; chunk and growth are raised to it if smaller, so every boundary of
// the reply is aligned, or is EOF.
//
// The reply covers [start, end). It is the whole file for a file of at
// most chunk bytes.
func ReplyRange(held []Region, size, start, end, chunk, growth, align int64) Region {
	chunk = max64(chunk, align)
	growth = max64(growth, align)

	if size <= chunk {
		return Region{Start: 0, End: size}
	}

	r := Region{
		Start: start / chunk * chunk,
		End:   min64((max64(end, start+1)+chunk-1)/chunk*chunk, size),
	}

	// Rule 2: cover every held range that isn't strictly below r with a
	// gap. Lowering r.Start can bring more ranges in, so repeat.
	touched := false
	top := int64(0)

	for changed := true; changed; {
		changed = false

		for _, h := range held {
			if h.Width() <= 0 || h.End < r.Start {
				continue
			}

			touched = true
			top = max64(top, h.End)

			if h.Start < r.Start || h.End > r.End {
				r.Start = min64(r.Start, h.Start)
				r.End = max64(r.End, h.End)
				changed = true
			}
		}
	}

	// Rule 3. A reply that reaches past the held data must reach growth
	// past it; one that ends where the held data ends (a backward read, a
	// read into a hole or inside a held run) stays there.
	if touched && r.End > top {
		r.End = min64(size, max64(r.End, top+growth))
	}

	return r
}

// replyAccepted is the guest-measured acceptance rule above, as a model
// for tests: would fileproviderd, holding held, accept r for a file of
// size bytes? It is deliberately the rule's own statement, not
// ReplyRange's construction, so a test can check one against the other.
func replyAccepted(held []Region, r Region, size, chunk, growth int64) bool {
	if r.Start < 0 || r.End > size || r.Start >= r.End && size > 0 {
		return false
	}

	if r.Width() < chunk && r.End != size {
		return false // rule 1
	}

	covered := false
	top := int64(0)

	for _, h := range held {
		if h.Width() <= 0 || h.End < r.Start {
			continue // strictly below with a gap
		}

		if h.Start < r.Start || h.End > r.End {
			return false // rule 2: abuts, overlaps or holds r without being covered
		}

		covered = true
		top = max64(top, h.End)
	}

	if covered && r.End > top && r.End < min64(size, top+growth) {
		return false // rule 3
	}

	return true
}
