package main

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
)

const testdata = "../../fpdb/testdata"

// capture rebuilds a prompts/080 capture directory (fpd/db, store.ndjson,
// fs.txt) from the fpdb fixtures.
func capture(t *testing.T, label string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "fpd"), 0o755); err != nil {
		t.Fatal(err)
	}

	in, err := os.Open(filepath.Join(testdata, label+".db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()

	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}

	out, err := os.Create(filepath.Join(dir, "fpd", "db"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}

	out.Close()

	for _, f := range []string{"store.ndjson", "fs.txt"} {
		b, err := os.ReadFile(filepath.Join(testdata, label+"."+f))
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func check(t *testing.T, r *Report, name string) Check {
	t.Helper()

	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}

	t.Fatalf("no check %s", name)

	return Check{}
}

// TestStaleVersion is 080 E14(a): fileproviderd kept a content version for
// README.txt that the store no longer has, and the old bytes on disk. No
// table shows it; the four-way report must.
func TestStaleVersion(t *testing.T) {
	r, err := run(context.Background(), options{capture: capture(t, "e14a-2"), tmp: t.TempDir()}, "")
	if err != nil {
		t.Fatal(err)
	}

	if r.Backlog.Pending() != 0 {
		t.Errorf("backlog %d, want 0 (the stale version is invisible to the tables)", r.Backlog.Pending())
	}

	if c := check(t, r, ckDiskSize); c.Count != 1 || c.Examples[0] != "README.txt: disk 67, store 86" {
		t.Errorf("disk-size = %+v", c)
	}

	if c := check(t, r, ckContent); c.Count != 1 || !strings.HasPrefix(c.Examples[0], `README.txt: content fileproviderd "fault-stale"`) {
		t.Errorf("content-version = %+v", c)
	}

	if c := check(t, r, ckDirVersion); c.Count != 1 || !c.Info || !strings.HasPrefix(c.Examples[0], ".: ") {
		t.Errorf("dir-version (root after a commit) = %+v", c)
	}

	for _, n := range []string{ckStoreNotFP, ckFPNotStore, ckStructural, ckDataless, ckWalkNotFS, ckFSNotWalk} {
		if c := check(t, r, n); c.Count != 0 {
			t.Errorf("%s = %+v", n, c)
		}
	}

	if c := check(t, r, ckOwnerMode); c.Skipped == "" {
		t.Errorf("owner-mode should be skipped for a capture: %+v", c)
	}

	if r.Census == nil || !r.Census.OK() || r.Census.DBDataless != 7 || r.Census.WalkMaterialized != 1 {
		t.Errorf("census = %+v", r.Census)
	}

	if r.consistent() {
		t.Error("report says consistent")
	}

	if r.StoreDirty != 0 || r.StoreLive != 11 {
		t.Errorf("store live %d dirty %d", r.StoreLive, r.StoreDirty)
	}
}

// TestParkedAndTombstones is 080 E11: parked FP-only rows, store tombstones
// (62 of them, not live), FP tombstones.
func TestParkedAndTombstones(t *testing.T) {
	r, err := run(context.Background(), options{capture: capture(t, "e11-b"), tmp: t.TempDir()}, "")
	if err != nil {
		t.Fatal(err)
	}

	if r.Backlog.Parked != 3 || r.Backlog.TombstonesFP != 65 {
		t.Errorf("backlog = %+v", r.Backlog)
	}

	if !r.consistent() {
		for _, c := range r.Checks {
			if c.Count > 0 && !c.Info {
				t.Errorf("%s = %+v", c.Name, c)
			}
		}
	}
}

func TestHeadlineOnly(t *testing.T) {
	r, err := run(context.Background(), options{capture: capture(t, "e14a-2"), headline: true, tmp: t.TempDir()}, "")
	if err != nil {
		t.Fatal(err)
	}

	if r.Checks != nil || r.Census != nil || r.StoreDirty != -1 {
		t.Errorf("-headline read more than the database: %+v", r)
	}
}

// TestMissingInputs: no store, no walk: the checks that need them are
// skipped, not reported clean.
func TestMissingInputs(t *testing.T) {
	r, err := run(context.Background(), options{capture: capture(t, "e14a-2"), noStore: true, noWalk: true, tmp: t.TempDir()}, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range r.Checks {
		if c.Skipped == "" {
			t.Errorf("%s ran without its inputs: %+v", c.Name, c)
		}
	}
}

func TestOwnerModeAndDataless(t *testing.T) {
	ctx := context.Background()

	d, err := fpdb.Clone(ctx, filepath.Join(capture(t, "e14a-2"), "fpd", "db"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	tables, err := d.LoadTables(ctx)
	if err != nil {
		t.Fatal(err)
	}

	recs, err := readNDJSON(filepath.Join(testdata, "e14a-2.store.ndjson"))
	if err != nil {
		t.Fatal(err)
	}

	text, err := os.ReadFile(filepath.Join(testdata, "e14a-2.fs.txt"))
	if err != nil {
		t.Fatal(err)
	}

	walk, _, err := fswalk.Parse(string(text))
	if err != nil {
		t.Fatal(err)
	}

	for i := range walk {
		walk[i].Mode = 0o644
		if walk[i].Kind == 'd' {
			walk[i].Mode = 0o755
		}

		switch walk[i].Rel {
		case "docs/report-final.pdf":
			walk[i].Mode = 0o400 // owner bits differ from the store's 0644
		case "empty.txt":
			walk[i].Mode = 0o600 // group/other differ: doesn't sync, not reported
		case "code":
			walk[i].Dataless = false // FS_snapshot says dataless
		}
	}

	checks := Consistency(Inputs{Records: recs, Tables: tables, Walk: walk, WalkModes: true})

	byName := map[string]Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}

	if c := byName[ckOwnerMode]; c.Count != 1 || !strings.HasPrefix(c.Examples[0], "docs/report-final.pdf:") {
		t.Errorf("owner-mode = %+v", c)
	}

	if c := byName[ckDataless]; c.Count != 1 || !strings.HasPrefix(c.Examples[0], "code:") {
		t.Errorf("dataless = %+v", c)
	}
}

func TestStructuralDiff(t *testing.T) {
	mt := time.Unix(1794231416, 813428297)
	it := session.Item{Name: "a|b.txt", Size: 86, ModTime: mt, Mode: 420}

	if d := structuralDiff("a|b.txt|86|1794231416.813|420|", it); d != "" {
		t.Errorf("equal versions differ: %s", d)
	}

	it.Xattrs = map[string][]byte{"com.apple.metadata:kMDItemWhereFroms": []byte("x")}

	for _, rec := range []string{
		"a|b.txt|87|1794231416.813|420|",
		"a|b.txt|86|1794231417.813|420|",
		"a|b.txt|86|1794231416.813|384|" + XattrsDigest(it.Xattrs),
		"a|b.txt|86|1794231416.813|420|",
		"short|1",
	} {
		if structuralDiff(rec, it) == "" {
			t.Errorf("%q: no difference found", rec)
		}
	}
}

// TestXattrsDigest pins Item.swift's xattrsDigest: SHA-256 of
// "a\0" "1\0" "b\0" "2\0" (names sorted), first 8 bytes.
func TestXattrsDigest(t *testing.T) {
	if d := XattrsDigest(nil); d != "" {
		t.Errorf("no xattrs: %q", d)
	}

	got := XattrsDigest(map[string][]byte{"b": []byte("2"), "a": []byte("1")})
	if got != "37664b19301f4651" /* printf 'a\0001\000b\0002\000' | shasum -a 256 */ {
		t.Errorf("digest = %s", got)
	}
}
