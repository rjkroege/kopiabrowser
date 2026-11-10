// Package prefetch implements the prompts/018-prefetch-cache.md sparse-region
// cache: a bounded directory of per-item sparse files that stay a bounded
// distance ahead of what FileProvider has actually asked for, so a
// sequential reader (tar, Finder copies, …) collapses many small aligned
// requests into far fewer real repository round trips. See
// prompts/018-prefetch-cache.md for the rationale and design; this package
// is the Go-side implementation.
//
// This is deliberately a separate bbolt database (prefetch.bbolt) rather
// than a new bucket in store.bbolt, to keep this read-cache's lifecycle
// isolated from the store's carefully-tuned overlay/drain machinery
// (prompts/design.md §5.1/§5.2) — a bug here can never affect upload/dirty
// bookkeeping. It lives in the domain's existing store directory, so
// existing domain-removal cleanup (runbook §6) already deletes it with no
// extra code.
package prefetch

import "sort"

// Region is a materialized half-open byte range [Start, End) that is known
// to be resident, verbatim, in an item's sparse cache file.
type Region struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Width is the number of bytes the region covers.
func (r Region) Width() int64 { return r.End - r.Start }

// contains reports whether [off,end) is fully inside r.
func (r Region) contains(off, end int64) bool {
	return off >= r.Start && end <= r.End
}

// Complete reports whether r meets prompts/018-prefetch-cache.md's completeness
// bar: a window MiB span, or the whole file. Exported for tests/diagnostics;
// growth itself doesn't gate on this directly (see growthTarget) — it grows
// whenever a request isn't covered, which converges to this bar naturally.
func (r Region) Complete(window, fileSize int64) bool {
	return r.Width() >= window || (r.Start == 0 && r.End >= fileSize)
}

// sortRegions sorts ascending by Start.
func sortRegions(rs []Region) {
	sort.Slice(rs, func(i, j int) bool { return rs[i].Start < rs[j].Start })
}

// covering returns the region containing [off,end), if any. Regions are
// assumed non-overlapping, so at most one can match.
func covering(rs []Region, off, end int64) (Region, bool) {
	for _, r := range rs {
		if r.contains(off, end) {
			return r, true
		}
	}

	return Region{}, false
}

// nearbyIndex returns the index of a region that touches or overlaps
// [off,end) — i.e. a candidate to extend rather than create a fresh region
// for. Multiple disjoint regions may exist per item (design's "no need to
// not let there be multiple sparse files" — multiple concurrent access
// points on the same item are expected, e.g. sequential-from-0 plus a
// Quick Look seek near EOF); this only ever touches the one adjacent to the
// current request.
func nearbyIndex(rs []Region, off, end int64) int {
	for i, r := range rs {
		if off <= r.End && end >= r.Start {
			return i
		}
	}

	return -1
}

// mergeAdjacent merges any regions that now touch or overlap (growth can
// make two previously-disjoint regions converge), sorted ascending. Safe to
// call on an empty or already-merged slice.
func mergeAdjacent(rs []Region) []Region {
	if len(rs) == 0 {
		return rs
	}

	cp := append([]Region(nil), rs...)
	sortRegions(cp)

	out := cp[:1]

	for _, r := range cp[1:] {
		last := &out[len(out)-1]
		if r.Start <= last.End {
			if r.End > last.End {
				last.End = r.End
			}
		} else {
			out = append(out, r)
		}
	}

	return out
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}

	return b
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}

	return b
}

// growthTarget decides how a region set should grow to cover [offset,end),
// given no existing region already covers it (caller checks that first).
//
//   - If a region touches/overlaps [offset,end), it is extended purely
//     forward or backward from its current bounds (one direction per call;
//     the caller calls again if the request is still not covered) — already-materialized
//     bytes are never re-fetched or discarded, and each step only adds
//     roughly one window's worth of new bytes (plus whatever the request
//     itself needs), so a long sequential read grows the same region
//     incrementally rather than ever re-pulling its history.
//   - Otherwise (a genuine seek, no nearby region) a fresh window-sized
//     region is created, centered on offset.
//
// Returns the replacement region, the index it replaces (-1 for a brand new
// region), and the [fetchFrom,fetchTo) sub-range that actually needs a
// repository read (a strict subset of the new region — the rest is already
// on disk from earlier growth).
func growthTarget(regions []Region, window, fileSize, offset, end int64) (target Region, idx int, fetchFrom, fetchTo int64) {
	if i := nearbyIndex(regions, offset, end); i >= 0 {
		r := regions[i]

		newStart := r.Start
		newEnd := r.End

		if offset < newStart {
			newStart = max64(0, offset-window/2)
		}

		if end > newEnd {
			newEnd = min64(fileSize, max64(end, r.End+window))
		}

		// One direction per step: the target must never claim bytes the
		// fetch range doesn't read. A request reaching past both ends (a
		// whole-file fetchContents over a seek region) takes two steps,
		// forward then backward (Cache.grow loops); claiming
		// [newStart,newEnd) after fetching only [r.End,newEnd) left
		// [newStart,r.Start) as zeros in the file fileproviderd got
		// (prompts/149).
		switch {
		case newEnd > r.End:
			return Region{Start: r.Start, End: newEnd}, i, r.End, newEnd
		case newStart < r.Start:
			return Region{Start: newStart, End: r.End}, i, newStart, r.Start
		default:
			// Shouldn't happen (nearbyIndex implies an uncovered request means
			// something changes), but stay a no-op rather than mis-fetch.
			return r, i, 0, 0
		}
	}

	half := window / 2
	start := max64(0, offset-half)
	stop := min64(fileSize, max64(end, offset+half))

	return Region{Start: start, End: stop}, -1, start, stop
}
