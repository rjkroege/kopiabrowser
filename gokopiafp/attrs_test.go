package gokopiafp

// prompts/112: the fork's uploader stores whatever each fs.Entry reports from
// ExtendedAttributes, even for an entry it short-circuited through
// HasDirEntryOrNil. The overlay's clean nodes must therefore report their base
// DirEntry's attributes, or every snapshot the extension makes erases the
// xattrs (Finder tags, FinderInfo, …) of every untouched entry.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kopia/kopia/fs/localfs"
	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/upload"
)

// snapshotLocalTree uploads the local directory dir as a new snapshot of
// source, the way `kopia snapshot create` would, and returns it.
func snapshotLocalTree(t *testing.T, ctx context.Context, r *Repo, dir, source string) ManifestInfo {
	t.Helper()

	si, err := snapshot.ParseSourceInfo(source, "", "")
	if err != nil {
		t.Fatalf("ParseSourceInfo: %v", err)
	}

	entry, err := localfs.Directory(dir)
	if err != nil {
		t.Fatalf("localfs.Directory: %v", err)
	}

	err = repo.WriteSession(ctx, r.upload, repo.WriteSessionOptions{Purpose: "attrs test"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			policyTree, perr := policy.TreeForSource(ctx, w, si)
			if perr != nil {
				return perr
			}

			man, perr := upload.NewUploader(w).Upload(ctx, entry, policyTree, si)
			if perr != nil {
				return perr
			}

			_, perr = snapshot.SaveSnapshot(ctx, w, man)

			return perr
		})
	if err != nil {
		t.Fatalf("uploading %s: %v", dir, err)
	}

	if err := r.read.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	latest, err := r.LatestSnapshot(ctx, source)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	return latest
}

