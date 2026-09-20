package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setLogPath records the stamped revision as the first line of the durable
// log, so a running extension's Go archive can be identified from its log.
func TestSetLogPathRecordsRevision(t *testing.T) {
	old := revision
	revision = "abc123def456-dirty"
	t.Cleanup(func() { revision = old; log.SetOutput(os.Stderr) })

	path := filepath.Join(t.TempDir(), "ext.log")
	setLogPath(path)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(b), "go archive revision abc123def456-dirty") {
		t.Fatalf("log missing revision line: %q", b)
	}
}
