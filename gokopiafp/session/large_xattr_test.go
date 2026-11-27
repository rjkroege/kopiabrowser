package session

// prompts/181: new file contents are cloned into the delta area, and the
// clone drops the xattrs the source file carries on disk (the record holds
// an item's xattrs, not the delta file). These tests make sure a large file
// (one the clone path is for, and over part 2's 200 MB hold threshold)
// keeps the xattrs we otherwise preserve, through item.create, item.modify,
// a package import and the snapshots after each.

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

const largeSize = 256 << 20

// The xattrs a large file brings along: a Finder tag, FinderInfo and an
// app's own. None is private (isPrivateXattr) or FileProvider's.
var largeXattrs = map[string][]byte{
	"com.apple.metadata:_kMDItemUserTags": []byte("bplist00\xa1\x01Ured\n6\x08\x0a\x00\x00\x00\x00\x00\x00\x01\x01\x00\x00\x00\x00\x00\x00\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x10"),
	"com.apple.FinderInfo":                append([]byte("TYPECRTR"), make([]byte, 24)...),
	"com.utmapp.test":                     []byte("vm config"),
}

// largeSparse writes a largeSize file at dir/name that is a hole but for
// head, with xattrs set on it on disk, as FileProvider's staged contents or
// a VM bundle member would have.
func largeSparse(t *testing.T, dir, name string, head []byte, xattrs map[string][]byte) string {
	t.Helper()

	p := filepath.Join(dir, name)

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(p, head, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(p, largeSize); err != nil {
		t.Fatal(err)
	}

	for n, v := range xattrs {
		if err := unix.Setxattr(p, n, v, 0); err != nil {
			t.Fatalf("setxattr %s: %v", n, err)
		}
	}

	return p
}

func b64(x map[string][]byte) map[string]string {
	out := map[string]string{}
	for n, v := range x {
		out[n] = base64.StdEncoding.EncodeToString(v)
	}

	return out
}

func withXattr(x map[string][]byte, n string, v []byte) map[string][]byte {
	out := map[string][]byte{n: v}
	for k, w := range x {
		if k != n {
			out[k] = w
		}
	}

	return out
}

// heldSession is a retargeted session whose debouncer never fires on its
// own: the test takes each snapshot with snapshot.create, so it can look at
// the delta area first.
func heldSession(t *testing.T) (*Manager, uint64, *Session) {
	t.Helper()

	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	return m, handle, s
}

// wantXattrs fails unless got has every xattr in want with its value.
func wantXattrs(t *testing.T, where string, got, want map[string][]byte) {
	t.Helper()

	for n, v := range want {
		if !bytes.Equal(got[n], v) {
			t.Errorf("%s: xattr %s = %q, want %q (all: %v)", where, n, got[n], v, got)
		}
	}
}

// wantCloned fails unless item id's delta content is a clone: a copy would
// have written the file's holes out.
func wantCloned(t *testing.T, s *Session, id string) {
	t.Helper()

	rec, ok := s.st.Get(id)
	if !ok || rec.ContentFile == "" {
		t.Fatalf("item %q has no delta content", id)
	}

	fi, err := os.Stat(s.st.ContentPath(&rec))
	if err != nil {
		t.Fatal(err)
	}

	if fi.Size() != largeSize {
		t.Fatalf("delta content is %d bytes, want %d", fi.Size(), largeSize)
	}

	if a := fi.Sys().(*syscall.Stat_t).Blocks * 512; a > 16<<20 {
		t.Fatalf("delta content allocates %d bytes: copied, not cloned, so this test doesn't cover the clone", a)
	}
}

// wantSnapshotXattrs fails unless the latest snapshot has p (slash-separated,
// from the source root) at largeSize with the xattrs in want.
func wantSnapshotXattrs(t *testing.T, s *Session, p string, want map[string][]byte) {
	t.Helper()

	latest, err := s.repo.LatestSnapshot(contextForTest(), s.source)
	if err != nil {
		t.Fatal(err)
	}

	de := descendFixture(t, s, latest.RootEntry, p)

	if de.FileSize != largeSize {
		t.Errorf("snapshot %s: size %d, want %d", p, de.FileSize, largeSize)
	}

	if de.Attributes == nil {
		t.Fatalf("snapshot %s has no attributes; want %v", p, want)
	}

	wantXattrs(t, "snapshot "+p, de.Attributes.Xattrs, want)
}

func TestLargeFileKeepsXattrsThroughCreateModifyAndSnapshot(t *testing.T) {
	m, handle, s := heldSession(t)

	// The staged contents carry xattrs of their own on disk, quarantine
	// among them; the item's xattrs are the ones the op hands over.
	onDisk := map[string][]byte{"com.apple.quarantine": []byte("0081;00000000;Safari;"), "org.example.ondisk": []byte("disk")}

	created := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "disk.img", "type": "f",
			"contentPath": largeSparse(t, t.TempDir(), "staged", []byte("v1"), onDisk),
			"xattrs":      b64(largeXattrs),
		},
	}))

	wantXattrs(t, "item.create reply", created.Xattrs, largeXattrs)
	wantCloned(t, s, created.ID)
	snapshotNow(t, m, handle)
	wantSnapshotXattrs(t, s, "disk.img", largeXattrs)

	// New contents, xattrs not in the op (fileproviderd sends only the
	// changed fields): the stored ones stay.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.ID, "contentPath": largeSparse(t, t.TempDir(), "staged", []byte("v2"), onDisk)},
	})

	got := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": created.ID}}))
	wantXattrs(t, "item.get after a contents-only modify", got.Xattrs, largeXattrs)
	wantCloned(t, s, created.ID)
	snapshotNow(t, m, handle)
	wantSnapshotXattrs(t, s, "disk.img", largeXattrs)

	// New contents and new xattrs in one modify.
	changed := withXattr(largeXattrs, "com.utmapp.test", []byte("vm config 2"))

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{
			"itemID":      created.ID,
			"contentPath": largeSparse(t, t.TempDir(), "staged", []byte("v3"), onDisk),
			"xattrs":      b64(changed),
		},
	})

	got = itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": created.ID}}))
	wantXattrs(t, "item.get after a contents+xattrs modify", got.Xattrs, changed)
	wantCloned(t, s, created.ID)
	snapshotNow(t, m, handle)
	wantSnapshotXattrs(t, s, "disk.img", changed)
}

