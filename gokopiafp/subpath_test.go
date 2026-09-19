package gokopiafp

import (
	"strings"
	"testing"
)

func TestDescendPathFixtureTree(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{"empty path is the root itself", "", false},
		{"one segment", "media", false},
		{"leading and trailing slashes tolerated", "/media/", false},
		{"nested path", "docs/notes", false},
		{"missing segment", "nope", true},
		{"missing nested segment", "media/nope", true},
		{"file is not descendable", "media/photo-01.jpg/x", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DescendVia(ctx, r, latest.RootEntry, tc.path)
			if (err != nil) != tc.wantErr {
				t.Fatalf("DescendVia(%q) err = %v, wantErr %v", tc.path, err, tc.wantErr)
			}

			if !tc.wantErr && tc.path == "" && string(got) != string(latest.RootEntry) {
				t.Errorf("empty path must return the root unchanged")
			}
		})
	}
}

// *Repo must satisfy DirLister: session.rebaseToLatest passes its repoBackend
// (which also embeds ReadDir) straight to DescendVia.
var _ DirLister = (*Repo)(nil)

func TestCheckSliceRootNotWholeSource(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatal(err)
	}

	media, err := r.DescendPath(ctx, latest.RootEntry, "media")
	if err != nil {
		t.Fatal(err)
	}

	// An ordinary slice passes.
	if err := CheckSliceRootNotWholeSource(ctx, r, latest.ID, media, "media"); err != nil {
		t.Errorf("ordinary slice rejected: %v", err)
	}

	// A slice whose root IS the source's root object (the pre-092 rebase
	// bug) is refused, even when renamed to look like the slice.
	renamed, err := DecodeDirEntry(latest.RootEntry)
	if err != nil {
		t.Fatal(err)
	}

	renamed.Name = "media"

	renamedJSON, err := EncodeDirEntry(renamed)
	if err != nil {
		t.Fatal(err)
	}

	err = CheckSliceRootNotWholeSource(ctx, r, latest.ID, renamedJSON, "media")
	if err == nil || !strings.Contains(err.Error(), "whole source") {
		t.Errorf("whole-source slice root not refused, err = %v", err)
	}

	// Not subject to the check: full-source domains and stores with no base.
	if err := CheckSliceRootNotWholeSource(ctx, r, latest.ID, latest.RootEntry, ""); err != nil {
		t.Errorf("full-source domain wrongly checked: %v", err)
	}

	if err := CheckSliceRootNotWholeSource(ctx, r, "", latest.RootEntry, "media"); err != nil {
		t.Errorf("store with no base manifest wrongly checked: %v", err)
	}

	// The escape hatch used to build corrupt fixtures disables it.
	defer SetSkipNestedCheckForTest()()

	if err := CheckSliceRootNotWholeSource(ctx, r, latest.ID, renamedJSON, "media"); err != nil {
		t.Errorf("check ran despite SetSkipNestedCheckForTest: %v", err)
	}
}

func TestListDirChildrenReturnsOnlyDirectories(t *testing.T) {
	ctx, r := openTestRepo(t)

	dirs, err := r.ListDirChildren(ctx, testSource, "")
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}

	for _, d := range dirs {
		de, err := DecodeDirEntry(d)
		if err != nil {
			t.Fatal(err)
		}

		got[de.Name] = true
	}

	for _, want := range []string{"media", "docs", "code"} {
		if !got[want] {
			t.Errorf("missing directory %q in %v", want, got)
		}
	}

	if got["README.txt"] {
		t.Errorf("a file was listed as a directory: %v", got)
	}

	if _, err := r.ListDirChildren(ctx, testSource, "no/such/dir"); err == nil {
		t.Error("listing a missing path must fail")
	}
}