func setXattr(t *testing.T, path, name, value string) {
	t.Helper()

	if err := unix.Lsetxattr(path, name, []byte(value), 0); err != nil {
		t.Fatalf("setxattr %s %s: %v", path, name, err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// entryAt returns the decoded DirEntry at path under rootJSON.
func entryAt(t *testing.T, ctx context.Context, r *Repo, rootJSON []byte, path string) *snapshot.DirEntry {
	t.Helper()

	de, err := DecodeDirEntry(lookup(t, ctx, r, rootJSON, path))
	if err != nil {
		t.Fatal(err)
	}

	return de
}

func TestSnapshotKeepsAttributesOfUntouchedEntries(t *testing.T) {
	ctx, r := openTestRepo(t)

	// A tree whose entries carry xattrs: a Finder tag on a file, a private
	// xattr on a directory, a file in a directory with nothing dirty beneath
	// it (a cleanDir, short-circuited whole), and the sibling we edit.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "work", "tagged.txt"), "tagged\n")
	writeFile(t, filepath.Join(dir, "work", "edited.txt"), "before\n")
	writeFile(t, filepath.Join(dir, "quiet", "untouched.txt"), "untouched\n")

	const tagName = "com.apple.metadata:_kMDItemUserTags"

	setXattr(t, filepath.Join(dir, "work", "tagged.txt"), tagName, "bplist-red-tag")
	setXattr(t, filepath.Join(dir, "work"), "org.liqui.test.dir", "dir-value")
	setXattr(t, filepath.Join(dir, "quiet", "untouched.txt"), "org.liqui.test.file", "file-value")
	setXattr(t, filepath.Join(dir, "work", "edited.txt"), "org.liqui.test.edited", "edited-value")

	src := uniqueSource(t)
	base := snapshotLocalTree(t, ctx, r, dir, src)

	watched := []string{"work", "work/tagged.txt", "work/edited.txt", "quiet", "quiet/untouched.txt"}
	before := map[string]*snapshot.DirEntry{}

	for _, p := range watched {
		before[p] = entryAt(t, ctx, r, base.RootEntry, p)
	}

	for _, p := range []string{"work", "work/tagged.txt", "quiet/untouched.txt", "work/edited.txt"} {
		if before[p].Attributes.IsEmpty() {
			t.Fatalf("base snapshot has no attributes on %q; the fork's policy should capture xattrs", p)
		}
	}

	if !bytes.Equal(before["work/tagged.txt"].Attributes.Xattrs[tagName], []byte("bplist-red-tag")) {
		t.Fatalf("base tag xattr = %q", before["work/tagged.txt"].Attributes.Xattrs[tagName])
	}

	// One dirty sibling: work/ becomes an overlayDir, tagged.txt a cleanFile
	// under it, quiet/ a cleanDir.
	st := newHydratedStore(t, base)

	editID := registerPath(t, ctx, r, st, base.RootEntry, "work/edited.txt")
	if err := st.UpdateContent(editID, strings.NewReader("after\n"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	res, err := r.CreateSnapshot(ctx, st, src, "attrs-test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	if res.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; clean entries must stay short-circuited", res.Counters.CleanFileOpens)
	}

	for _, p := range watched {
		after := entryAt(t, ctx, r, res.Manifest.RootEntry, p)
		if !after.Attributes.Equal(before[p].Attributes) {
			t.Errorf("%s: attributes changed across the snapshot:\n before %+v\n after  %+v", p, before[p].Attributes, after.Attributes)
		}
	}

	if after := entryAt(t, ctx, r, res.Manifest.RootEntry, "work/edited.txt"); after.ObjectID == before["work/edited.txt"].ObjectID {
		t.Error("the edited file's content did not change; the test did not exercise a dirty sibling")
	}
}

// TestSnapshotCarriesLocalMetadata: a chmod and an xattr change on untouched
// files (metadata only, no new content), xattrs on a directory, and a created
// executable with an xattr all reach the next snapshot, and the store folds
// them into the new Bases (prompts/112 Task 4, prompts/111).
func TestSnapshotCarriesLocalMetadata(t *testing.T) {
	ctx, r := openTestRepo(t)

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "work", "script.sh"), "#!/bin/sh\n")
	writeFile(t, filepath.Join(dir, "work", "notes.txt"), "notes\n")
	setXattr(t, filepath.Join(dir, "work", "notes.txt"), "org.liqui.test.old", "old")

	src := uniqueSource(t)
	base := snapshotLocalTree(t, ctx, r, dir, src)
	notesBefore := entryAt(t, ctx, r, base.RootEntry, "work/notes.txt")
	scriptBefore := entryAt(t, ctx, r, base.RootEntry, "work/script.sh")

	st := newHydratedStore(t, base)

	scriptID := registerPath(t, ctx, r, st, base.RootEntry, "work/script.sh")
	notesID := registerPath(t, ctx, r, st, base.RootEntry, "work/notes.txt")
	workID := registerPath(t, ctx, r, st, base.RootEntry, "work")

	const tagName = "com.apple.metadata:_kMDItemUserTags"

	mustSet := func(id string, x map[string][]byte, setX bool, mode uint32) {
		t.Helper()

		if changed, err := st.SetMetadata(id, x, setX, mode); err != nil || !changed {
			t.Fatalf("SetMetadata(%s): changed=%v err=%v", id, changed, err)
		}
	}

	mustSet(scriptID, nil, false, 0o755)                                               // chmod +x
	mustSet(notesID, map[string][]byte{tagName: []byte("red")}, true, 0)               // tag replaces the old xattr
	mustSet(workID, map[string][]byte{"org.liqui.test.dir": []byte("d")}, true, 0o750) // directory metadata

	newID, err := st.CreateFile(workID, "new.sh", strings.NewReader("#!/bin/sh\necho new\n"), 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	mustSet(newID, map[string][]byte{"org.liqui.test.new": []byte("n")}, true, 0)

	res, err := r.CreateSnapshot(ctx, st, src, "local-metadata", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	if res.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; a metadata-only change must not re-read content", res.Counters.CleanFileOpens)
	}

	script := entryAt(t, ctx, r, res.Manifest.RootEntry, "work/script.sh")
	if script.Permissions != 0o755 || script.ObjectID != scriptBefore.ObjectID {
		t.Errorf("script.sh: mode %#o obj %v; want 0755 and the unchanged object %v", script.Permissions, script.ObjectID, scriptBefore.ObjectID)
	}

	notes := entryAt(t, ctx, r, res.Manifest.RootEntry, "work/notes.txt")
	if x := notes.Attributes.Xattrs; len(x) != 1 || string(x[tagName]) != "red" {
		t.Errorf("notes.txt xattrs = %v; want only the tag", notes.Attributes.XattrNames())
	}

	if notes.Attributes.BirthTime != notesBefore.Attributes.BirthTime || notes.Attributes.BirthTime == 0 {
		t.Errorf("notes.txt birth time %v; want the base's %v", notes.Attributes.BirthTime, notesBefore.Attributes.BirthTime)
	}

	if notes.Permissions != notesBefore.Permissions {
		t.Errorf("notes.txt mode %#o; want the base's %#o", notes.Permissions, notesBefore.Permissions)
	}

	work := entryAt(t, ctx, r, res.Manifest.RootEntry, "work")
	if work.Permissions != 0o750 || string(work.Attributes.Xattrs["org.liqui.test.dir"]) != "d" {
		t.Errorf("work/: mode %#o attrs %+v", work.Permissions, work.Attributes)
	}

	created := entryAt(t, ctx, r, res.Manifest.RootEntry, "work/new.sh")
	if created.Permissions != 0o755 || string(created.Attributes.Xattrs["org.liqui.test.new"]) != "n" {
		t.Errorf("new.sh: mode %#o attrs %+v", created.Permissions, created.Attributes)
	}

	if n := st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount = %d after the snapshot; want 0", n)
	}

	for id, want := range map[string]uint32{scriptID: 0o755, notesID: uint32(notesBefore.Permissions), workID: 0o750, newID: 0o755} {
		rec, _ := st.Get(id)
		if rec.MetaModified || rec.EffectiveMode() != want {
			t.Errorf("%s (%s) after commit: metaModified=%v mode=%#o; want clean at %#o", id, rec.Name, rec.MetaModified, rec.EffectiveMode(), want)
		}
	}

	if rec, _ := st.Get(notesID); string(EffectiveAttributes(rec).Xattrs[tagName]) != "red" {
		t.Errorf("notes.txt effective attrs after commit = %+v; want the tag from the new base", EffectiveAttributes(rec))
	}
}
