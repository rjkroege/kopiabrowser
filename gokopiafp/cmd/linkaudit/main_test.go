package main

// Tests run on an ordinary temp directory. A dataless directory can't be
// made outside a FileProvider domain, so the SF_DATALESS pruning is checked
// live (prompts/116 live checklist), not here.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func linkedNames(rep report) [][]string {
	var out [][]string
	for _, l := range rep.Linked {
		out = append(out, l.Names)
	}
	return out
}

func TestAuditFindsHardLinks(t *testing.T) {
	outside := t.TempDir()
	root := t.TempDir()

	writeFile(t, filepath.Join(root, "a"), "x")
	writeFile(t, filepath.Join(root, "sub", "plain"), "y")
	if err := os.Link(filepath.Join(root, "a"), filepath.Join(root, "sub", "b")); err != nil {
		t.Fatal(err)
	}

	// A link whose other name is outside the walked root.
	writeFile(t, filepath.Join(outside, "src"), "z")
	if err := os.Link(filepath.Join(outside, "src"), filepath.Join(root, "sub", "fromOutside")); err != nil {
		t.Fatal(err)
	}

	// A symlink is not a hard link, whatever it points at.
	if err := os.Symlink("a", filepath.Join(root, "sym")); err != nil {
		t.Fatal(err)
	}

	rep, err := audit(root)
	if err != nil {
		t.Fatal(err)
	}

	want := [][]string{{"a", "sub/b"}, {"sub/fromOutside"}}
	if got := linkedNames(rep); !reflect.DeepEqual(got, want) {
		t.Fatalf("linked = %v, want %v", got, want)
	}
	if rep.Files != 4 {
		t.Errorf("files = %d, want 4 (a, sub/b, sub/plain, sub/fromOutside)", rep.Files)
	}
	for _, l := range rep.Linked {
		if l.Nlink != 2 {
			t.Errorf("%v: nlink = %d, want 2", l.Names, l.Nlink)
		}
	}

	var out, errOut bytes.Buffer
	if code := run([]string{root}, &out, &errOut); code != 1 {
		t.Fatalf("exit = %d, want 1; stderr %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "(+1 outside ") {
		t.Errorf("text report does not mention the outside link:\n%s", out.String())
	}
}

func TestAuditCleanTreeExitsZero(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "d", "f"), "x")

	var out, errOut bytes.Buffer
	if code := run([]string{"-json", root}, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr %q", code, errOut.String())
	}

	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Files != 1 || len(rep.Linked) != 0 {
		t.Fatalf("report = %+v, want 1 file, none linked", rep)
	}
	if !strings.Contains(out.String(), `"linked": []`) {
		t.Errorf("JSON should print an empty list, not null:\n%s", out.String())
	}
}

// TestLocalGitCloneHardLinksObjects reproduces prompts/116's trigger
// without a mount: a `git clone` from a local path on the same volume
// hard-links every file under .git/objects, and --no-hardlinks does not.
// Those are exactly the files the 2026-10-30 snapshot was missing.
func TestLocalGitCloneHardLinksObjects(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	src := filepath.Join(dir, "src")
	writeFile(t, filepath.Join(src, "README"), "hello")
	runGit("init", "-q", src)
	runGit("-C", src, "add", "README")
	runGit("-C", src, "commit", "-q", "-m", "one")
	// --no-hardlinks here so bare.git's objects start with one link each.
	runGit("clone", "-q", "--bare", "--no-hardlinks", src, filepath.Join(dir, "bare.git"))

	runGit("clone", "-q", filepath.Join(dir, "bare.git"), filepath.Join(dir, "linked"))
	runGit("clone", "-q", "--no-hardlinks", filepath.Join(dir, "bare.git"), filepath.Join(dir, "copied"))

	rep, err := audit(filepath.Join(dir, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Linked) == 0 {
		t.Fatal("a local clone should hard-link its objects")
	}
	for _, l := range rep.Linked {
		for _, n := range l.Names {
			if !strings.HasPrefix(n, ".git/objects/") {
				t.Errorf("linked file outside .git/objects: %s", n)
			}
		}
		// The other name is in bare.git, outside the walked root.
		if len(l.Names) != 1 || l.Nlink != 2 {
			t.Errorf("%v: names %d nlink %d, want 1 and 2", l.Names, len(l.Names), l.Nlink)
		}
	}

	rep, err = audit(filepath.Join(dir, "copied"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Linked) != 0 {
		t.Errorf("--no-hardlinks clone has linked files: %v", linkedNames(rep))
	}
}
