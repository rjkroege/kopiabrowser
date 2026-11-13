package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/user"
	"path/filepath"

	"github.com/zalando/go-keyring"
)

// systemKopiaPassword looks up the password a pre-existing, already-connected
// system `kopia` CLI install persisted for configPath (prompts/028-kopia-paths-cli.md
// §12, phase 1). It reimplements just the read side of kopia's default
// macOS strategy, Multiple{Keyring(), File()} — kopia/internal/passwordpersist
// itself is unimportable here: Go's internal/ visibility restricts it to
// importers under github.com/kopia/kopia/..., and gokopiafp is a separate
// module (same constraint §4 hit with kopia/internal/diff). This never
// writes, deletes, or prompts — kopia-paths stays read-only auth-wise.
func systemKopiaPassword(configPath string) (string, bool) {
	if pw, ok := keyringPassword(configPath); ok {
		return pw, true
	}

	return filePassword(configPath)
}

// keyringPassword mirrors passwordpersist_keyring.go's keyringStrategy.GetPassword.
func keyringPassword(configPath string) (string, bool) {
	pw, err := keyring.Get(keyringItemID(configPath), keyringUsername())
	if err != nil {
		return "", false
	}

	return pw, true
}

// keyringItemID reproduces passwordpersist_keyring.go's private getKeyringItemID
// exactly, so it resolves to the same Keychain item `kopia repository connect`
// already wrote for this configPath.
func keyringItemID(configPath string) string {
	sum := sha256.Sum256([]byte(configPath))

	return fmt.Sprintf("%s-%x", filepath.Base(configPath), sum[:8])
}

// keyringUsername reproduces passwordpersist_keyring.go's private
// keyringUsername for macOS; the original's Windows domain-prefix stripping
// is omitted since this tool only targets macOS (design.md).
func keyringUsername() string {
	u, err := user.Current()
	if err != nil {
		return "nobody"
	}

	return u.Username
}

// filePassword mirrors passwordpersist_file.go's filePasswordStorage.GetPassword:
// a base64-encoded password in "<configPath>.kopia-password", kopia's
// fallback strategy for platforms/configs with the keyring disabled.
func filePassword(configPath string) (string, bool) {
	b, err := os.ReadFile(configPath + ".kopia-password")
	if err != nil {
		return "", false
	}

	dec, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil {
		return "", false
	}

	return string(dec), true
}
