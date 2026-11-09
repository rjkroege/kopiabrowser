package main

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
)

// installFixture gunzips fpdb's synthetic backlog database (one row in
// every bucket, see fpdb/testdata/README.md) to dbPath.
func installFixture(t *testing.T, dbPath string) {
	t.Helper()

	in, err := os.Open("../../fpdb/testdata/backlog.db.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()

	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := os.Create(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}

	out.Close()
}

// fakeDomain sets up, under a temp $HOME, a mounted domain (a CloudStorage
// folder) and its fileproviderd instance directory, both carrying the
// domain xattr, with the fixture database in it. So the test never sees
// this machine's real FileProvider state.
func fakeDomain(t *testing.T, home, name, id, instance string) string {
	t.Helper()

	mount := filepath.Join(home, "Library", "CloudStorage", "KopiaBrowser-"+name)
	inst := filepath.Join(home, "Library", "Application Support", "FileProvider", instance)
	db := filepath.Join(inst, "database", "db")

	installFixture(t, db)

	if err := os.MkdirAll(mount, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{mount, inst} {
		if err := unix.Setxattr(p, fpdb.DomainXattr, []byte(fpdb.XattrValue(id)), 0); err != nil {
			t.Fatal(err)
		}
	}

	return db
}

func withFakeHome(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)

	return home
}

var wantFixture = map[string]int{
	bucketWaitingOnParent: 1,
	bucketScheduled:       1,
	bucketDeleting:        1,
	bucketLocalOther:      1,
	bucketToDisk:          1,
	bucketUnclassified:    1,
	bucketNotCommitted:    1,
	bucketRetrying:        1,
}

func TestSampleLocatesDomainsByXattr(t *testing.T) {
	home := withFakeHome(t)
	dbA := fakeDomain(t, home, "alpha", "AAAAAAAA-0000-0000-0000-000000000001", "INST-A")
	fakeDomain(t, home, "beta", "BBBBBBBB-0000-0000-0000-000000000002", "INST-B")

	// A stranger's instance directory, newer and valid, must be ignored.
	installFixture(t, filepath.Join(home, "Library", "Application Support", "FileProvider", "INST-X", "database", "db"))

	s, src, err := sampleReconciliation(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	if !src.OK || src.Explicit || len(src.Domains) != 2 {
		t.Errorf("source = %+v", src)
	}

	for k, v := range wantFixture {
		if s.Buckets[k] != 2*v {
			t.Errorf("all domains: %s = %d, want %d", k, s.Buckets[k], 2*v)
		}
	}

	s, src, err = sampleReconciliation(context.Background(), "", "alpha")
	if err != nil {
		t.Fatal(err)
	}

	if len(src.Paths) != 1 || src.Paths[0] != dbA {
		t.Errorf("-domain alpha: source = %+v", src)
	}

	for k, v := range wantFixture {
		if s.Buckets[k] != v {
			t.Errorf("alpha: %s = %d, want %d", k, s.Buckets[k], v)
		}
	}

	// Nothing inside the instance directories was created: no -shm.
	if _, err := os.Stat(dbA + "-shm"); err == nil {
		t.Error("sampling wrote a -shm next to the source database")
	}
}

func TestSampleExplicitDB(t *testing.T) {
	withFakeHome(t)

	p := filepath.Join(t.TempDir(), "db")
	installFixture(t, p)

	s, src, err := sampleReconciliation(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}

	if !src.OK || !src.Explicit || s.Buckets[bucketToDisk] != 1 {
		t.Errorf("explicit: %+v %+v", src, s)
	}
}

func TestSampleErrors(t *testing.T) {
	home := withFakeHome(t)

	if err := os.MkdirAll(filepath.Join(home, "Library", "CloudStorage"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, src, err := sampleReconciliation(context.Background(), "", "")
	if err == nil || src.OK || !strings.Contains(src.Error, "no KopiaBrowser domain") {
		t.Errorf("no domains: %v %+v", err, src)
	}

	// Mounted, but no instance directory carries its id.
	mount := filepath.Join(home, "Library", "CloudStorage", "KopiaBrowser-gone")
	if err := os.MkdirAll(mount, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := unix.Setxattr(mount, fpdb.DomainXattr, []byte(fpdb.XattrValue("CCCCCCCC-0000-0000-0000-000000000003")), 0); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(home, "Library", "Application Support", "FileProvider"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, src, err = sampleReconciliation(context.Background(), "", "gone")
	if err == nil || src.OK || !strings.Contains(src.Error, "not connected") {
		t.Errorf("unconnected domain: %v %+v", err, src)
	}
}

func TestStoreReconciliationSourceRoundTrip(t *testing.T) {
	st := NewStore(10)
	src := ReconciliationSource{Domains: []string{"a"}, Paths: []string{"/p"}, OK: true}
	st.SetReconciliationSource(src)

	got := st.Summary().ReconciliationSource
	if !got.OK || got.Paths[0] != "/p" || got.Domains[0] != "a" {
		t.Errorf("summary source = %+v", got)
	}
}
