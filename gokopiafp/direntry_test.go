package gokopiafp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/fs/localfs"
	"github.com/kopia/kopia/snapshot"
)

// TestPlaceholderByteCompatibility asserts that EncodeDirEntry produces the
// exact bytes kopia's shallow restore writes into `.kopia-entry` placeholder
// files, and that DecodeDirEntry reads them back — using the subtree's own
// placeholder writer as the reference implementation.
func TestPlaceholderByteCompatibility(t *testing.T) {
	de := &snapshot.DirEntry{
		Name:        "fixture.bin",
		Type:        snapshot.EntryTypeFile,
		Permissions: 0o644,
		FileSize:    12345,
		ModTime:     fs.UTCTimestampFromTime(time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)),
		UserID:      501,
		GroupID:     20,
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "fixture.bin")

	placeholderPath, err := localfs.WriteShallowPlaceholder(target, de)
	if err != nil {
		t.Fatalf("WriteShallowPlaceholder: %v", err)
	}

	reference, err := os.ReadFile(placeholderPath)
	if err != nil {
		t.Fatalf("reading placeholder: %v", err)
	}

	ours, err := EncodeDirEntry(de)
	if err != nil {
		t.Fatalf("EncodeDirEntry: %v", err)
	}

	if !bytes.Equal(ours, reference) {
		t.Errorf("EncodeDirEntry not byte-compatible:\n ours: %q\n ref:  %q", ours, reference)
	}

	decoded, err := DecodeDirEntry(reference)
	if err != nil {
		t.Fatalf("DecodeDirEntry(placeholder bytes): %v", err)
	}

	if *decoded != *de {
		t.Errorf("round-trip mismatch:\n got:  %+v\n want: %+v", decoded, de)
	}
}
