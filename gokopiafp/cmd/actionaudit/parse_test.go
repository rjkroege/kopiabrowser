package main

import (
	"strings"
	"testing"
)

const sampleLog = `2026/08/16 09:12:02 [session] item.create: id="i1" parent="root" name="added.txt" type="f"
2026/08/16 09:12:02 [snapshot] modified going into upload (trigger=manual): id="i1" type="f" parent="root" name="added.txt" dirty=true tombstone=false
2026/08/16 09:12:02 stats store {"op":"drain","batch":1}
2026/08/16 09:12:02 stats snapshot {"trigger":"manual","manifest":"46f3fabe4fc96d1b6401757cf35546db","duration_ms":31,"files_reused":5,"files_hashed":1,"clean_opens":0,"skipped":0,"expired":0}
2026/08/16 09:12:03 [snapshot] modified going into upload (trigger=debounce): id="i2" type="f" parent="root" name="README.txt" dirty=true tombstone=false
2026/08/16 09:12:03 [snapshot] modified going into upload (trigger=debounce): id="i3" type="f" parent="root" name="ghost.txt" dirty=true tombstone=true
2026/08/16 09:12:03 [snapshot] commit skip (not found among siblings): id="i3" type="f" parent="root" name="ghost.txt"
2026/08/16 09:12:03 stats snapshot {"trigger":"debounce","manifest":"62a1ce09256fd69c69b1c88814a55060","duration_ms":27,"files_reused":4,"files_hashed":1,"clean_opens":0,"skipped":1,"expired":0}
2026/08/16 09:12:04 stats snapshot {"trigger":"manual","duration_ms":5,"files_reused":0,"files_hashed":0,"clean_opens":0,"skipped":0,"expired":0,"err":"upload failed: offline"}
2026/08/16 09:12:05 stats poll {"count":3,"added":1,"removed":0,"ms":0,"time":"2026-08-16T09:12:05Z","base":"m1","latest":"m2"}
2026/08/16 09:12:06 stats rebase {"prevManifest":"m1","manifest":"m2","updated":1,"added":2,"removed":0,"conflicts":0}
2026/08/16 09:12:07 stats rebase {"manifest":"m3","updated":0,"added":0,"removed":0,"conflicts":0}
`

func TestParseLogUploadBatches(t *testing.T) {
	pl, err := parseLog(strings.NewReader(sampleLog))
	if err != nil {
		t.Fatalf("parseLog: %v", err)
	}

	if len(pl.Batches) != 2 {
		t.Fatalf("Batches = %+v; want 2 (the failed upload has no manifest and is skipped)", pl.Batches)
	}

	manual := pl.Batches[0]
	if manual.Trigger != "manual" || manual.Manifest != "46f3fabe4fc96d1b6401757cf35546db" {
		t.Errorf("manual batch = %+v; want trigger=manual manifest=46f3fabe4fc96d1b6401757cf35546db", manual)
	}

	if len(manual.expected()) != 1 || manual.expected()[0].ID != "i1" {
		t.Errorf("manual batch expected() = %+v; want exactly [i1]", manual.expected())
	}

	debounce := pl.Batches[1]
	if debounce.Trigger != "debounce" || debounce.Manifest != "62a1ce09256fd69c69b1c88814a55060" {
		t.Errorf("debounce batch = %+v; want trigger=debounce manifest=62a1ce09256fd69c69b1c88814a55060", debounce)
	}

	if len(debounce.Modified) != 2 {
		t.Fatalf("debounce.Modified = %+v; want 2 records logged", debounce.Modified)
	}

	exp := debounce.expected()
	if len(exp) != 1 || exp[0].ID != "i2" {
		t.Errorf("debounce batch expected() = %+v; want exactly [i2] — i3 was logged as a commit skip", exp)
	}
}

func TestParseLogRebasesRequirePrevAndDistinctManifest(t *testing.T) {
	pl, err := parseLog(strings.NewReader(sampleLog))
	if err != nil {
		t.Fatalf("parseLog: %v", err)
	}

	// The second rebase line (manifest=m3, no prevManifest) is a pre-upgrade
	// or no-op-shaped event and must be dropped, not treated as a real
	// transition.
	if len(pl.Rebases) != 1 {
		t.Fatalf("Rebases = %+v; want exactly 1", pl.Rebases)
	}

	rb := pl.Rebases[0]
	if rb.PrevManifest != "m1" || rb.Manifest != "m2" || rb.Updated != 1 || rb.Added != 2 {
		t.Errorf("rebase = %+v; want prevManifest=m1 manifest=m2 updated=1 added=2", rb)
	}
}

func TestParseLogPolls(t *testing.T) {
	pl, err := parseLog(strings.NewReader(sampleLog))
	if err != nil {
		t.Fatalf("parseLog: %v", err)
	}

	if len(pl.Polls) != 1 || pl.Polls[0].Base != "m1" || pl.Polls[0].Latest != "m2" {
		t.Errorf("Polls = %+v; want exactly one {base:m1 latest:m2}", pl.Polls)
	}
}
