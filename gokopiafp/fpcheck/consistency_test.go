package fpcheck

import (
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// TestPackageDescendantsSkipped (prompts/151 dry run): a package's
// contents are in the store and, once materialized, on disk, but
// fileproviderd never has rows for them. They are not store-not-fp or
// walk-not-fs findings.
func TestPackageDescendantsSkipped(t *testing.T) {
	recs := map[string]store.Record{
		"root": {ID: "root", Type: "d"},
		"p":    {ID: "p", ParentID: "root", Name: "P.nib", Type: "d", PackageType: "com.apple.interfacebuilder.document"},
		"c":    {ID: "c", ParentID: "p", Name: "classes.nib", Type: "f"},
		"lost": {ID: "lost", ParentID: "root", Name: "lost.txt", Type: "f"},
	}
	tables := &fpdb.Tables{
		FP: []fpdb.FPItem{{ID: fpdb.RootID}, {ID: "p", ParentID: fpdb.RootID, Filename: "P.nib"}},
		FS: []fpdb.FSItem{{ID: 0, FileID: 1}, {ID: 1, ParentID: 0, Filename: "P.nib", FileID: 2}},
	}
	walk := []fswalk.Entry{
		{Rel: ".", Ino: 1, Kind: 'd'},
		{Rel: "P.nib", Ino: 2, Kind: 'd'},
		{Rel: "P.nib/classes.nib", Ino: 3, Kind: 'f'},
		{Rel: "stray", Ino: 4, Kind: 'f'},
	}

	byName := map[string]Check{}
	for _, c := range Consistency(Inputs{Records: recs, Tables: tables, Walk: walk}) {
		byName[c.Name] = c
	}

	if c := byName[CkStoreNotFP]; c.Count != 1 || c.Examples[0] != "lost.txt (lost)" {
		t.Errorf("store-not-fp = %+v", c)
	}

	if c := byName[CkWalkNotFS]; c.Count != 1 || c.Examples[0] != "stray" {
		t.Errorf("walk-not-fs = %+v", c)
	}
}

// TestDirVersionInfoOnlyExceptPackages (prompts/164 decision 12, 157): a
// plain directory's stale version is dir-version, information only; a
// package is fetched, so its stale version is a real content-version
// finding.
func TestDirVersionInfoOnlyExceptPackages(t *testing.T) {
	recs := map[string]store.Record{
		"root": {ID: "root", Type: "d"},
		"d":    {ID: "d", ParentID: "root", Name: "dir", Type: "d"},
		"p": {ID: "p", ParentID: "root", Name: "P.nib", Type: "d", Generation: 2,
			PackageType: "com.apple.interfacebuilder.document"},
	}
	tables := &fpdb.Tables{
		FP: []fpdb.FPItem{
			{ID: fpdb.RootID},
			{ID: "d", ParentID: fpdb.RootID, Filename: "dir", ContentVersion: "kold"},
			{ID: "p", ParentID: fpdb.RootID, Filename: "P.nib", ContentVersion: "pkg:1"},
		},
	}

	byName := map[string]Check{}
	for _, c := range Consistency(Inputs{Records: recs, Tables: tables}) {
		byName[c.Name] = c
	}

	dv := byName[CkDirVersion]
	if !dv.Info || !strings.Contains(strings.Join(dv.Examples, "\n"), "dir: ") {
		t.Errorf("dir-version = %+v, want the plain directory, as info", dv)
	}

	for _, e := range dv.Examples {
		if strings.HasPrefix(e, "P.nib") {
			t.Errorf("dir-version lists the package: %+v", dv)
		}
	}

	c := byName[CkContent]
	if c.Info || c.Count != 1 || !strings.HasPrefix(c.Examples[0], "P.nib: ") || !strings.Contains(c.Examples[0], `"pkg:2"`) {
		t.Errorf("content-version = %+v, want the package's stale pkg:1 as a real finding", c)
	}
}

func TestStructuralDiff(t *testing.T) {
	mt := time.Unix(1794231416, 813428297)
	it := session.Item{Name: "a|b.txt", Size: 86, ModTime: mt, Mode: 420}

	if d := StructuralDiff("a|b.txt|86|1794231416.813|420|", it); d != "" {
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
		if StructuralDiff(rec, it) == "" {
			t.Errorf("%q: no difference found", rec)
		}
	}
}

func TestParseStructural(t *testing.T) {
	v, err := ParseStructural("a|b.txt|86|1794231416.813|420|abc")
	if err != nil {
		t.Fatal(err)
	}

	if v.Name != "a|b.txt" || v.Size != 86 || v.Mtime != 1794231416.813 || v.Mode != 420 || v.Digest != "abc" {
		t.Errorf("parsed %+v", v)
	}

	for _, bad := range []string{"short|1", "n|x|1|2|", "n|1|x|2|", "n|1|2|x|"} {
		if _, err := ParseStructural(bad); err == nil {
			t.Errorf("%q parsed", bad)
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
