package fpdb

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Fixture gunzips testdata/<name>.db.gz into a temp directory and returns
// the path of the db file.
func Fixture(t testing.TB, name string) string {
	t.Helper()

	in, err := os.Open(filepath.Join("testdata", name+".db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()

	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "db")

	out, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}

	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	return p
}

func cloneFixture(t *testing.T, name string) *DB {
	t.Helper()

	d, err := Clone(context.Background(), Fixture(t, name), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { d.Close() })

	return d
}

func TestLocateIn(t *testing.T) {
	fp := t.TempDir()

	mk := func(name, value string) {
		p := filepath.Join(fp, name)
		if err := os.MkdirAll(filepath.Join(p, "database"), 0o755); err != nil {
			t.Fatal(err)
		}

		if value != "" {
			if err := unix.Setxattr(p, DomainXattr, []byte(value), 0); err != nil {
				t.Fatal(err)
			}
		}
	}

	mk("A", XattrValue("dom-1"))
	mk("B", XattrValue("dom-2"))
	mk("C", "com.apple.CloudDocs.iCloudDriveFileProvider/x")
	mk("D", "")
	mk("E", XattrValue("dom-3"))
	mk("F", XattrValue("dom-3"))

	got, err := LocateIn(fp, "dom-2")
	if err != nil || got != filepath.Join(fp, "B", "database", "db") {
		t.Errorf("dom-2: got %q, %v", got, err)
	}

	if _, err := LocateIn(fp, "dom-9"); !errors.Is(err, ErrNotConnected) {
		t.Errorf("dom-9: want ErrNotConnected, got %v", err)
	}

	_, err = LocateIn(fp, "dom-3")
	if err == nil || !strings.Contains(err.Error(), "refusing to guess") ||
		!strings.Contains(err.Error(), filepath.Join(fp, "E")) || !strings.Contains(err.Error(), filepath.Join(fp, "F")) {
		t.Errorf("dom-3: want an error naming E and F, got %v", err)
	}
}

