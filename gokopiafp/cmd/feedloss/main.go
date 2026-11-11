// feedloss counts the working-set loss windows W2 and W3 (prompts/162) in
// the unified log, and optionally in the Go logs.
//
// What it counts (lines from Enumerator.swift's FeedLog and Extension.swift,
// all at .error so a Release build keeps them):
//
//   - W2 hit: "FEED GAP W2 …". fileproviderd asked from an anchor older than
//     the newest reply the session built, so that reply never reached it
//     (the header: the system asks only from the last requested or the last
//     returned anchor). The line carries the lost reply's counts.
//   - W3 hit: a W2 gap whose lost reply carried rebase changes ("FEED GAP W2
//     W3"), or "FEED LOST AT CRASH W3": the session died without a close
//     while rebase changes were still pending.
//   - "FEED LOST AT CRASH pending": a non-graceful exit with only non-rebase
//     changes pending (commit clean transitions): reported, not W2 or W3.
//   - Unfinished replies: a "workingSet.changes … anchor=N" line with no
//     "workingSet.finished anchor=N" from the same process. If that process
//     logged nothing afterwards, it died between the two.
//   - Totals for the rates: non-empty replies, and rebases (replies whose
//     rebaseMarked > 0).
//
// Usage:
//
//	feedloss [-last 1d | -start '2026-11-11 09:00' [-end …]] [-golog file]… [-json]
//	feedloss -ndjson saved.ndjson [-golog file]… [-json]
//
// Without -ndjson it runs /usr/bin/log show --style ndjson --info over the
// window itself (read-only). -golog adds the Go-side lines of an
// extension-stderr.log or writer-stderr.log (Debug builds only: a Release
// build doesn't write them).
//
// Exit status: 0 no hit, 1 at least one W2 or W3 hit, 2 usage or read error.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Report is the unified-log count.
type Report struct {
	First, Last string
	Providers   int

	Replies      int // non-empty workingSet.changes replies (new format)
	Finished     int
	ReplyIDs     int
	Rebases      int // replies with rebaseMarked > 0
	RebaseMarked int
	RebaseIDs    int // IDs replies carried from a rebase

	W2Hits, W2LostIDs         int
	W3Hits, W3LostIDs         int
	CrashLosses, CrashLostIDs int
	GapsAhead, Failed, Faults int
	Legacy                    int // reply lines from a build before 162 (no anchor)
	Unfinished                []Unfinished
}

// Unfinished is a reply with no finished line from its process.
type Unfinished struct {
	PID              int
	Anchor           string
	Time             string
	ProcessContinued bool // the process logged something afterwards
}

// GoReport counts the Go-side lines (session/feedmeasure.go, snapshots.go).
type GoReport struct {
	Replies, Rebases           int
	Gaps, GapsW3               int
	CrashLosses, CrashLossesW3 int
	ColdStartsNotGraceful      int
}

var (
	reReply    = regexp.MustCompile(`^workingSet\.changes: \+(\d+) -(\d+)(?: \(more\))? batch \d+ anchor=(\S+) from=\S+ fromRebase=(\d+) rebaseMarked=(\d+)$`)
	reLegacy   = regexp.MustCompile(`^workingSet\.changes: \+(\d+) -(\d+)(?: \(more\))? batch \d+$`)
	reFinished = regexp.MustCompile(`^workingSet\.finished anchor=(\S+)$`)
	reGap      = regexp.MustCompile(`^FEED GAP (W2 W3|W2) from=\S+ built=\S+ lost \+(\d+) -(\d+) fromRebase=(\d+)$`)
	reAhead    = regexp.MustCompile(`^FEED GAP ahead `)
	reCrash    = regexp.MustCompile(`^FEED LOST AT CRASH (W3|pending) \+(\d+) -(\d+) fromRebase=(\d+)`)
	reFault    = regexp.MustCompile(`^FAULT exitAfterFeedReply `)
	reFailed   = regexp.MustCompile(`^workingSet\.enumerateChanges failed:`)

	reGoReply = regexp.MustCompile(`\[session\] feed reply anchor=\S+ from=\S+ \+\d+ -\d+ fromRebase=\d+ rebaseMarked=(\d+) `)
	reGoGap   = regexp.MustCompile(`\[session\] FEED GAP \(prompts/162 W2(, W3)?\)`)
	reGoCrash = regexp.MustCompile(`\[session\] FEED LOST AT CRASH \(prompts/162(, W3)?\)`)
	reGoCold  = regexp.MustCompile(`\[session\] cold start: graceful=false`)
)

func atoi(s string) int {
	n, _ := strconv.Atoi(s) //nolint:errcheck // the regexps match digits only

	return n
}