// A package member's xattrs come from the bundle on disk (importTree), and
// its contents are cloned from the same file: a large member keeps them, on
// create and on a modify that re-imports the bundle.
func TestLargePackageMemberKeepsXattrs(t *testing.T) {
	m, handle, s := heldSession(t)

	bundle := filepath.Join(t.TempDir(), "Test.utm")
	largeSparse(t, filepath.Join(bundle, "Data"), "disk.img", []byte("v1"), largeXattrs)

	if err := os.WriteFile(filepath.Join(bundle, "config.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	pkg := decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "Test.utm", "type": "d",
			"contentPath": bundle, "packageType": "com.utmapp.utm",
		},
	}))

	member := func() string {
		t.Helper()

		for _, d := range s.st.ChildrenOf(pkg.ID) {
			if d.Name != "Data" {
				continue
			}

			for _, f := range s.st.ChildrenOf(d.ID) {
				if f.Name == "disk.img" {
					return f.ID
				}
			}
		}

		t.Fatal("package has no Data/disk.img")

		return ""
	}

	check := func(when string) {
		t.Helper()

		id := member()
		rec, _ := s.st.Get(id)
		wantXattrs(t, when+": store", rec.EffectiveXattrs(), largeXattrs)
		wantCloned(t, s, id)
		snapshotNow(t, m, handle)
		wantSnapshotXattrs(t, s, "Test.utm/Data/disk.img", largeXattrs)
	}

	check("package create")

	// New contents for the member, xattrs unchanged, then a package modify
	// (what fileproviderd sends for a package reported as one item).
	largeSparse(t, filepath.Join(bundle, "Data"), "disk.img", []byte("v2"), nil)

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": pkg.ID, "contentPath": bundle, "packageType": "com.utmapp.utm"},
	})

	check("package modify")
}

// A package whose members carry a quarantine xattr the sandboxed writer
// can't remove from their clones (host, 2026-11-27): the package modify
// must succeed and keep every member. It failed with EPERM after clearing
// the package's children, and the next snapshot recorded the bundle empty.
func TestPackageModifyWithUnremovableQuarantine(t *testing.T) {
	t.Cleanup(store.SetRemoveXattrForTest(func(p, n string) error {
		if n == "com.apple.quarantine" {
			return unix.EPERM
		}

		return unix.Lremovexattr(p, n)
	}))

	m, handle, s := heldSession(t)

	q := map[string][]byte{"com.apple.quarantine": []byte("0083;00000000;UTM;")}

	bundle := filepath.Join(t.TempDir(), "Test.utm")
	largeSparse(t, filepath.Join(bundle, "Data"), "disk.img", []byte("v1"), q)

	if err := os.WriteFile(filepath.Join(bundle, "config.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	pkg := decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "Test.utm", "type": "d", "contentPath": bundle, "packageType": "com.utmapp.utm"},
	}))
	snapshotNow(t, m, handle)

	largeSparse(t, filepath.Join(bundle, "Data"), "disk.img", []byte("v2"), q)

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": pkg.ID, "contentPath": bundle, "packageType": "com.utmapp.utm"},
	})
	snapshotNow(t, m, handle)

	latest, err := s.repo.LatestSnapshot(contextForTest(), s.source)
	if err != nil {
		t.Fatal(err)
	}

	if de := descendFixture(t, s, latest.RootEntry, "Test.utm/Data/disk.img"); de.FileSize != largeSize {
		t.Fatalf("snapshot disk.img size %d, want %d", de.FileSize, largeSize)
	}

	descendFixture(t, s, latest.RootEntry, "Test.utm/config.plist")
}
