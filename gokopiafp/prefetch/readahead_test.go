package prefetch

import (
	"context"
	"testing"
)

// prompts/191: with the read-ahead off (an expensive network), a growth
// fetches only the bytes asked for, and a later request just past them
// extends the region by exactly what it needs.
func TestSetReadAheadOffFetchesOnlyTheRequest(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 1_000_000}

	c.SetReadAhead(false)

	path, region, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 100, 10)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	if region != (Region{Start: 100, End: 110}) {
		t.Fatalf("region = %v, want exactly [100,110) with read-ahead off", region)
	}

	verifyBytes(t, path, 100, 10)

	_, region, err = c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 105, 10)
	if err != nil {
		t.Fatalf("Ensure (extend): %v", err)
	}

	if region != (Region{Start: 100, End: 115}) {
		t.Fatalf("extended region = %v, want [100,115)", region)
	}

	c.SetReadAhead(true)

	_, region, err = c.Ensure(context.Background(), r, nil, "item2", "obj2", r.size, 1000, 10)
	if err != nil {
		t.Fatalf("Ensure (read-ahead on): %v", err)
	}

	if region.Width() <= 10 {
		t.Fatalf("region = %v with read-ahead back on, want the window around the request", region)
	}
}
