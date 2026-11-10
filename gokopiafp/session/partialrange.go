package session

import "github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"

// Partial-fetch range arithmetic (prompts/149, 120 sub-prompt G). The
// header for fetchPartialContents (NSFileProviderPartialContentFetching):
// "The implementation can provide any properly aligned range that covers
// the requested range (including the entire item). … The location … should
// be a multiple of this value … The length of the fetched range should be a
// multiple of this value, with an exception for the end of the file". And:
// "The alignment value should not be expected to be stable across reboots",
// while the prefetch cache's regions persist, so a cached region can sit off
// the current alignment.

// alignedRequest rounds fileproviderd's minimal range [location,
// location+length) outward to align and clamps it to [0, size]. A request
// that starts at or past EOF becomes the last aligned block up to EOF,
// [alignDown(size), size): it still reaches EOF, never runs backwards, and
// never asks the cache for bytes past the end.
func alignedRequest(size, location, length, align int64) (start, end int64) {
	start = min(alignDown(max(location, 0), align), alignDown(size, align))
	end = max(min(alignUp(max(location, 0)+max(length, 0), align), size), start)

	return start, end
}

// alignedRegion trims a covering region to the alignment grid: its start
// up to the next multiple of align, its end down to one unless it is EOF.
// Both stay outside the aligned request it covers ([start,end) from
// alignedRequest), so the trimmed region still covers it.
func alignedRegion(r prefetch.Region, size, align int64) prefetch.Region {
	start := alignUp(r.Start, align)

	end := r.End
	if end < size {
		end = alignDown(end, align)
	}

	return prefetch.Region{Start: start, End: max(end, start)}
}

func alignDown(n, align int64) int64 { return n / align * align }

func alignUp(n, align int64) int64 { return (n + align - 1) / align * align }
