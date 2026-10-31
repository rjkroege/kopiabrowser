package gokopiafp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const testQuarantine = "0086;6ae432df;Provider;"

func setQuarantine(t *testing.T, p string) {
	t.Helper()

	if err := unix.Lsetxattr(p, quarantineXattr, []byte(testQuarantine), 0); err != nil {
		t.Fatalf("setting quarantine on %q: %v", p, err)
	}
}

func hasQuarantine(t *testing.T, p string) bool {
	t.Helper()

	_, err := unix.Lgetxattr(p, quarantineXattr, make([]byte, 128))
	switch {
	case err == nil:
		return true
	case errors.Is(err, unix.ENOATTR):
		return false
	default:
		t.Fatalf("reading quarantine on %q: %v", p, err)
		return false
	}
}

// TestStripSandboxQuarantine pins prompts/115 problem 3: every file
// package.materialize wrote live gained the sandbox's com.apple.quarantine.
// The sandbox can't be reproduced here, so the tags are set by hand.
func TestStripSandboxQuarantine(t *testing.T) {
	root := filepath.Join(t.TempDir(), "App.app")
	outside := filepath.Join(t.TempDir(), "outside")

	plain := filepath.Join(root, "Contents", "Info.plist")
	readOnly := filepath.Join(root, "Contents", "objects", "ab", "cdef")
	roDir := filepath.Join(root, "Contents", "objects", "ab")
	link := filepath.Join(root, "Contents", "link")
	untagged := filepath.Join(root, "Contents", "untagged")
	downloaded := filepath.Join(root, "Contents", "downloaded")

	for _, p := range []string{plain, readOnly, untagged, downloaded, outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{root, filepath.Dir(plain), plain, readOnly, roDir, link, outside} {
		setQuarantine(t, p)
	}

	// A quarantine the item really had (restored from its stored xattrs,
	// prompts/112) names the downloading app, not the Provider: it stays.
	const genuine = "0083;6ae00000;Safari;12345678-1234-1234-1234-123456789ABC"
	if err := unix.Lsetxattr(downloaded, quarantineXattr, []byte(genuine), 0); err != nil {
		t.Fatal(err)
	}

	// git writes objects 0444; removing an xattr from them needs write access.
	if err := os.Chmod(readOnly, 0o444); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { os.Chmod(roDir, 0o755) }) //nolint:errcheck

	if refused, err := stripSandboxQuarantine(root, "Provider"); err != nil || refused != 0 {
		t.Fatalf("stripSandboxQuarantine: refused=%d err=%v", refused, err)
	}

	for _, p := range []string{root, filepath.Dir(plain), plain, readOnly, roDir, link, untagged} {
		if hasQuarantine(t, p) {
			t.Errorf("%s still has %s", p, quarantineXattr)
		}
	}

	if !hasQuarantine(t, downloaded) {
		t.Errorf("%s lost a quarantine the Provider did not add", downloaded)
	}

	// The symlink was not followed: its target outside the tree keeps its tag.
	if !hasQuarantine(t, outside) {
		t.Errorf("symlink target %s lost its quarantine; the strip followed the link", outside)
	}

	// Modes are put back after the temporary owner-write.
	for p, want := range map[string]os.FileMode{readOnly: 0o444, roDir: 0o555} {
		if fi, err := os.Lstat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v (err %v), want %v", p, fi.Mode().Perm(), err, want)
		}
	}
}
