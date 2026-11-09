// Package fpdb reads fileproviderd's private per-domain database, read-only,
// from a clone (prompts/080 "Results" W1 and W7, prompts/145).
//
// Rules, all from 080:
//   - Locate a domain's database by the xattr com.apple.file-provider-domain-id
//     on its instance directory; never guess (exactly one match or an error).
//   - Never open fileproviderd's own files: a WAL reader writes -shm next to
//     them. Clone db-wal, then db (cp -c, clonefile), into a private
//     directory, check the clone with PRAGMA quick_check, retry if
//     fileproviderd checkpointed between the two copies.
//   - On macOS 27 nearly all data sits in db-wal (db is 4 KB): a clone
//     without the WAL is empty.
//   - Query through /usr/bin/sqlite3 -readonly -json on the clone.
//   - Everything decoded is pinned to history.db_revision 202608311200.
package fpdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// ProviderID is the File Provider extension's bundle ID: the prefix of
// every domain's com.apple.file-provider-domain-id value.
const ProviderID = "org.liqui.kopiabrowser.provider"

// DomainXattr names the xattr fileproviderd puts on each instance directory
// and on the domain's CloudStorage folder.
const DomainXattr = "com.apple.file-provider-domain-id"

// KnownRevision is the only history.db_revision whose meaning 080 decoded
// (macOS 27.2).
const KnownRevision int64 = 202608311200

// SQLite is the sqlite3 binary used for every query.
var SQLite = "/usr/bin/sqlite3"

// ErrNotConnected is returned by Locate when no instance directory carries
// the domain's xattr.
var ErrNotConnected = errors.New("domain not connected (no fileproviderd instance directory carries its id)")

// FileProviderDir is ~/Library/Application Support/FileProvider.
func FileProviderDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, "Library", "Application Support", "FileProvider"), nil
}

// XattrValue is the xattr value fileproviderd writes for domainID.
func XattrValue(domainID string) string { return ProviderID + "/" + domainID }

// GetXattr reads one xattr of path (not following a final symlink), or ""
// with an error.
func GetXattr(path, name string) (string, error) {
	buf := make([]byte, 512)

	for {
		n, err := getxattr(path, name, buf)
		if errors.Is(err, syscall.ERANGE) {
			buf = make([]byte, len(buf)*4)
			continue
		}

		if err != nil {
			return "", err
		}

		return string(buf[:n]), nil
	}
}

// Locate returns the path of domainID's database file
// (<instance>/database/db). Exactly one instance directory must carry the
// domain's xattr: 0 is ErrNotConnected, more than one an error naming them.
func Locate(domainID string) (string, error) {
	dir, err := FileProviderDir()
	if err != nil {
		return "", err
	}

	return LocateIn(dir, domainID)
}

// LocateIn is Locate under an explicit FileProvider directory.
func LocateIn(fpDir, domainID string) (string, error) {
	entries, err := os.ReadDir(fpDir)
	if err != nil {
		return "", err
	}

	want := XattrValue(domainID)

	var matches []string

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		p := filepath.Join(fpDir, e.Name())

		v, err := GetXattr(p, DomainXattr)
		if err != nil || v != want {
			continue
		}

		matches = append(matches, p)
	}

	switch len(matches) {
	case 0:
		return "", fmt.Errorf("%s: %w", domainID, ErrNotConnected)
	case 1:
		return filepath.Join(matches[0], "database", "db"), nil
	default:
		sort.Strings(matches)
		return "", fmt.Errorf("%s: %d instance directories carry this domain id, refusing to guess: %s",
			domainID, len(matches), strings.Join(matches, ", "))
	}
}

// DB is a private clone of a fileproviderd database. Close removes it.
type DB struct {
	// Path is the clone's db file.
	Path string
	// Source is the database file it was cloned from.
	Source string
	// Taken is when the clone was made.
	Taken time.Time

	dir   string
	owned bool
}

// cloneAttempts is how many times Clone tries for a consistent copy.
const cloneAttempts = 5

