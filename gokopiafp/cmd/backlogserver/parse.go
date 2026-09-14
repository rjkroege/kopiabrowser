package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// logTimeLayout matches the standard library logger's default timestamp
// (log.Ldate | log.Ltime, no timezone — local time, per gokopiafp's
// convention: stats.Recorder writes via `log.Printf`, no custom flags set).
const logTimeLayout = "2006/01/02 15:04:05"

// Two on-disk stats-event formats both occur in the wild (tools/statsview.sh
// hit the same thing, 2026-09-13, prompts/005's close-out): compact single-
// line JSON, which is what the running extension actually emits, and an
// older pretty-printed multi-line block form kept here in case a build or
// logging mode ever produces it again.
var (
	statsCompactRE = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) stats ([a-z_]+) (\{.*\})\s*$`)
	statsHeaderRE  = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) stats ([a-z_]+)\s*$`)

	// [session] cold start: graceful=true sinceLastShutdown=87.4s
	// [session] cold start: graceful=false (no prior graceful-close marker found ...)
	coldStartRE = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[session\] cold start: graceful=(true|false)(?: sinceLastShutdown=([0-9.]+)s)?`)
)

// tailAndParse follows path like `tail -f` (starting at the current end —
// this is a live-progress monitor, not a historical backfill tool; see
// main.go's package comment) and feeds parsed events into store until ctx
// is done or a real read error occurs.
func tailAndParse(ctx context.Context, path string, store *Store) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck

	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}

	r := bufio.NewReaderSize(f, 64*1024)

	// pendingKind/pendingTime hold a multi-line-form header until either the
	// expected "{" arrives (start collecting) or a non-"{" line shows it
	// wasn't actually a multi-line block header after all (rare, but the
	// compact-form regex above already claims the common case first).
	var (
		pendingKind string
		pendingTime time.Time
		collecting  bool
		buf         strings.Builder
	)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if line != "" {
					// partial line at EOF: wait for the rest instead of
					// parsing a truncated write.
					if _, serr := f.Seek(-int64(len(line)), io.SeekCurrent); serr == nil {
						r.Reset(f)
					}
				}

				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}

				continue
			}

			return err
		}

		line = strings.TrimRight(line, "\n")

		if collecting {
			if line == "}" {
				var fields map[string]any
				if jerr := json.Unmarshal([]byte("{"+buf.String()+"}"), &fields); jerr == nil {
					store.AddEvent(Event{Time: pendingTime, Kind: pendingKind, Fields: fields})
				}

				collecting = false
				buf.Reset()

				continue
			}

			buf.WriteString(line)

			continue
		}

		if m := statsCompactRE.FindStringSubmatch(line); m != nil {
			t, terr := time.ParseInLocation(logTimeLayout, m[1], time.Local)
			if terr == nil {
				var fields map[string]any
				if jerr := json.Unmarshal([]byte(m[3]), &fields); jerr == nil {
					store.AddEvent(Event{Time: t, Kind: m[2], Fields: fields})
				}
			}

			continue
		}

		if m := statsHeaderRE.FindStringSubmatch(line); m != nil {
			if t, terr := time.ParseInLocation(logTimeLayout, m[1], time.Local); terr == nil {
				pendingTime, pendingKind = t, m[2]
			}

			continue
		}

		if line == "{" && pendingKind != "" {
			collecting = true
			buf.Reset()

			continue
		}

		pendingKind = ""

		if m := coldStartRE.FindStringSubmatch(line); m != nil {
			t, terr := time.ParseInLocation(logTimeLayout, m[1], time.Local)
			if terr != nil {
				continue
			}

			cs := ColdStart{Time: t, Graceful: m[2] == "true", Raw: line}

			if m[3] != "" {
				if v, verr := strconv.ParseFloat(m[3], 64); verr == nil {
					cs.SinceLastShutdown = &v
				}
			}

			store.AddColdStart(cs)
		}
	}
}
