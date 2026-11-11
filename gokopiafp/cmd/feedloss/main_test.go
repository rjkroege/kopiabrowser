package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// testdata/unified.ndjson holds the lines Enumerator.swift's FeedLog writes
// (EnumeratorTests.testFeedLogLineFormats pins the same strings), for three
// Provider processes: pid 100 dies by the exitAfterFeedReply fault before
// finishing anchor 4; pid 101 reports the crash loss and two gaps; pid 102
// leaves anchor 11 unfinished but keeps logging.
func TestCountUnifiedLog(t *testing.T) {
	f, err := os.Open("testdata/unified.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := countUnified(f)
	if err != nil {
		t.Fatal(err)
	}

	want := Report{
		First: "2026-11-10 10:00:00.000000-0800", Last: "2026-11-10 10:09:00.000000-0800",
		Providers: 3, Replies: 6, Finished: 4, ReplyIDs: 10,
		Rebases: 1, RebaseMarked: 5, RebaseIDs: 5,
		W2Hits: 2, W2LostIDs: 5,
		W3Hits: 2, W3LostIDs: 3,
		CrashLosses: 1, CrashLostIDs: 2,
		GapsAhead: 1, Failed: 1, Faults: 1, Legacy: 1,
		Unfinished: []Unfinished{
			{PID: 100, Anchor: "4", Time: "2026-11-10 10:01:02.000000-0800", ProcessContinued: false},
			{PID: 102, Anchor: "11", Time: "2026-11-10 10:07:00.000000-0800", ProcessContinued: true},
		},
	}

	if !reflect.DeepEqual(r, want) {
		t.Fatalf("report\n got %+v\nwant %+v", r, want)
	}
}

func TestCountGoLog(t *testing.T) {
	f, err := os.Open("testdata/writer-stderr.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	g, err := countGoLog(f)
	if err != nil {
		t.Fatal(err)
	}

	want := GoReport{Replies: 4, Rebases: 1, Gaps: 1, GapsW3: 1, CrashLosses: 1, CrashLossesW3: 1, ColdStartsNotGraceful: 1}
	if g != want {
		t.Fatalf("go log report %+v, want %+v", g, want)
	}
}

func TestPrintNamesHitsAndRates(t *testing.T) {
	r := Report{Replies: 200, Rebases: 10, W2Hits: 1, W2LostIDs: 3, W3Hits: 1, W3LostIDs: 2}

	var b strings.Builder
	printReport(&b, r, nil)

	for _, want := range []string{"W2 hits: 1 (3 IDs) of 200 non-empty replies (0.50%)", "W3 hits: 1 (2 IDs) of 10 rebases (10.00%)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}
}
