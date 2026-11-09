package main

import (
	"sync"
	"time"
)

// Event is one parsed `stats <kind> {...}` line. Fields is the decoded JSON
// payload, kept generic (rather than the typed structs in gokopiafp/stats)
// so a new stats kind shows up in the dashboard without a code change here.
type Event struct {
	Time   time.Time      `json:"time"`
	Kind   string         `json:"kind"`
	Fields map[string]any `json:"fields"`
}

// ColdStart is one parsed `[session] cold start: ...` line
// (prompts/090's logColdStart).
type ColdStart struct {
	Time              time.Time `json:"time"`
	Graceful          bool      `json:"graceful"`
	SinceLastShutdown *float64  `json:"sinceLastShutdownSec,omitempty"`
	Raw               string    `json:"raw"`
}

// ReconciliationSample is one poll of fileproviderd's backlog: prompts/080
// W7.1's buckets (reconcile.go's bucket* names, fpdb.Backlog), summed over
// the sampled domains.
type ReconciliationSample struct {
	Time    time.Time      `json:"time"`
	Buckets map[string]int `json:"buckets"`
}

// ReconciliationSource describes where the reconciliation chart's data
// comes from: the domains sampled and their databases, located by xattr
// (fpdb.Locate), or an explicit -reconciliation-db path, which the
// dashboard flags as not checked against any domain.
type ReconciliationSource struct {
	Domains  []string `json:"domains,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Explicit bool     `json:"explicit"`
	OK       bool     `json:"ok"`
	Error    string   `json:"error,omitempty"`
}

// Store is an in-memory, bounded, thread-safe holder for everything this
// tool has observed since it started. Nothing is persisted to disk — a
// restart starts the picture over, by design (it's a live-progress monitor,
// not a system of record; the durable record is the log file itself, which
// tools/statsview.sh and this tool's own -log flag both read directly).
type Store struct {
	mu  sync.Mutex
	cap int

	events               []Event
	coldStarts           []ColdStart
	reconcile            []ReconciliationSample
	reconciliationSource ReconciliationSource
}

func NewStore(cap int) *Store {
	if cap <= 0 {
		cap = 20000
	}

	return &Store{cap: cap}
}

func (s *Store) AddEvent(e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, e)
	if len(s.events) > s.cap*2 {
		s.events = append([]Event(nil), s.events[len(s.events)-s.cap:]...)
	}
}

func (s *Store) AddColdStart(c ColdStart) {
	s.mu.Lock()
	defer s.mu.Unlock()

	const maxColdStarts = 1000

	s.coldStarts = append(s.coldStarts, c)
	if len(s.coldStarts) > maxColdStarts*2 {
		s.coldStarts = append([]ColdStart(nil), s.coldStarts[len(s.coldStarts)-maxColdStarts:]...)
	}
}

func (s *Store) AddReconciliation(r ReconciliationSample) {
	s.mu.Lock()
	defer s.mu.Unlock()

	const maxSamples = 5000

	s.reconcile = append(s.reconcile, r)
	if len(s.reconcile) > maxSamples*2 {
		s.reconcile = append([]ReconciliationSample(nil), s.reconcile[len(s.reconcile)-maxSamples:]...)
	}
}

// Events returns a copy of events matching kind (all kinds if "") observed
// at or after since (all history if zero).
func (s *Store) Events(kind string, since time.Time) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]Event, 0, len(s.events))

	for _, e := range s.events {
		if kind != "" && e.Kind != kind {
			continue
		}

		if !since.IsZero() && e.Time.Before(since) {
			continue
		}

		out = append(out, e)
	}

	return out
}

// ColdStarts returns a copy of every cold-start event seen, oldest first.
// Always non-nil (encodes as JSON "[]", never "null", so the dashboard's
// list.length/.map() calls never need a null check).
func (s *Store) ColdStarts() []ColdStart {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]ColdStart, len(s.coldStarts))
	copy(out, s.coldStarts)

	return out
}

// Reconciliation returns a copy of every polled sample, oldest first.
// Always non-nil, same reasoning as ColdStarts.
func (s *Store) Reconciliation() []ReconciliationSample {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]ReconciliationSample, len(s.reconcile))
	copy(out, s.reconcile)

	return out
}

// SetReconciliationSource records where the reconciliation chart's data
// came from in the latest sample (pollReconciliation, every sample), with
// OK false and Error set when that sample failed.
func (s *Store) SetReconciliationSource(src ReconciliationSource) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reconciliationSource = src
}

func (s *Store) ReconciliationSource() ReconciliationSource {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.reconciliationSource
}

// Summary is a quick per-kind event count plus a few headline numbers, for
// the dashboard's top bar and for a plain-text/curl-friendly glance.
type Summary struct {
	KindCounts           map[string]int       `json:"kindCounts"`
	TotalEvents          int                  `json:"totalEvents"`
	ColdStarts           int                  `json:"coldStarts"`
	LastColdStart        *ColdStart           `json:"lastColdStart,omitempty"`
	OldestEvent          *time.Time           `json:"oldestEvent,omitempty"`
	NewestEvent          *time.Time           `json:"newestEvent,omitempty"`
	ReconciliationSource ReconciliationSource `json:"reconciliationSource"`
}

func (s *Store) Summary() Summary {
	s.mu.Lock()
	defer s.mu.Unlock()

	sum := Summary{KindCounts: map[string]int{}}

	for _, e := range s.events {
		sum.KindCounts[e.Kind]++
		sum.TotalEvents++

		if sum.OldestEvent == nil || e.Time.Before(*sum.OldestEvent) {
			t := e.Time
			sum.OldestEvent = &t
		}

		if sum.NewestEvent == nil || e.Time.After(*sum.NewestEvent) {
			t := e.Time
			sum.NewestEvent = &t
		}
	}

	sum.ColdStarts = len(s.coldStarts)
	if n := len(s.coldStarts); n > 0 {
		last := s.coldStarts[n-1]
		sum.LastColdStart = &last
	}

	sum.ReconciliationSource = s.reconciliationSource

	return sum
}
