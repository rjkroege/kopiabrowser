package main

import (
	"encoding/json"
	"testing"
	"time"
)

// TestEmptyStoreSerializesEmptyArraysNotNull pins a real bug caught during
// this tool's first live smoke test: ColdStarts()/Reconciliation() on a
// freshly created Store returned a nil slice, which encoding/json renders
// as the JSON literal `null` rather than `[]` — breaking any client-side
// `list.length`/`list.map()` call (exactly what the dashboard's JS does)
// before the first cold start or reconciliation sample has ever arrived.
func TestEmptyStoreSerializesEmptyArraysNotNull(t *testing.T) {
	s := NewStore(10)

	for name, v := range map[string]any{
		"Events":         s.Events("", time.Time{}),
		"ColdStarts":     s.ColdStarts(),
		"Reconciliation": s.Reconciliation(),
	} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s: Marshal: %v", name, err)
		}

		if got := string(data); got != "[]" {
			t.Errorf("%s on an empty Store serialized to %q, want \"[]\" (a nil slice encodes as \"null\", which breaks list.length/.map() client-side)", name, got)
		}
	}
}
