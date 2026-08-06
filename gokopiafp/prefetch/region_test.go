package prefetch

import (
	"reflect"
	"testing"
)

func TestCoveringAndNearby(t *testing.T) {
	rs := []Region{{0, 100}, {500, 600}}

	if _, ok := covering(rs, 10, 50); !ok {
		t.Fatal("expected [10,50) to be covered by [0,100)")
	}

	if _, ok := covering(rs, 90, 110); ok {
		t.Fatal("did not expect [90,110) to be covered — straddles a gap")
	}

	if idx := nearbyIndex(rs, 95, 110); idx != 0 {
		t.Fatalf("expected region 0 to be nearby for [95,110), got %d", idx)
	}

	if idx := nearbyIndex(rs, 200, 300); idx != -1 {
		t.Fatalf("expected no nearby region for [200,300), got %d", idx)
	}
}

func TestMergeAdjacent(t *testing.T) {
	in := []Region{{500, 600}, {0, 100}, {100, 250}, {700, 800}}
	got := mergeAdjacent(in)
	want := []Region{{0, 250}, {500, 600}, {700, 800}}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeAdjacent(%v) = %v, want %v", in, got, want)
	}
}

func TestMergeAdjacentOverlap(t *testing.T) {
	in := []Region{{0, 100}, {50, 150}}
	got := mergeAdjacent(in)
	want := []Region{{0, 150}}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeAdjacent(%v) = %v, want %v", in, got, want)
	}
}

func TestGrowthTargetFreshSeek(t *testing.T) {
	// No existing regions: a seek to 1000 with a 100-byte window creates a
	// symmetric-ish window around it, at minimum covering the request.
	target, idx, from, to := growthTarget(nil, 100, 10000, 1000, 1010)

	if idx != -1 {
		t.Fatalf("expected a fresh region (idx -1), got %d", idx)
	}

	if !target.contains(1000, 1010) {
		t.Fatalf("target %v does not cover the request [1000,1010)", target)
	}

	if target.Width() > 100 && target.Start != 0 && target.End != 10000 {
		t.Fatalf("target %v wider than window without hitting file bounds", target)
	}

	if from != target.Start || to != target.End {
		t.Fatalf("fresh region should fetch its whole span, got [%d,%d) for target %v", from, to, target)
	}
}

func TestGrowthTargetExtendForwardIsIncremental(t *testing.T) {
	// A region already at the window width, extended by a request just past
	// its edge, must only fetch the NEW delta — not re-fetch its history.
	window := int64(1000)
	existing := []Region{{0, 1000}}

	target, idx, from, to := growthTarget(existing, window, 1_000_000, 1000, 1010)

	if idx != 0 {
		t.Fatalf("expected to extend region 0, got idx=%d", idx)
	}

	if target.Start != 0 {
		t.Fatalf("forward extension must not move Start, got %v", target)
	}

	if from != 1000 {
		t.Fatalf("expected fetch to start exactly at the old region's End (1000), got %d", from)
	}

	if to <= 1010 {
		t.Fatalf("expected fetch to cover at least the request, got to=%d", to)
	}

	if target.End != to {
		t.Fatalf("target.End (%d) should match fetchTo (%d)", target.End, to)
	}
}

func TestGrowthTargetExtendBackward(t *testing.T) {
	existing := []Region{{1000, 1100}}

	target, idx, from, to := growthTarget(existing, 1000, 1_000_000, 900, 1000)

	if idx != 0 {
		t.Fatalf("expected to extend region 0, got idx=%d", idx)
	}

	if target.End != 1100 {
		t.Fatalf("backward extension must not move End, got %v", target)
	}

	if !target.contains(900, 1000) {
		t.Fatalf("target %v does not cover the backward request", target)
	}

	if from >= to {
		t.Fatalf("expected a non-empty backward fetch range, got [%d,%d)", from, to)
	}
}

func TestGrowthTargetClampsToFileBounds(t *testing.T) {
	target, _, _, to := growthTarget(nil, 1000, 50, 10, 40)

	if target.End > 50 {
		t.Fatalf("target %v exceeds file size 50", target)
	}

	if to > 50 {
		t.Fatalf("fetchTo %d exceeds file size 50", to)
	}
}

func TestRegionComplete(t *testing.T) {
	if !(Region{0, 64 << 20}).Complete(64<<20, 1<<30) {
		t.Fatal("a window-wide region should be complete")
	}

	if !(Region{0, 50}).Complete(64<<20, 50) {
		t.Fatal("a region spanning the whole (small) file should be complete")
	}

	if (Region{0, 100}).Complete(64<<20, 1<<30) {
		t.Fatal("a small region on a huge file should not be complete")
	}
}