type event struct {
	Message   string `json:"eventMessage"`
	PID       int    `json:"processID"`
	Timestamp string `json:"timestamp"`
}

// countUnified reads `log show --style ndjson` output.
func countUnified(r io.Reader) (Report, error) {
	var rep Report

	type pending struct {
		anchor, time string
		seq          int
	}

	open := map[int]map[string]pending{} // pid → anchor → reply
	lastSeq := map[int]int{}             // pid → seq of its last line, the fault's own line excepted
	seq := 0

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)

	for sc.Scan() {
		var e event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return rep, fmt.Errorf("line %d: %w", seq+1, err)
		}

		if e.Message == "" && e.PID == 0 { // the trailing {"count":…,"finished":1}
			continue
		}

		seq++
		msg := strings.TrimSpace(e.Message)

		if !reFault.MatchString(msg) || lastSeq[e.PID] == 0 { // the fault's line is no sign of life
			lastSeq[e.PID] = seq
		}

		if rep.First == "" {
			rep.First = e.Timestamp
		}

		rep.Last = e.Timestamp

		switch {
		case reReply.MatchString(msg):
			m := reReply.FindStringSubmatch(msg)
			ids := atoi(m[1]) + atoi(m[2])

			if ids == 0 {
				continue
			}

			rep.Replies++
			rep.ReplyIDs += ids
			rep.RebaseIDs += atoi(m[4])

			if n := atoi(m[5]); n > 0 {
				rep.Rebases++
				rep.RebaseMarked += n
			}

			if open[e.PID] == nil {
				open[e.PID] = map[string]pending{}
			}

			open[e.PID][m[3]] = pending{anchor: m[3], time: e.Timestamp, seq: seq}
		case reLegacy.MatchString(msg):
			rep.Legacy++
		case reFinished.MatchString(msg):
			rep.Finished++
			delete(open[e.PID], reFinished.FindStringSubmatch(msg)[1])
		case reGap.MatchString(msg):
			m := reGap.FindStringSubmatch(msg)
			ids := atoi(m[2]) + atoi(m[3])
			rep.W2Hits++
			rep.W2LostIDs += ids

			if m[1] == "W2 W3" {
				rep.W3Hits++
				rep.W3LostIDs += ids
			}
		case reAhead.MatchString(msg):
			rep.GapsAhead++
		case reCrash.MatchString(msg):
			m := reCrash.FindStringSubmatch(msg)
			ids := atoi(m[2]) + atoi(m[3])
			rep.CrashLosses++
			rep.CrashLostIDs += ids

			if m[1] == "W3" {
				rep.W3Hits++
				rep.W3LostIDs += ids
			}
		case reFault.MatchString(msg):
			rep.Faults++
		case reFailed.MatchString(msg):
			rep.Failed++
		}
	}

	if err := sc.Err(); err != nil {
		return rep, err
	}

	rep.Providers = len(lastSeq)

	for pid, byAnchor := range open {
		for _, p := range byAnchor {
			rep.Unfinished = append(rep.Unfinished, Unfinished{
				PID: pid, Anchor: p.anchor, Time: p.time,
				ProcessContinued: lastSeq[pid] > p.seq,
			})
		}
	}

	sort.Slice(rep.Unfinished, func(i, j int) bool {
		if rep.Unfinished[i].Time != rep.Unfinished[j].Time {
			return rep.Unfinished[i].Time < rep.Unfinished[j].Time
		}

		return rep.Unfinished[i].PID < rep.Unfinished[j].PID
	})

	return rep, nil
}

// countGoLog reads an extension-stderr.log or writer-stderr.log.
func countGoLog(r io.Reader) (GoReport, error) {
	var g GoReport

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)

	for sc.Scan() {
		line := sc.Text()

		switch {
		case reGoReply.MatchString(line):
			g.Replies++

			if atoi(reGoReply.FindStringSubmatch(line)[1]) > 0 {
				g.Rebases++
			}
		case reGoGap.MatchString(line):
			g.Gaps++

			if reGoGap.FindStringSubmatch(line)[1] != "" {
				g.GapsW3++
			}
		case reGoCrash.MatchString(line):
			g.CrashLosses++

			if reGoCrash.FindStringSubmatch(line)[1] != "" {
				g.CrashLossesW3++
			}
		case reGoCold.MatchString(line):
			g.ColdStartsNotGraceful++
		}
	}

	return g, sc.Err()
}

func pct(n, of int) string {
	if of == 0 {
		return "n/a"
	}

	return fmt.Sprintf("%.2f%%", 100*float64(n)/float64(of))
}

