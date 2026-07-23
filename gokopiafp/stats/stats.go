// Package stats is the KopiaBrowser observability subsystem. It has two
// facets: Recorder (design.md §9.1) appends structured events as JSON lines to
// a size-rotated events.ndjson for offline analysis and folds them into the
// in-memory aggregates behind the `stats.get` FFI op; Logger (logger.go) writes
// freeform timestamped diagnostic lines to fd 2 / the durable app-group log.
// They share a package but not a sink — see logger.go for why they stay
// distinct.
package stats

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pkg/errors"
)

const (
	eventsFileName = "events.ndjson"
	rotatedName    = "events.1.ndjson"

	// DefaultMaxLogBytes is the rotation threshold for events.ndjson.
	DefaultMaxLogBytes = 8 << 20
)

// Recorder logs events and maintains aggregates. A nil *Recorder is valid
// and discards everything, so instrumentation call sites need no guards.
type Recorder struct {
	mu       sync.Mutex
	dir      string
	f        *os.File
	size     int64
	maxBytes int64
	agg      map[string]*Aggregate
}

// Aggregate summarizes all events of one kind.
type Aggregate struct {
	Count int64              `json:"count"`
	Sums  map[string]float64 `json:"sums,omitempty"`
	Last  time.Time          `json:"last"`
}

// New creates a Recorder logging into dir/events.ndjson (appending if it
// already exists).
func New(dir string) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.Wrap(err, "creating stats dir")
	}

	f, err := os.OpenFile(filepath.Join(dir, eventsFileName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, errors.Wrap(err, "opening stats log")
	}

	pos, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		f.Close() //nolint:errcheck
		return nil, errors.Wrap(err, "sizing stats log")
	}

	return &Recorder{
		dir:      dir,
		f:        f,
		size:     pos,
		maxBytes: DefaultMaxLogBytes,
		agg:      map[string]*Aggregate{},
	}, nil
}

// Event records one event of the given kind. Numeric field values are also
// folded into the aggregate sums for the kind.
func (r *Recorder) Event(kind string, fields map[string]any) {
	if r == nil {
		return
	}

	now := time.Now().UTC()

	line := make(map[string]any, len(fields)+2)
	line["time"] = now.Format(time.RFC3339Nano)
	line["kind"] = kind

	for k, v := range fields {
		line[k] = v
	}

	data, err := json.Marshal(line)
	if err != nil {
		return // malformed field value; drop rather than fail the caller
	}

	data = append(data, '\n')

	r.mu.Lock()
	defer r.mu.Unlock()

	a := r.agg[kind]
	if a == nil {
		a = &Aggregate{Sums: map[string]float64{}}
		r.agg[kind] = a
	}

	a.Count++
	a.Last = now

	for k, v := range fields {
		switch n := v.(type) {
		case int:
			a.Sums[k] += float64(n)
		case int64:
			a.Sums[k] += float64(n)
		case float64:
			a.Sums[k] += n
		}
	}

	if r.f == nil {
		return
	}

	if r.size+int64(len(data)) > r.maxBytes {
		r.rotateLocked()
	}

	if n, err := r.f.Write(data); err == nil {
		r.size += int64(n)
	}
}

func (r *Recorder) rotateLocked() {
	r.f.Close()                                                                        //nolint:errcheck
	os.Rename(filepath.Join(r.dir, eventsFileName), filepath.Join(r.dir, rotatedName)) //nolint:errcheck

	f, err := os.OpenFile(filepath.Join(r.dir, eventsFileName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		r.f = nil
		return
	}

	r.f = f
	r.size = 0
}

// Aggregates returns a copy of the per-kind aggregates (backs `stats.get`).
func (r *Recorder) Aggregates() map[string]Aggregate {
	if r == nil {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	out := make(map[string]Aggregate, len(r.agg))

	for k, a := range r.agg {
		sums := make(map[string]float64, len(a.Sums))
		for sk, sv := range a.Sums {
			sums[sk] = sv
		}

		out[k] = Aggregate{Count: a.Count, Sums: sums, Last: a.Last}
	}

	return out
}

// Close closes the log file.
func (r *Recorder) Close() error {
	if r == nil || r.f == nil {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	err := r.f.Close()
	r.f = nil

	return errors.Wrap(err, "closing stats log")
}