// Clone copies dbPath's db-wal and then db (cp -c) into a new directory
// under parent ("" = the system temp directory), checks the copy with
// PRAGMA quick_check and retries up to 5 times. fileproviderd's own files
// are only ever read by cp.
func Clone(ctx context.Context, dbPath, parent string) (*DB, error) {
	dir, err := os.MkdirTemp(parent, "fpdb-")
	if err != nil {
		return nil, err
	}

	d := &DB{Path: filepath.Join(dir, "db"), Source: dbPath, dir: dir, owned: true}

	var lastErr error

	for try := 1; try <= cloneAttempts; try++ {
		for _, s := range []string{"", "-wal", "-shm"} {
			os.Remove(d.Path + s) //nolint:errcheck
		}

		d.Taken = time.Now()

		if lastErr = cloneFiles(ctx, dbPath, d.Path); lastErr == nil {
			lastErr = d.quickCheck(ctx)
		}

		if lastErr == nil {
			return d, nil
		}

		if ctx.Err() != nil {
			break
		}

		time.Sleep(200 * time.Millisecond)
	}

	d.Close() //nolint:errcheck

	return nil, fmt.Errorf("cloning %s: no consistent copy after %d tries: %w", dbPath, cloneAttempts, lastErr)
}

func cloneFiles(ctx context.Context, src, dst string) error {
	// The WAL first: whatever the WAL refers to is then in db, or still in
	// the WAL. Copying db first could pair an old db with a WAL that a
	// checkpoint has since reset.
	if _, err := os.Stat(src + "-wal"); err == nil {
		if err := cp(ctx, src+"-wal", dst+"-wal"); err != nil {
			return err
		}
	}

	return cp(ctx, src, dst)
}

func cp(ctx context.Context, src, dst string) error {
	out, err := exec.CommandContext(ctx, "/bin/cp", "-c", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp -c %s: %v: %s", src, err, bytes.TrimSpace(out))
	}

	return nil
}

func (d *DB) quickCheck(ctx context.Context) error {
	var rows []struct {
		QuickCheck string `json:"quick_check"`
	}

	if err := d.Query(ctx, "PRAGMA quick_check", &rows); err != nil {
		return err
	}

	if len(rows) != 1 || rows[0].QuickCheck != "ok" {
		return fmt.Errorf("quick_check: %+v", rows)
	}

	return nil
}

// Open uses an existing copy of a database (a capture, a fixture) without
// cloning it. Close leaves it in place.
func Open(path string) (*DB, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	return &DB{Path: path, Source: path, Taken: fi.ModTime()}, nil
}

// Close removes the clone.
func (d *DB) Close() error {
	if !d.owned || d.dir == "" {
		return nil
	}

	return os.RemoveAll(d.dir)
}

// Query runs sql on the clone with sqlite3 -readonly -json and decodes the
// rows into dst (a pointer to a slice). Blob columns come back as JSON
// strings; CAST them AS TEXT for identifiers.
func (d *DB) Query(ctx context.Context, sql string, dst any) error {
	cmd := exec.CommandContext(ctx, SQLite, "-readonly", "-json", d.Path, sql)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("sqlite3 %s: %v: %s", d.Path, err, bytes.TrimSpace(stderr.Bytes()))
	}

	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		out = []byte("[]")
	}

	// Several statements print several arrays; only single-statement
	// queries are supported.
	if err := json.Unmarshal(out, dst); err != nil {
		return fmt.Errorf("decoding sqlite3 output: %w", err)
	}

	return nil
}

// Revision is history.db_revision of the newest history row.
func (d *DB) Revision(ctx context.Context) (int64, error) {
	var rows []struct {
		Rev int64 `json:"db_revision"`
	}

	if err := d.Query(ctx, "SELECT db_revision FROM history ORDER BY timestamp DESC LIMIT 1", &rows); err != nil {
		return 0, err
	}

	if len(rows) == 0 {
		return 0, errors.New("history table is empty")
	}

	return rows[0].Rev, nil
}

// CheckRevision refuses a database whose revision isn't KnownRevision,
// unless force is set; then it returns a warning instead.
func (d *DB) CheckRevision(ctx context.Context, force bool) (warning string, err error) {
	rev, err := d.Revision(ctx)
	if err != nil {
		return "", err
	}

	if rev == KnownRevision {
		return "", nil
	}

	msg := fmt.Sprintf("database revision %d is not %d, the one prompts/080 decoded; its values may mean something else", rev, KnownRevision)
	if !force {
		return "", errors.New(msg + " (-force to read it anyway)")
	}

	return "warning: " + msg, nil
}
