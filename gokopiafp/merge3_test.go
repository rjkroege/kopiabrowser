package gokopiafp

// prompts/126 stage 2: merge3's rules on the in-memory reader, and an
// overtaken commit merged with two real clients.

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// flattenMerged maps each path in a merged tree to its object ID ("" for a
// merged directory, which has none yet).
func flattenMerged(t *testing.T, e fs.Entry, prefix string, out map[string]string) {
	t.Helper()

	if md, ok := e.(*mergedDir); ok {
		if prefix != "" {
			out[prefix] = ""
		}

		for _, c := range md.entries {
			p := c.Name()
			if prefix != "" {
				p = prefix + "/" + p
			}

			flattenMerged(t, c, p, out)
		}

		return
	}

	de, err := e.(snapshot.HasDirEntryOrNil).DirEntryOrNil(context.Background())
	if err != nil || de == nil {
		t.Fatalf("%s: no DirEntry (%v)", prefix, err)
	}

	out[prefix] = de.ObjectID.String()
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

func TestMerge3Rules(t *testing.T) {
	r := newFakeDirReader()
	f := snapshot.EntryTypeFile
	d := snapshot.EntryTypeDirectory

	// B
	r.set("b000000000",
		entryJSON("same.txt", f, "a000000001"),     // untouched by both
		entryJSON("theirs.txt", f, "a000000002"),   // they edit
		entryJSON("ours.txt", f, "a000000003"),     // we edit
		entryJSON("both.txt", f, "a000000004"),     // both edit: ours (conflict)
		entryJSON("theydel.txt", f, "a000000005"),  // they delete
		entryJSON("wedel.txt", f, "a000000006"),    // we delete
		entryJSON("dir", d, "d000000001"),          // both change different children: recurse
		entryJSON("theydeldir", d, "d000000002"),   // they delete; we edit one file in it (decision 2)
		entryJSON("wedeldir", d, "d000000003"),     // we delete; they edit one file in it (decision 3)
		entryJSON("theydelquiet", d, "d000000004")) // they delete; we didn't touch it
	r.set("d000000001", entryJSON("x", f, "c000000001"), entryJSON("y", f, "c000000002"))
	r.set("d000000002", entryJSON("p", f, "c000000003"), entryJSON("q", f, "c000000004"))
	r.set("d000000003", entryJSON("m", f, "c000000005"), entryJSON("n", f, "c000000006"))

	// T
	r.set("b0000000ff",
		entryJSON("same.txt", f, "a000000001"),
		entryJSON("theirs.txt", f, "a0000000f2"),
		entryJSON("ours.txt", f, "a000000003"),
		entryJSON("both.txt", f, "a0000000f4"),
		entryJSON("wedel.txt", f, "a000000006"),
		entryJSON("dir", d, "d0000000f1"),
		entryJSON("wedeldir", d, "d0000000f3"),
		entryJSON("new-theirs.txt", f, "a0000000f9"))
	r.set("d0000000f1", entryJSON("x", f, "c0000000f1"), entryJSON("y", f, "c000000002"))
	r.set("d0000000f3", entryJSON("m", f, "c0000000f5"), entryJSON("n", f, "c000000006"))

	// O
	r.set("b0000000ee",
		entryJSON("same.txt", f, "a000000001"),
		entryJSON("theirs.txt", f, "a000000002"),
		entryJSON("ours.txt", f, "a0000000e3"),
		entryJSON("both.txt", f, "a0000000e4"),
		entryJSON("theydel.txt", f, "a000000005"),
		entryJSON("dir", d, "d0000000e1"),
		entryJSON("theydeldir", d, "d0000000e2"),
		entryJSON("theydelquiet", d, "d000000004"),
		entryJSON("new-ours.txt", f, "a0000000e9"))
	r.set("d0000000e1", entryJSON("x", f, "c000000001"), entryJSON("y", f, "c0000000e2"))
	r.set("d0000000e2", entryJSON("p", f, "c0000000e3"), entryJSON("q", f, "c000000004"))

	root, conflicts, err := merge3(context.Background(), r, newOverlay(nil, nil),
		entryJSON("", d, "b000000000"), entryJSON("", d, "b0000000ff"), entryJSON("", d, "b0000000ee"))
	if err != nil {
		t.Fatalf("merge3: %v", err)
	}

	got := map[string]string{}
	flattenMerged(t, root, "", got)

	want := map[string]string{
		"same.txt":       "a000000001",
		"theirs.txt":     "a0000000f2",
		"ours.txt":       "a0000000e3",
		"both.txt":       "a0000000e4",
		"dir":            "",
		"dir/x":          "c0000000f1",
		"dir/y":          "c0000000e2",
		"theydeldir":     "",
		"theydeldir/p":   "c0000000e3",
		"wedeldir":       "",
		"wedeldir/m":     "c0000000f5",
		"new-theirs.txt": "a0000000f9",
		"new-ours.txt":   "a0000000e9",
	}

	if strings.Join(keys(got), " ") != strings.Join(keys(want), " ") {
		t.Errorf("merged paths\n got %v\nwant %v", keys(got), keys(want))
	}

	for p, obj := range want {
		if got[p] != obj {
			t.Errorf("%s: object %q, want %q", p, got[p], obj)
		}
	}

	sort.Strings(conflicts)
	if strings.Join(conflicts, " ") != "both.txt theydeldir wedeldir" {
		t.Errorf("conflicts %v; want both.txt, theydeldir, wedeldir", conflicts)
	}
}

// Our metadata-only change gives way to their delete and to their edit.
func TestMerge3MetadataOnlyGivesWay(t *testing.T) {
	r := newFakeDirReader()
	f := snapshot.EntryTypeFile
	d := snapshot.EntryTypeDirectory

	meta := func(name, obj, mtime string) []byte {
		return []byte(`{"name":"` + name + `","type":"f","obj":"` + obj + `","mtime":"` + mtime + `"}`)
	}

	r.set("b000000000", meta("a", "a000000001", "2026-01-01T00:00:00Z"), meta("b", "a000000002", "2026-01-01T00:00:00Z"))
	r.set("b0000000ff", meta("b", "a0000000f2", "2026-01-02T00:00:00Z"))                                                  // they delete a, edit b
	r.set("b0000000ee", meta("a", "a000000001", "2020-01-01T00:00:00Z"), meta("b", "a000000002", "2020-01-01T00:00:00Z")) // we touch both

	root, conflicts, err := merge3(context.Background(), r, newOverlay(nil, nil),
		entryJSON("", d, "b000000000"), entryJSON("", d, "b0000000ff"), entryJSON("", d, "b0000000ee"))
	if err != nil {
		t.Fatalf("merge3: %v", err)
	}

	got := map[string]string{}
	flattenMerged(t, root, "", got)

	if len(got) != 1 || got["b"] != "a0000000f2" {
		t.Errorf("merged %v; want only their b", got)
	}

	if len(conflicts) != 0 {
		t.Errorf("conflicts %v; want none", conflicts)
	}

	_ = f
}

// Two real clients: client 2's commit is overtaken by client 1's while it
// uploads. The latest has both; client 2's store is based on it.
func TestOvertakenCommitIsMerged(t *testing.T) {
	ctx, r1, r2, src, seeded := twoClients(t)

	st1 := newHydratedStore(t, seeded)
	st2 := newHydratedStore(t, seeded)

	noteID := registerPath(t, ctx, r2, st2, seeded.RootEntry, "docs/notes/meeting-01.md")
	if err := st2.UpdateContent(noteID, strings.NewReader("client 2 edit\n"), time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := st1.CreateFile(store.RootID, "from-client-1.txt", strings.NewReader("client 1\n"), 0o644, time.Now()); err != nil {
		t.Fatal(err)
	}

	srcID := registerPath(t, ctx, r1, st1, seeded.RootEntry, "code/src/file01.go")
	if err := st1.UpdateContent(srcID, strings.NewReader("client 1 edit\n"), time.Now()); err != nil {
		t.Fatal(err)
	}

	// Client 1 saves from inside client 2's commit, after client 2 read the
	// latest: another Mac, which client 2's lock doesn't hold back.
	var c1 SnapshotResult

	afterOverlayHook = func() {
		afterOverlayHook = nil

		var err error

		time.Sleep(10 * time.Millisecond) // a start time strictly after the latest client 2 read

		if c1, err = r1.createSnapshotLocked(ctx, st1, src, "client1", nil, nil); err != nil {
			t.Errorf("client 1 commit: %v", err)
		}
	}

	defer func() { afterOverlayHook = nil }()

	res, err := r2.CreateSnapshot(ctx, st2, src, "client2", nil)
	if err != nil {
		t.Fatalf("client 2 commit: %v", err)
	}

	if c1.Manifest.ID == "" {
		t.Fatal("client 1 didn't commit")
	}

	if len(res.Overtaken) != 0 {
		t.Errorf("still overtaken: %v", res.Overtaken)
	}

	latest, err := r2.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatal(err)
	}

	if latest.ID != res.Manifest.ID {
		t.Fatalf("latest %s; want the merge %s", latest.ID, res.Manifest.ID)
	}

	tree := flatten(t, ctx, r2, latest.RootEntry)
	seededTree := flatten(t, ctx, r2, seeded.RootEntry)
	c1Tree := flatten(t, ctx, r2, c1.Manifest.RootEntry)

	if _, ok := tree["from-client-1.txt"]; !ok {
		t.Error("client 1's new file is missing from the latest")
	}

	if tree["code/src/file01.go"] != c1Tree["code/src/file01.go"] {
		t.Error("client 1's edit of code/src/file01.go is missing from the latest")
	}

	if tree["docs/notes/meeting-01.md"] == seededTree["docs/notes/meeting-01.md"] {
		t.Error("client 2's edit is missing from the latest")
	}

	if got := st2.GetMeta("baseManifest"); got != latest.ID {
		t.Errorf("client 2's base is %s; want the merge %s", got, latest.ID)
	}

	if st2.DirtyCount() != 0 {
		t.Errorf("client 2 has %d modified records after the merge", st2.DirtyCount())
	}

	if _, ok := st2.ChildID(store.RootID, "from-client-1.txt"); !ok {
		// Registered only if the root was enumerated; the rebase reports it
		// as added either way.
		if res.Rebase == nil || len(res.Rebase.Added) == 0 {
			t.Error("client 2's store didn't pick up client 1's new file")
		}
	}
}
