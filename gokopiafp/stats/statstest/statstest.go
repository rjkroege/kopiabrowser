// Package statstest is test-only support for folding a stats.Recorder's logged
// events into per-kind aggregates. It is imported only from _test.go files, so
// it is never linked into the shipped extension.
//
// The production Recorder only logs (design §9.1); the per-kind summary that
// will back the app-UI `stats.get` op is unbuilt and will be reworked when that
// UI lands. Until then its logic lives here, where the tests that assert on
// counts and short-circuit sums exercise it.
package statstest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// Aggregate summarizes all logged events of one kind: how many occurred and the
// running total of each numeric field.
type Aggregate struct {
	Count int64
	Sums  map[string]float64
}

// Aggregates folds a captured stats log — the standard-logger output the
// Recorder writes (one `stats <kind> <json>` line per event) — into per-kind
// counts and numeric-field sums. Every line that decodes into an Event is
// counted; anything else (freeform diagnostics) is ignored. The buffer is read
// non-destructively, so it may be aggregated more than once.
func Aggregates(buf *bytes.Buffer) map[string]Aggregate {
	out := map[string]Aggregate{}

	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		e, ok := decode(sc.Text())
		if !ok {
			continue
		}

		a, ok := out[e.Kind()]
		if !ok {
			a = Aggregate{Sums: map[string]float64{}}
		}

		a.Count++
		fold(e, a.Sums)
		out[e.Kind()] = a
	}

	return out
}

// decode parses one logged line of the form `stats <kind> <json>` back into the
// concrete Event its kind names. Lines without the marker, or whose payload does
// not unmarshal, are reported as non-events.
func decode(line string) (stats.Event, bool) {
	i := strings.Index(line, "stats ")
	if i < 0 {
		return nil, false
	}

	kind, data, ok := strings.Cut(line[i+len("stats "):], " ")
	if !ok {
		return nil, false
	}

	raw := []byte(data)

	// Decode into the concrete struct the kind names, returning it as a value
	// (not a pointer) so it matches fold's type switch.
	switch kind {
	case "snapshot":
		var e stats.SnapshotEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "store":
		var e stats.StoreEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "reconcile":
		var e stats.ReconcileEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "poll":
		var e stats.PollEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "rebase":
		var e stats.RebaseEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "fetch":
		var e stats.FetchEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "conflict":
		var e stats.ConflictEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "dispatch":
		var e stats.DispatchEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	case "lock":
		var e stats.LockEvent
		if json.Unmarshal(raw, &e) == nil {
			return e, true
		}
	}

	return nil, false
}

// fold adds e's numeric fields into sums. Kinds with no numeric fields
// (reconcile, conflict) contribute only to the count.
func fold(e stats.Event, sums map[string]float64) {
	switch ev := e.(type) {
	case stats.SnapshotEvent:
		sums["duration_ms"] += float64(ev.DurationMs)
		sums["files_reused"] += float64(ev.FilesReused)
		sums["files_hashed"] += float64(ev.FilesHashed)
		sums["clean_opens"] += float64(ev.CleanOpens)
		sums["skipped"] += float64(ev.Skipped)
	case stats.StoreEvent:
		sums["batch"] += float64(ev.Batch)
	case stats.PollEvent:
		sums["count"] += float64(ev.Count)
		sums["added"] += float64(ev.Added)
		sums["removed"] += float64(ev.Removed)
		sums["ms"] += float64(ev.Ms)
	case stats.RebaseEvent:
		sums["updated"] += float64(ev.Updated)
		sums["added"] += float64(ev.Added)
		sums["removed"] += float64(ev.Removed)
		sums["conflicts"] += float64(ev.Conflicts)
	case stats.FetchEvent:
		sums["bytes"] += float64(ev.Bytes)
		sums["ms"] += float64(ev.Ms)
	case stats.DispatchEvent:
		sums["count"] += float64(ev.Count)
		sums["min_ms"] += float64(ev.MinMs)
		sums["p50_ms"] += float64(ev.P50Ms)
		sums["p99_ms"] += float64(ev.P99Ms)
		sums["max_ms"] += float64(ev.MaxMs)
	case stats.LockEvent:
		sums["count"] += float64(ev.Count)
		sums["min_us"] += float64(ev.MinUs)
		sums["p50_us"] += float64(ev.P50Us)
		sums["p99_us"] += float64(ev.P99Us)
		sums["max_us"] += float64(ev.MaxUs)
	}
}
