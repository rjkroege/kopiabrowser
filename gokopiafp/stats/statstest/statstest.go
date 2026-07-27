// Package statstest is test-only support for folding a stats.Recorder's
// captured events into per-kind aggregates. It is imported only from _test.go
// files, so it is never linked into the shipped extension.
//
// The production Recorder only logs (design §9.1); the per-kind summary that
// will back the app-UI `stats.get` op is unbuilt and will be reworked when that
// UI lands. Until then its logic lives here, where the tests that assert on
// counts and short-circuit sums exercise it.
package statstest

import "github.com/rjkroege/kopiabrowser/gokopiafp/stats"

// Aggregate summarizes all captured events of one kind: how many occurred and
// the running total of each numeric field.
type Aggregate struct {
	Count int64
	Sums  map[string]float64
}

// Aggregates folds captured events (stats.Recorder.Captured) into per-kind
// counts and numeric-field sums.
func Aggregates(events []stats.Event) map[string]Aggregate {
	out := map[string]Aggregate{}

	for _, e := range events {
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
	}
}