func printReport(w io.Writer, r Report, gos map[string]GoReport) {
	fmt.Fprintf(w, "window: %s .. %s, %d Provider process(es)\n", r.First, r.Last, r.Providers)
	fmt.Fprintf(w, "W2 hits: %d (%d IDs) of %d non-empty replies (%s)\n", r.W2Hits, r.W2LostIDs, r.Replies, pct(r.W2Hits, r.Replies))
	fmt.Fprintf(w, "W3 hits: %d (%d IDs) of %d rebases (%s)\n", r.W3Hits, r.W3LostIDs, r.Rebases, pct(r.W3Hits, r.Rebases))
	fmt.Fprintf(w, "lost at a non-graceful exit: %d time(s), %d IDs (W3 ones are in the W3 line)\n", r.CrashLosses, r.CrashLostIDs)
	fmt.Fprintf(w, "replies: %d non-empty (%d IDs, %d from a rebase), %d finished; rebases marked %d IDs\n",
		r.Replies, r.ReplyIDs, r.RebaseIDs, r.Finished, r.RebaseMarked)
	fmt.Fprintf(w, "unfinished replies: %d\n", len(r.Unfinished))

	for _, u := range r.Unfinished {
		what := "process logged nothing after it (died before the finish)"
		if u.ProcessContinued {
			what = "process kept logging (observer call never returned?)"
		}

		fmt.Fprintf(w, "  pid %d anchor %s at %s: %s\n", u.PID, u.Anchor, u.Time, what)
	}

	fmt.Fprintf(w, "other: %d gap(s) ahead (store reset), %d enumerateChanges failure(s), %d forced fault exit(s), %d pre-162 reply line(s)\n",
		r.GapsAhead, r.Failed, r.Faults, r.Legacy)

	names := make([]string, 0, len(gos))
	for n := range gos {
		names = append(names, n)
	}

	sort.Strings(names)

	for _, n := range names {
		g := gos[n]
		fmt.Fprintf(w, "go log %s: %d replies (%d with a rebase), %d gap(s) (%d W3), %d crash loss(es) (%d W3), %d non-graceful cold start(s)\n",
			n, g.Replies, g.Rebases, g.Gaps, g.GapsW3, g.CrashLosses, g.CrashLossesW3, g.ColdStartsNotGraceful)
	}
}

const predicate = `subsystem == "org.liqui.kopiabrowser" AND (eventMessage BEGINSWITH "workingSet." OR eventMessage BEGINSWITH "FEED " OR eventMessage BEGINSWITH "FAULT exitAfterFeedReply")`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	last := flag.String("last", "", "window for log show, e.g. 1d, 3h")
	start := flag.String("start", "", "log show --start")
	end := flag.String("end", "", "log show --end")
	ndjson := flag.String("ndjson", "", "read saved `log show --style ndjson` output instead of running it")
	asJSON := flag.Bool("json", false, "print JSON")

	var gologs multi

	flag.Var(&gologs, "golog", "a Go log file (extension-stderr.log, writer-stderr.log); repeatable")
	flag.Parse()

	var in io.Reader

	if *ndjson != "" {
		f, err := os.Open(*ndjson)
		if err != nil {
			fmt.Fprintln(os.Stderr, "feedloss:", err)
			os.Exit(2)
		}
		defer f.Close()

		in = f
	} else {
		args := []string{"show", "--style", "ndjson", "--info", "--predicate", predicate}

		switch {
		case *start != "":
			args = append(args, "--start", *start)
			if *end != "" {
				args = append(args, "--end", *end)
			}
		case *last != "":
			args = append(args, "--last", *last)
		default:
			fmt.Fprintln(os.Stderr, "feedloss: give -last, -start or -ndjson")
			os.Exit(2)
		}

		out, err := exec.Command("/usr/bin/log", args...).Output()
		if err != nil {
			fmt.Fprintln(os.Stderr, "feedloss: log show:", err)
			os.Exit(2)
		}

		in = strings.NewReader(string(out))
	}

	rep, err := countUnified(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "feedloss:", err)
		os.Exit(2)
	}

	gos := map[string]GoReport{}

	for _, p := range gologs {
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "feedloss:", err)
			os.Exit(2)
		}

		g, err := countGoLog(f)
		f.Close()

		if err != nil {
			fmt.Fprintln(os.Stderr, "feedloss:", p, err)
			os.Exit(2)
		}

		gos[p] = g
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]any{"unified": rep, "golog": gos}) //nolint:errcheck
	} else {
		printReport(os.Stdout, rep, gos)
	}

	if rep.W2Hits > 0 || rep.W3Hits > 0 {
		os.Exit(1)
	}
}
