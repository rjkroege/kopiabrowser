package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpcheck"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// tagsHex is plutil's binary1 of the array ["Red\n6", "fp120é"].
const tagsHex = "62706c6973743030a20102555265640a36660066007000310032003000e9080b11000000000000010100000000000000030000000000000000000000000000001e"

func TestTagNames(t *testing.T) {
	b, _ := hex.DecodeString(tagsHex)

	if got := tagValue(b); got != "Red,fp120é" {
		t.Errorf("tagValue = %q", got)
	}

	if tagValue(nil) != "none" {
		t.Error("no tags")
	}

	if !strings.HasPrefix(tagValue([]byte("garbage")), "unreadable") {
		t.Error("garbage decoded")
	}
}

func TestParseKopiaLS(t *testing.T) {
	in := `Found too many index blobs (1441), this may result in degraded performance.

-rw-r--r--           67 2026-11-06 20:01:20 UTC fab2a95edcbdc2cad6f2b54785d2305f   README.txt
Lrwxr-xr-x           10 2026-11-06 20:01:20 UTC 6ac0a8fd0bb214cbf61392f50612e9b8   link to readme
drwx------      5243470 2026-11-06 20:01:23 UTC k0f26191b4d8614dc3a84ecfdd76f8fd3  code/
-rwx------      5242880 2026-11-06 20:01:21 UTC Ix42e4d2f8da3bbe1ec78892dffdd76e0f code/build/artifact.bin
`

	got, err := parseKopiaLS(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 4 {
		t.Fatalf("%d entries: %+v", len(got), got)
	}

	if g := got[1]; g.Path != "link to readme" || g.Kind != 'L' || g.Size != 10 {
		t.Errorf("symlink %+v", g)
	}

	if g := got[2]; g.Path != "code" || g.Kind != 'd' || g.Mode != 0o700 {
		t.Errorf("dir %+v", g)
	}

	if g := got[3]; g.Mode != 0o700 || g.Mtime != time.Date(2026, 11, 6, 20, 1, 21, 0, time.UTC) {
		t.Errorf("file %+v", g)
	}

	if _, err := parseKopiaLS(strings.NewReader("-rw-r--r--  1 2026-11-06 20:01:20 EST x a\n")); err == nil {
		t.Error("a non-UTC listing was accepted")
	}
}

func TestParseExpected(t *testing.T) {
	in := "# comment\n" + strings.Join(expectedColumns, "\t") + "\n" +
		"a.txt\tf\t6\t6\t-\t-\t-\tnone\t-\t-\tyes\t-\n" +
		"gone\tabsent\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\n" +
		"hl\tf\t-\t-\t-\t-\t-\t-\t-\t-\t-\texists=Q5 hard link (116);size=x\n"

	rows, err := parseExpected(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 3 || rows[0].Obs[fSize] != "6" || rows[0].Obs[fUploaded] != "yes" {
		t.Errorf("rows %+v", rows)
	}

	if rows[1].Obs[fExists] != "no" || len(rows[1].Obs) != 1 {
		t.Errorf("absent %+v", rows[1])
	}

	if rows[2].Limits[fExists] != "Q5 hard link (116)" || rows[2].Limits[fSize] != "x" {
		t.Errorf("limits %+v", rows[2].Limits)
	}

	for _, bad := range []string{
		"path\ttype\n",
		strings.Join(expectedColumns, "\t") + "\na\tq\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\n",
		strings.Join(expectedColumns, "\t") + "\na\tf\t-\t-\t-\t-\t-\t-\t-\t-\t-\tnope=1\n",
		strings.Join(expectedColumns, "\t") + "\na\tf\t-\n",
	} {
		if _, err := parseExpected(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// TestShippedTable: tools/fp120-expected.tsv parses once the script fills
// in the group.
func TestShippedTable(t *testing.T) {
	b, err := os.ReadFile("../../../tools/fp120-expected.tsv")
	if err != nil {
		t.Fatal(err)
	}

	rows, err := parseExpected(strings.NewReader(strings.ReplaceAll(string(b), "@GID@", "12")))
	if err != nil {
		t.Fatal(err)
	}

	byPath := map[string]ExpectedRow{}
	for _, r := range rows {
		byPath[r.Path] = r
	}

	if r := byPath["hl-link.txt"]; r.Limits[fExists] == "" {
		t.Error("the hard link control has no limit")
	}

	if r := byPath["doomeddir/y/z.txt"]; r.Obs[fExists] != "no" {
		t.Errorf("deleted row %+v", r)
	}

	if r := byPath["chgrp.txt"]; r.Obs[fGid] != "12" {
		t.Errorf("chgrp row %+v", r)
	}
}

// TestFlagsRegister: fpaudit's flags don't clash with ones an imported
// package put on flag.CommandLine (the dry run's -v panic).
func TestFlagsRegister(t *testing.T) {
	var o options

	registerFlags(flag.CommandLine, &o)
}

func TestOwnerFromFlags(t *testing.T) {
	for flags, want := range map[uint64]string{2 | 4 | 1: "7", 2 | 4: "6", 2: "4", 0: "0"} {
		if got := ownerFromFlags(flags); got != want {
			t.Errorf("%d: %s, want %s", flags, got, want)
		}
	}
}

// fixture is one consistent domain: the scenario directory T with a file,
// a nested directory and a symlink, all clean, and one file outside T.
type fixture struct {
	recs   map[string]store.Record
	tables *fpdb.Tables
	disk   []DiskEntry
	audit  *AuditReport
	kopia  []KopiaEntry
	links  map[string]string
}

var mt = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

func base(name, typ, mode string, size int64, obj string) []byte {
	return []byte(fmt.Sprintf(`{"name":%q,"type":%q,"mode":%q,"mtime":%q,"uid":501,"gid":20,"obj":%q,"size":%d}`,
		name, typ, mode, mt.Format(time.RFC3339Nano), obj, size))
}

func newFixture() *fixture {
	f := &fixture{
		recs: map[string]store.Record{
			"root": {ID: "root", Type: "d", Base: base("source", "d", "0755", 0, "k00000000000000000000000000000001")},
			"i1":   {ID: "i1", ParentID: "root", Name: "T", Type: "d", Base: base("T", "d", "0755", 0, "k00000000000000000000000000000002")},
			"i2":   {ID: "i2", ParentID: "i1", Name: "a.txt", Type: "f", Base: base("a.txt", "f", "0644", 6, "00000000000000000000000000000003")},
			"i3":   {ID: "i3", ParentID: "i1", Name: "sub", Type: "d", Base: base("sub", "d", "0755", 0, "k00000000000000000000000000000004")},
			"i4":   {ID: "i4", ParentID: "i1", Name: "link", Type: "s", SymlinkTarget: "a.txt", Base: base("link", "s", "0755", 5, "00000000000000000000000000000005")},
			"i9":   {ID: "i9", ParentID: "root", Name: "outside.txt", Type: "f", Base: base("outside.txt", "f", "0644", 1, "00000000000000000000000000000009")},
		},
	}

	sv := func(name string, size int64, mode int) string {
		return fmt.Sprintf("%s|%d|%d.000|%d|", name, size, mt.Unix(), mode)
	}

	f.tables = &fpdb.Tables{
		FP: []fpdb.FPItem{
			{ID: fpdb.RootID, Filename: "", ContentVersion: "k00000000000000000000000000000001", StructuralVersion: sv("source", 0, 0o755), Uploaded: 1},
			{ID: "i1", ParentID: fpdb.RootID, Filename: "T", ContentVersion: "k00000000000000000000000000000002", StructuralVersion: sv("T", 0, 0o755), Uploaded: 1},
			{ID: "i2", ParentID: "i1", Filename: "a.txt", ContentVersion: "00000000000000000000000000000003", StructuralVersion: sv("a.txt", 6, 0o644), Uploaded: 1},
			{ID: "i3", ParentID: "i1", Filename: "sub", ContentVersion: "k00000000000000000000000000000004", StructuralVersion: sv("sub", 0, 0o755), Uploaded: 1},
			{ID: "i4", ParentID: "i1", Filename: "link", ContentVersion: "00000000000000000000000000000005", StructuralVersion: sv("link", 5, 0o755), Uploaded: 1},
			{ID: "i9", ParentID: fpdb.RootID, Filename: "outside.txt", ContentVersion: "00000000000000000000000000000009", StructuralVersion: sv("outside.txt", 1, 0o644), Uploaded: 1},
		},
		FS: []fpdb.FSItem{
			{ID: 0, FileID: 100, Permissions: 0o755},
			{ID: 1, ParentID: 0, Filename: "T", FileID: 101, Permissions: 0o755},
			{ID: 2, ParentID: 1, Filename: "a.txt", FileID: 102, Permissions: 0o644},
			{ID: 3, ParentID: 1, Filename: "sub", FileID: 103, Dataless: 1, Permissions: 0o755},
			{ID: 4, ParentID: 1, Filename: "link", FileID: 104, Permissions: 0o755},
			{ID: 9, ParentID: 0, Filename: "outside.txt", FileID: 109, Permissions: 0o644},
		},
	}

	for i, fp := range []string{fpdb.RootID, "i1", "i2", "i3", "i4"} {
		fsID, fpID := int64(i), fp
		f.tables.Recon = append(f.tables.Recon, fpdb.Recon{FSID: &fsID, FPID: &fpID})
	}

	nine, i9 := int64(9), "i9"
	f.tables.Recon = append(f.tables.Recon, fpdb.Recon{FSID: &nine, FPID: &i9})

	f.disk = []DiskEntry{
		{Rel: "T", Kind: 'd', Mode: 0o755, Mtime: mt, Xattrs: map[string][]byte{}},
		{Rel: "T/a.txt", Kind: 'f', Size: 6, Mode: 0o644, Mtime: mt, Xattrs: map[string][]byte{"com.apple.provenance": {1}}},
		{Rel: "T/sub", Kind: 'd', Mode: 0o755, Mtime: mt, Dataless: true, Xattrs: map[string][]byte{}},
		{Rel: "T/link", Kind: 'l', Mode: 0o755, Mtime: mt, Link: "a.txt", Xattrs: map[string][]byte{}},
	}

	size6 := int64(6)
	link := "a.txt"
	date := float64(mt.Unix())
	yes := true

	f.audit = &AuditReport{
		Version: 1, RootID: "i1", RootPath: "T",
		Items: []AuditItem{
			{Path: ".", ID: "i1", Type: "d", ContentVersion: "k00000000000000000000000000000002", IsUploaded: true, FileSystemFlags: 7, ContentModificationDate: &date},
			{Path: "a.txt", ID: "i2", Type: "f", ContentVersion: "00000000000000000000000000000003", IsUploaded: true, FileSystemFlags: 6, DocumentSize: &size6, ContentModificationDate: &date},
			{Path: "link", ID: "i4", Type: "s", ContentVersion: "00000000000000000000000000000005", IsUploaded: true, SymlinkTargetPath: &link, ContentModificationDate: &date},
			{Path: "sub", ID: "i3", Type: "d", ContentVersion: "k00000000000000000000000000000004", IsUploaded: true, FileSystemFlags: 7, ContentModificationDate: &date},
		},
		Materialized: []EnumItem{{ID: "i2", ContentVersion: "00000000000000000000000000000003", IsUploaded: &yes}},
		Pending:      []EnumItem{},
	}

	f.kopia = []KopiaEntry{
		{Path: "a.txt", Kind: '-', Mode: 0o600, Size: 6, Mtime: mt},
		{Path: "link", Kind: 'L', Mode: 0o755, Size: 5, Mtime: mt},
		{Path: "sub", Kind: 'd', Mode: 0o700, Mtime: mt},
	}
	f.links = map[string]string{"link": "a.txt"}

	return f
}

const header = "path\ttype\tsize\towner\tmtime\tbtime\tgid\txattrs\ttag\tsymlink\tmaterialized\tlimits\n"

func expectedFixture(t *testing.T, extra string) []ExpectedRow {
	t.Helper()

	in := header +
		".\td\t-\t7\t-\t-\t-\tnone\tnone\t-\t-\t-\n" +
		"a.txt\tf\t6\t6\t2020-01-02T03:04:05Z\t-\t-\tnone\tnone\t-\tyes\t-\n" +
		"sub\td\t-\t7\t-\t-\t-\tnone\tnone\t-\t-\t-\n" +
		"link\tl\t-\t-\t2020-01-02T03:04:05Z\t-\t-\t-\t-\ta.txt\t-\t-\n" + extra

	rows, err := parseExpected(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}

	return rows
}

func (f *fixture) run(t *testing.T, exp []ExpectedRow) ([]Row, []EnumItem) {
	t.Helper()

	in := fpcheck.Inputs{Records: f.recs, Tables: f.tables}
	src := &Sources{Index: fpcheck.NewIndex(in), Subtree: "T", Disk: f.disk, Audit: f.audit, Kopia: f.kopia, Links: f.links}

	rows, legs, pending, _ := audit(exp, src)
	if len(legs) != len(legOrder) {
		t.Errorf("legs %v", legs)
	}

	return rows, pending
}

func verdicts(rows []Row, verdict string) map[string]Row {
	out := map[string]Row{}

	for _, r := range rows {
		if r.Verdict == verdict {
			out[r.Path+" "+r.Field] = r
		}
	}

	return out
}

// TestAgreeingFixture: every leg agrees, except what's known: kopia keeps
// owner bits only (so 0600 vs 0644 is still owner 6) and the directory
// versions are compared only within a built-in limit.
func TestAgreeingFixture(t *testing.T) {
	f := newFixture()
	rows, pending := f.run(t, expectedFixture(t, ""))

	if m := verdicts(rows, vMismatch); len(m) != 0 {
		for _, r := range m {
			t.Errorf("MISMATCH %s %s: %v", r.Path, r.Field, r.Values)
		}
	}

	if len(pending) != 0 {
		t.Errorf("pending %v", pending)
	}

	for _, r := range rows {
		if strings.HasPrefix(r.Path, "outside") || strings.HasPrefix(r.Path, "T/") {
			t.Errorf("row outside the subtree, or not made relative: %+v", r)
		}
	}

	want := map[string][]string{
		"a.txt size":         {legExpected, legStore, legAudit, legFP, legDisk, legKopia},
		"a.txt materialized": {legExpected, legEnum, legFS, legDisk},
		"link symlink":       {legExpected, legStore, legAudit, legDisk, legKopia},
		"a.txt version":      {legStore, legAudit, legEnum, legFP},
	}

	got := verdicts(rows, vAgree)

	for k, legs := range want {
		r, ok := got[k]
		if !ok {
			t.Errorf("no agreeing row %q", k)
			continue
		}

		for _, l := range legs {
			if _, ok := r.Values[l]; !ok {
				t.Errorf("%s: no %s value: %v", k, l, r.Values)
			}
		}
	}
}

func TestMismatchesAndLimits(t *testing.T) {
	f := newFixture()

	// The disk holds older bytes than the store (080 E14(a)'s shape).
	f.disk[1].Size = 5
	// A hard link fileproviderd never told us about (116).
	f.disk = append(f.disk, DiskEntry{Rel: "T/hl", Kind: 'f', Size: 6, Mode: 0o644, Mtime: mt, Xattrs: map[string][]byte{}})
	// A stray file nobody expected, in the store and on disk.
	f.recs["i7"] = store.Record{ID: "i7", ParentID: "i1", Name: "stray", Type: "f", Base: base("stray", "f", "0644", 1, "00000000000000000000000000000007")}
	// A deleted file that is still in the snapshot.
	f.kopia = append(f.kopia, KopiaEntry{Path: "gone.txt", Kind: '-', Mode: 0o644, Size: 1, Mtime: mt})
	// A directory version fileproviderd didn't refresh (145 dir-version).
	f.tables.FP[3].ContentVersion = "kold"
	// Something still pending upload.
	f.audit.Pending = []EnumItem{{ID: "i2", Filename: "a.txt", UploadingError: "boom"}}
	// A package: its descendants on disk and in kopia are not items.
	f.recs["i5"] = store.Record{ID: "i5", ParentID: "i1", Name: "P.nib", Type: "d", PackageType: "com.apple.interfacebuilder.document",
		Base: base("P.nib", "d", "0755", 0, "k00000000000000000000000000000005")}
	f.disk = append(f.disk,
		DiskEntry{Rel: "T/P.nib", Kind: 'd', Mode: 0o755, Mtime: mt, Xattrs: map[string][]byte{}},
		DiskEntry{Rel: "T/P.nib/inner.nib", Kind: 'f', Size: 3, Mode: 0o644, Mtime: mt, Xattrs: map[string][]byte{}})
	f.tables.FP = append(f.tables.FP, fpdb.FPItem{ID: "i5", ParentID: "i1", Filename: "P.nib", ContentVersion: "pkg:0",
		StructuralVersion: fmt.Sprintf("P.nib|0|%d.000|493|", mt.Unix()), Uploaded: 1})
	f.audit.Items = append(f.audit.Items, AuditItem{Path: "P.nib", ID: "i5", Type: "d", PackageType: "com.apple.interfacebuilder.document",
		ContentVersion: "pkg:0", IsUploaded: true})
	f.audit.Materialized = append(f.audit.Materialized, EnumItem{ID: "i5"}) // fileproviderd sends no version
	f.tables.FS = append(f.tables.FS, fpdb.FSItem{ID: 5, ParentID: 1, Filename: "P.nib", FileID: 105, Permissions: 0o755})
	f.kopia = append(f.kopia, KopiaEntry{Path: "P.nib", Kind: 'd', Mode: 0o755, Mtime: mt}, KopiaEntry{Path: "P.nib/inner.nib", Kind: '-', Mode: 0o644, Size: 3, Mtime: mt})

	exp := expectedFixture(t,
		"hl\tf\t6\t6\t-\t-\t-\t-\t-\t-\tyes\texists=Q5 hard link (116)\n"+
			"gone.txt\tabsent\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\n"+
			"P.nib\tpkg\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\n")

	rows, pending := f.run(t, exp)

	mis := verdicts(rows, vMismatch)
	known := verdicts(rows, vKnown)

	for _, k := range []string{"a.txt size", "stray exists", "gone.txt exists", "a.txt pending", "a.txt error"} {
		if _, ok := mis[k]; !ok {
			t.Errorf("no MISMATCH %q; mismatches: %v", k, keys(mis))
		}
	}

	if r := mis["stray exists"]; r.Reason != "not in the expected table" {
		t.Errorf("stray reason %q", r.Reason)
	}

	if r, ok := known["hl exists"]; !ok || r.Reason != "Q5 hard link (116)" {
		t.Errorf("hard link: %+v (known %v)", r, keys(known))
	}

	if r, ok := known["sub version"]; !ok || !strings.HasPrefix(r.Reason, "145 dir-version") {
		t.Errorf("dir version: %+v", r)
	}

	if _, ok := mis["hl size"]; ok {
		t.Error("the hard link's size was compared against legs that don't have it")
	}

	for _, r := range rows {
		if strings.HasPrefix(r.Path, "P.nib/") {
			t.Errorf("package descendant compared: %+v", r)
		}
	}

	if len(mis) != 5 {
		t.Errorf("%d mismatches, want 5: %v", len(mis), keys(mis))
	}

	if len(pending) != 1 {
		t.Errorf("pending %v", pending)
	}
}

// TestPackageVersionIsCompared (prompts/164 decision 12, 157): directory
// versions are information only, but a package is fetched, so fileproviderd
// holding an older pkg:<gen> than the store reports is a MISMATCH, not the
// built-in dir-version limit.
func TestPackageVersionIsCompared(t *testing.T) {
	f := newFixture()

	f.recs["i5"] = store.Record{ID: "i5", ParentID: "i1", Name: "P.nib", Type: "d", Generation: 2,
		PackageType: "com.apple.interfacebuilder.document",
		Base:        base("P.nib", "d", "0755", 0, "k00000000000000000000000000000005")}
	f.tables.FP = append(f.tables.FP, fpdb.FPItem{ID: "i5", ParentID: "i1", Filename: "P.nib", ContentVersion: "pkg:1",
		StructuralVersion: fmt.Sprintf("P.nib|0|%d.000|493|", mt.Unix()), Uploaded: 1})
	f.audit.Items = append(f.audit.Items, AuditItem{Path: "P.nib", ID: "i5", Type: "d",
		PackageType: "com.apple.interfacebuilder.document", ContentVersion: "pkg:2", IsUploaded: true})
	f.tables.FS = append(f.tables.FS, fpdb.FSItem{ID: 5, ParentID: 1, Filename: "P.nib", FileID: 105, Dataless: 1, Permissions: 0o755})
	f.disk = append(f.disk, DiskEntry{Rel: "T/P.nib", Kind: 'd', Mode: 0o755, Mtime: mt, Dataless: true, Xattrs: map[string][]byte{}})
	f.kopia = append(f.kopia, KopiaEntry{Path: "P.nib", Kind: 'd', Mode: 0o755, Mtime: mt})

	rows, _ := f.run(t, expectedFixture(t, "P.nib\tpkg\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\n"))

	r, ok := verdicts(rows, vMismatch)["P.nib version"]
	if !ok {
		t.Fatalf("no MISMATCH on the package's version; known: %v", keys(verdicts(rows, vKnown)))
	}

	if r.Values[legFP] != "pkg:1" || r.Values[legStore] != "pkg:2" {
		t.Errorf("package version row %+v", r)
	}
}

// TestNonSyncingXattrControl: an xattr fileproviderd doesn't sync is on
// disk only; naming it in the table compares it, and its limit explains it.
func TestNonSyncingXattrControl(t *testing.T) {
	f := newFixture()
	f.disk[1].Xattrs["org.example.fp120"] = []byte("x")
	f.disk[1].Xattrs["com.apple.metadata:kMDItemWhereFroms"] = []byte("y")
	f.recs["i2"] = withXattr(f.recs["i2"], "com.apple.metadata:kMDItemWhereFroms", "y")
	f.audit.Items[1].ExtendedAttributes = map[string][]byte{"com.apple.metadata:kMDItemWhereFroms": []byte("y")}

	exp := expectedFixture(t, "")
	for i := range exp {
		if exp[i].Path == "a.txt" {
			exp[i].Obs[fXattrs] = "com.apple.metadata:kMDItemWhereFroms,org.example.fp120"
			exp[i].Limits[fXattrs] = "Q5 xattrs: org.example.* doesn't sync"
		}
	}

	rows, _ := f.run(t, exp)

	r := verdicts(rows, vKnown)["a.txt xattrs"]
	if r.Values[legDisk] != "com.apple.metadata:kMDItemWhereFroms,org.example.fp120" ||
		r.Values[legStore] != "com.apple.metadata:kMDItemWhereFroms" || r.Values[legAudit] != "com.apple.metadata:kMDItemWhereFroms" {
		t.Errorf("xattrs row %+v", r)
	}
}

func withXattr(r store.Record, name, value string) store.Record {
	r.Xattrs = map[string][]byte{name: []byte(value)}
	r.MetaModified = true

	return r
}

func keys(m map[string]Row) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}

	return out
}

// prompts/169: the extension's Info.plist, Item.swift and fpaudit list the
// same additional syncable xattr names.
func TestAdditionalSyncableMatchesInfoPlist(t *testing.T) {
	plist, err := os.ReadFile("../../../app/Provider/Info.plist")
	if err != nil {
		t.Fatal(err)
	}

	m := regexp.MustCompile(`(?s)<key>NSExtensionFileProviderAdditionalSyncableExtendedAttributes</key>\s*<array>(.*?)</array>`).FindSubmatch(plist)
	if m == nil {
		t.Fatal("Info.plist has no NSExtensionFileProviderAdditionalSyncableExtendedAttributes array")
	}

	inPlist := map[string]bool{}
	for _, s := range regexp.MustCompile(`<string>([^<]*)</string>`).FindAllSubmatch(m[1], -1) {
		inPlist[string(s[1])] = true
	}

	if !reflect.DeepEqual(inPlist, additionalSyncable) {
		t.Errorf("Info.plist lists %v, fpaudit's additionalSyncable is %v", inPlist, additionalSyncable)
	}

	swift, err := os.ReadFile("../../../app/KopiaExtension/Item.swift")
	if err != nil {
		t.Fatal(err)
	}

	sm := regexp.MustCompile(`(?s)static let additionalSyncableXattrs: Set<String> = \[(.*?)\]`).FindSubmatch(swift)
	if sm == nil {
		t.Fatal("Item.swift has no additionalSyncableXattrs")
	}

	inSwift := map[string]bool{}
	for _, s := range regexp.MustCompile(`"([^"]*)"`).FindAllSubmatch(sm[1], -1) {
		inSwift[string(s[1])] = true
	}

	if !reflect.DeepEqual(inSwift, additionalSyncable) {
		t.Errorf("Item.swift lists %v, fpaudit's additionalSyncable is %v", inSwift, additionalSyncable)
	}
}

func TestFileProviderSyncsNoExport(t *testing.T) {
	for name, want := range map[string]bool{
		"com.apple.metadata:kMDItemWhereFroms":    true, // listed
		"com.apple.metadata:kMDItemFinderComment": true, // listed
		"org.example.x#S":                         true,
		"com.apple.TextEncoding":                  true,
		"org.example.x#PS":                        false, // NO_EXPORT, unlisted
		"org.example.plain":                       false,
	} {
		if got := fileProviderSyncs(name); got != want {
			t.Errorf("fileProviderSyncs(%q) = %v, want %v", name, got, want)
		}
	}
}