// TestCloneReadsWAL: a database whose rows exist only in its WAL must clone
// with them (on the host, db is 4 KB and everything is in db-wal), and the
// source directory must not gain a -shm.
func TestCloneReadsWAL(t *testing.T) {
	src := t.TempDir()
	db := filepath.Join(src, "db")

	// A writer that keeps its connection open, so the WAL isn't
	// checkpointed into db, while we clone.
	script := "PRAGMA journal_mode=WAL;\nPRAGMA wal_autocheckpoint=0;\nCREATE TABLE t(x);\n" +
		"INSERT INTO t VALUES (1),(2),(3);\n.shell cp -c " + db + "-wal " + db + ".wal.keep\n.shell cp -c " + db + " " + db + ".keep\n"

	if out, err := runSQLite(db, script); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	// Rebuild a source directory holding only db + db-wal (as fileproviderd's
	// would, minus its -shm).
	src2 := t.TempDir()
	for from, to := range map[string]string{db + ".keep": "db", db + ".wal.keep": "db-wal"} {
		if err := os.Rename(from, filepath.Join(src2, to)); err != nil {
			t.Fatal(err)
		}
	}

	fi, err := os.Stat(filepath.Join(src2, "db-wal"))
	if err != nil || fi.Size() == 0 {
		t.Fatalf("want a non-empty WAL: %v %v", fi, err)
	}

	d, err := Clone(context.Background(), filepath.Join(src2, "db"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var rows []struct{ N int }
	if err := d.Query(context.Background(), "SELECT count(*) AS n FROM t", &rows); err != nil {
		t.Fatal(err)
	}

	if len(rows) != 1 || rows[0].N != 3 {
		t.Errorf("clone rows = %+v, want 3", rows)
	}

	if _, err := os.Stat(filepath.Join(src2, "db-shm")); err == nil {
		t.Error("the source directory gained a db-shm")
	}

	dir := filepath.Dir(d.Path)
	d.Close()

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("Close left %s: %v", dir, err)
	}
}

// runSQLite feeds script to sqlite3 on stdin (dot-commands allowed).
func runSQLite(db, script string) ([]byte, error) {
	cmd := exec.Command(SQLite, db)
	cmd.Stdin = strings.NewReader(script)

	return cmd.CombinedOutput()
}

func TestCloneRefusesGarbage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db")
	if err := os.WriteFile(p, []byte(strings.Repeat("not a database", 400)), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Clone(context.Background(), p, t.TempDir()); err == nil {
		t.Error("cloned garbage without an error")
	}
}

func TestRevision(t *testing.T) {
	d := cloneFixture(t, "e14a-2")
	ctx := context.Background()

	if w, err := d.CheckRevision(ctx, false); err != nil || w != "" {
		t.Fatalf("known revision: %q, %v", w, err)
	}

	p := Fixture(t, "e14a-2")
	if out, err := runSQLite(p, "UPDATE history SET db_revision = 1"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	d2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d2.CheckRevision(ctx, false); err == nil || !strings.Contains(err.Error(), "-force") {
		t.Errorf("unknown revision without -force: %v", err)
	}

	if w, err := d2.CheckRevision(ctx, true); err != nil || !strings.HasPrefix(w, "warning:") {
		t.Errorf("unknown revision with -force: %q, %v", w, err)
	}
}

func TestBacklogBuckets(t *testing.T) {
	b, err := cloneFixture(t, "backlog").Backlog(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	want := Backlog{
		Rows: 9, AtRest: 2,
		LocalToExtension: Local{Total: 4, WaitingOnParent: 1, Scheduled: 1, Deleting: 1, Rest: 1},
		ExtensionToDisk:  1, Other: 1, NotCommitted: 1, Parked: 1, Held: 1,
		FPItemJobs: 2, TombstonesFS: 1, TombstonesFP: 1,
	}

	got := *b
	got.Retrying, got.AnchorExpired, got.Taken = nil, nil, want.Taken

	if got.Rows != want.Rows || got.AtRest != want.AtRest || got.LocalToExtension != want.LocalToExtension ||
		got.ExtensionToDisk != want.ExtensionToDisk || got.Other != want.Other || got.NotCommitted != want.NotCommitted ||
		got.Parked != want.Parked || got.Held != want.Held || got.FPItemJobs != want.FPItemJobs ||
		got.TombstonesFS != want.TombstonesFS || got.TombstonesFP != want.TombstonesFP || got.Jobs != 0 || got.FSItemJobs != 0 {
		t.Errorf("backlog\n got %+v\nwant %+v", got, want)
	}

	if sum := b.AtRest + b.Parked + b.Pending(); sum != b.Rows {
		t.Errorf("buckets overlap or miss rows: at rest %d + parked %d + pending %d != %d", b.AtRest, b.Parked, b.Pending(), b.Rows)
	}

	if len(b.Retrying) != 1 || b.Retrying[0].ItemID != "i9" || b.Retrying[0].RetryCount != 2 ||
		b.Retrying[0].Error != "NSFileProviderErrorDomain -1004" {
		t.Errorf("retrying = %+v", b.Retrying)
	}

	if len(b.AnchorExpired) != 2 {
		t.Errorf("anchor expired = %+v", b.AnchorExpired)
	}
}

// TestBacklogCaptures checks the headline against what 080 read by hand
// from the same captures.
func TestBacklogCaptures(t *testing.T) {
	ctx := context.Background()

	b, err := cloneFixture(t, "e14a-2").Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// At rest: the stale version is invisible to the tables. E14(a) ran
	// after (d) and (e), whose throttle and job rows were still there.
	if b.Rows != 12 || b.AtRest != 12 || b.Pending() != 0 || b.NotCommitted != 0 || len(b.Retrying) != 1 || len(b.AnchorExpired) != 2 {
		t.Errorf("e14a-2: %+v", b)
	}

	b, err = cloneFixture(t, "e14e").Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(b.AnchorExpired) != 2 || b.AnchorExpired[0].ItemID != RootID || b.AnchorExpired[1].ItemID != TrashID ||
		b.AnchorExpired[0].Conditions != 2097152 || b.AnchorExpired[0].Reason != 32768 {
		t.Errorf("e14e anchor expiry = %+v", b.AnchorExpired)
	}

	if len(b.Retrying) != 1 || b.Retrying[0].Side != "fp" || b.Retrying[0].JobType != 26 || b.Retrying[0].DomainWideError != 4 {
		t.Errorf("e14e retrying = %+v", b.Retrying)
	}

	b, err = cloneFixture(t, "e11-b").Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if b.Parked != 3 || b.Pending() != 0 || b.TombstonesFP != 65 || b.TombstonesFS != 1 {
		t.Errorf("e11-b (3 parked, 65 FP tombstones): %+v", b)
	}
}

func TestLoadTables(t *testing.T) {
	tb, err := cloneFixture(t, "e14a-2").LoadTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(tb.FP) != 12 || len(tb.FS) != 12 || len(tb.Recon) != 12 {
		t.Errorf("rows FP %d FS %d recon %d, want 12 each", len(tb.FP), len(tb.FS), len(tb.Recon))
	}

	if tb.Census != (Census{Dataless: 7, Evictable: 1}) {
		t.Errorf("census = %+v", tb.Census)
	}

	for _, fp := range tb.FP {
		if fp.ID == "i5" && (fp.ContentVersion != "fault-stale" || fp.Size != 67) {
			t.Errorf("i5 = %+v", fp)
		}
	}

	for _, fs := range tb.FS {
		if fs.Filename == ".Trash" && fs.ID != -9223372036854775808 {
			t.Errorf(".Trash id = %d", fs.ID)
		}
	}
}
