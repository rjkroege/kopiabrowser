package main

// parse.go reads gokopiafp's extension log (extension-stderr.log — the Go
// stdlib logger's destination, set via kfp_set_log_path; see
// prompts/045-audit-harness-fileprovider-cross-check.md's addendum for why
// this file, not Swift's os_log, is the audit's input) and reconstructs, in
// log order:
//
//   - uploadBatch: one per session-driven CreateSnapshot call — the
//     "[snapshot] modified going into upload"/"commit skip" lines
//     (createsnapshot.go) bracketed by the "stats snapshot" event that
//     names the manifest they produced.
//   - rebaseSample: one per "stats rebase" event (session/snapshots.go's
//     rebaseToLatest) — an externally-driven fast-forward onto another
//     client's manifest.
//   - pollSample: one per "stats poll" event — informational only.
//
// This is a best-effort reconstruction, not a guarantee: two uploads racing
// (exactly the scenario prompts/046/047 describe, since the single-writer
// actor those issues call for doesn't exist yet) can interleave their
// "modified going into upload" lines. A misattributed batch is not a bug in
// this parser to hide — it is itself evidence of the underlying race, and
// will surface as a MISSING or UNEXPLAINED finding downstream.

import (
	"bufio"
	"encoding/json"
	"io"
	"regexp"
	"time"
)

var (
	lineTimeRe  = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) `)
	statsLineRe = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) stats (\w+) (\{.*\})$`)
	modifiedRe  = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} \[snapshot\] modified going into upload \(trigger=([^)]*)\): id="([^"]*)" type="([^"]*)" parent="([^"]*)" name="([^"]*)" dirty=(true|false) tombstone=(true|false)$`)
	commitSkipRe = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} \[snapshot\] commit skip \([^)]*\): id="([^"]*)"`)
)

const logTimeLayout = "2006/01/02 15:04:05"

// modifiedEntry is one record createsnapshot.go logged as going into an
// upload, before that upload's own resulting manifest id is known.
type modifiedEntry struct {
	ID, Type, ParentID, Name string
	Dirty, Tombstone         bool
}

// uploadBatch is everything logged for one session-driven CreateSnapshot
// call: the records it captured (minus any it ended up skipping), and —
// once the terminating "stats snapshot" line is seen — the manifest id that
// upload produced.
type uploadBatch struct {
	Trigger  string
	Modified []modifiedEntry
	skipped  map[string]bool
	Manifest string // filled in when closed by a matching stats-snapshot event
	Time     time.Time
}

func (b *uploadBatch) expected() []modifiedEntry {
	out := make([]modifiedEntry, 0, len(b.Modified))

	for _, m := range b.Modified {
		if b.skipped[m.ID] {
			continue
		}

		out = append(out, m)
	}

	return out
}

// rebaseSample is one "stats rebase" event: an externally-driven fast-forward
// of the mutable top from PrevManifest onto Manifest.
type rebaseSample struct {
	PrevManifest, Manifest             string
	Updated, Added, Removed, Conflicts int
	Time                               time.Time
}

// pollSample is one "stats poll" event — informational cross-check only (no
// per-path detail to verify against a diff).
type pollSample struct {
	Base, Latest string
	Time         time.Time
}

// parsedLog is the result of scanning one extension-stderr.log. Start/End
// bound every timestamp seen on any line (not just recognized event lines) —
// the log's actual coverage window, for scoping which repository snapshots
// are even worth diffing against (main.go's -since/-until default).
type parsedLog struct {
	Batches    []uploadBatch
	Rebases    []rebaseSample
	Polls      []pollSample
	Start, End time.Time
}

// parseLog scans r line by line, in order. See the package doc comment above
// for the batching heuristic and its known limitation under racing uploads.
func parseLog(r io.Reader) (parsedLog, error) {
	var out parsedLog

	open := map[string]*uploadBatch{} // trigger -> batch awaiting its stats-snapshot line

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024) // stats JSON lines can be long

	for sc.Scan() {
		line := sc.Text()

		if lm := lineTimeRe.FindStringSubmatch(line); lm != nil {
			if t, terr := time.Parse(logTimeLayout, lm[1]); terr == nil {
				if out.Start.IsZero() || t.Before(out.Start) {
					out.Start = t
				}

				if t.After(out.End) {
					out.End = t
				}
			}
		}

		if m := modifiedRe.FindStringSubmatch(line); m != nil {
			trigger := m[1]

			b, ok := open[trigger]
			if !ok {
				b = &uploadBatch{Trigger: trigger, skipped: map[string]bool{}}
				open[trigger] = b
			}

			b.Modified = append(b.Modified, modifiedEntry{
				ID: m[2], Type: m[3], ParentID: m[4], Name: m[5],
				Dirty: m[6] == "true", Tombstone: m[7] == "true",
			})

			continue
		}

		if m := commitSkipRe.FindStringSubmatch(line); m != nil {
			id := m[1]
			for _, b := range open {
				b.skipped[id] = true
			}

			continue
		}

		m := statsLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		t, _ := time.Parse(logTimeLayout, m[1]) // zero time on parse failure: non-fatal, informational only
		kind, raw := m[2], []byte(m[3])

		switch kind {
		case "snapshot":
			var e struct {
				Trigger  string `json:"trigger"`
				Manifest string `json:"manifest"`
				Err      string `json:"err"`
			}
			if err := json.Unmarshal(raw, &e); err != nil || e.Err != "" || e.Manifest == "" {
				continue // failed upload: nothing landed in the repo to diff against
			}

			b, ok := open[e.Trigger]
			if !ok {
				b = &uploadBatch{Trigger: e.Trigger, skipped: map[string]bool{}}
			} else {
				delete(open, e.Trigger)
			}

			b.Manifest = e.Manifest
			b.Time = t
			out.Batches = append(out.Batches, *b)

		case "rebase":
			var e struct {
				PrevManifest string `json:"prevManifest"`
				Manifest     string `json:"manifest"`
				Updated      int    `json:"updated"`
				Added        int    `json:"added"`
				Removed      int    `json:"removed"`
				Conflicts    int    `json:"conflicts"`
			}
			if err := json.Unmarshal(raw, &e); err != nil || e.Manifest == "" || e.PrevManifest == "" || e.PrevManifest == e.Manifest {
				continue
			}

			out.Rebases = append(out.Rebases, rebaseSample{
				PrevManifest: e.PrevManifest, Manifest: e.Manifest,
				Updated: e.Updated, Added: e.Added, Removed: e.Removed, Conflicts: e.Conflicts,
				Time: t,
			})

		case "poll":
			var e struct {
				Base   string `json:"base"`
				Latest string `json:"latest"`
			}
			if err := json.Unmarshal(raw, &e); err != nil {
				continue
			}

			out.Polls = append(out.Polls, pollSample{Base: e.Base, Latest: e.Latest, Time: t})
		}
	}

	return out, sc.Err()
}
