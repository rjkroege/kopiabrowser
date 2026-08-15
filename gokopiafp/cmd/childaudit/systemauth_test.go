package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestKeyringItemIDMatchesKopiaFormat(t *testing.T) {
	// Golden value independent of this reimplementation: sha256("/tmp/x/config")
	// truncated to 8 bytes, formatted exactly as
	// kopia/internal/passwordpersist's private getKeyringItemID does
	// (basename(configPath)-hex(sha256(configPath)[:8])) — so a Keychain item
	// a real `kopia repository connect` created for this configPath is found.
	got := keyringItemID("/tmp/x/config")
	want := "config-" + "b149f4199394df22" // sha256("/tmp/x/config")[:8], hex

	if got != want {
		t.Errorf("keyringItemID(%q) = %q, want %q", "/tmp/x/config", got, want)
	}
}

func TestKeyringItemIDVariesByPath(t *testing.T) {
	if keyringItemID("/a/config") == keyringItemID("/b/config") {
		t.Error("keyringItemID should differ for different config paths")
	}
}

func TestFilePasswordReadsBase64EncodedSidecar(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config")

	encoded := base64.StdEncoding.EncodeToString([]byte("hunter2"))
	if err := os.WriteFile(configPath+".kopia-password", []byte(encoded), 0o600); err != nil {
		t.Fatalf("writing sidecar: %v", err)
	}

	pw, ok := filePassword(configPath)
	if !ok || pw != "hunter2" {
		t.Errorf("filePassword() = (%q, %v), want (\"hunter2\", true)", pw, ok)
	}
}

func TestFilePasswordMissingSidecar(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config")

	if _, ok := filePassword(configPath); ok {
		t.Error("filePassword() = ok, want not-found for a config path with no sidecar")
	}
}

func TestSystemKopiaPasswordNoneConfigured(t *testing.T) {
	// A config path nothing has ever persisted credentials for (no Keychain
	// item, no sidecar file) must report not-found, not panic or hang.
	configPath := filepath.Join(t.TempDir(), "config")

	if _, ok := systemKopiaPassword(configPath); ok {
		t.Error("systemKopiaPassword() = ok, want not-found for an unconfigured config path")
	}
}
