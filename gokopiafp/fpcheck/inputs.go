package fpcheck

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// AppGroup is the extension's App Group container (store.bbolt lives under
// domains/<id>/store/, the logs under logs/).
const AppGroup = "L3UL39T9CD.org.liqui.kopiabrowser"

// ContainerDir is $HOME/Library/Group Containers/<AppGroup>.
func ContainerDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Group Containers", AppGroup)
}

// StorePath is the store.bbolt of domain id.
func StorePath(id string) string {
	return filepath.Join(ContainerDir(), "domains", id, "store", "store.bbolt")
}

// ReadStore clones store.bbolt (cp -c) and reads every record from the
// clone, read-only, with a lock timeout (a bbolt read-only open without
// one hangs against a live store; prompts/122).
func ReadStore(ctx context.Context, path, tmp string) (map[string]store.Record, error) {
	dir, err := os.MkdirTemp(tmp, "fpcheck-store-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck

	clone := filepath.Join(dir, "store.bbolt")
	if out, err := exec.CommandContext(ctx, "/bin/cp", "-c", path, clone).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("cp -c %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}

	db, err := bolt.Open(clone, 0o600, &bolt.Options{ReadOnly: true, Timeout: 3 * time.Second})
	if err != nil {
		return nil, err
	}
	defer db.Close() //nolint:errcheck

	recs := map[string]store.Record{}

	err = db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("items"))
		if b == nil {
			return errors.New("no items bucket")
		}

		return b.ForEach(func(k, v []byte) error {
			var rec store.Record
			if err := json.Unmarshal(v, &rec); err != nil {
				return fmt.Errorf("record %s: %w", k, err)
			}

			recs[rec.ID] = rec

			return nil
		})
	})

	return recs, err
}

// ReadNDJSON reads kvdump output (a prompts/080 capture's store.ndjson).
func ReadNDJSON(path string) (map[string]store.Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck

	return DecodeNDJSON(f)
}

// DecodeNDJSON decodes one store record per line.
func DecodeNDJSON(r io.Reader) (map[string]store.Record, error) {
	recs := map[string]store.Record{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)

	for sc.Scan() {
		if len(strings.TrimSpace(sc.Text())) == 0 {
			continue
		}

		var rec store.Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return nil, err
		}

		recs[rec.ID] = rec
	}

	return recs, sc.Err()
}

// IgnoredNames are files fileproviderd keeps out of FS_snapshot: on the
// host's moviez domain, at rest, the only walk entry without a row was a
// .DS_Store (2026-11-09).
var IgnoredNames = map[string]bool{".DS_Store": true}

// SplitIgnored separates the files fileproviderd never reconciles.
func SplitIgnored(entries []fswalk.Entry) (kept, ignored []fswalk.Entry) {
	kept = entries[:0:0]

	for _, e := range entries {
		if IgnoredNames[filepath.Base(e.Rel)] && e.Kind == 'f' {
			ignored = append(ignored, e)
		} else {
			kept = append(kept, e)
		}
	}

	return kept, ignored
}

// Walk walks mount with dataless materialization off, giving up after
// timeout. Errors on single items are returned, not fatal.
func Walk(mount string, timeout time.Duration) ([]fswalk.Entry, fswalk.Census, []error, error) {
	if err := fswalk.DatalessOff(); err != nil {
		return nil, fswalk.Census{}, nil, err
	}

	type result struct {
		e    []fswalk.Entry
		c    fswalk.Census
		errs []error
	}

	ch := make(chan result, 1)

	go func() {
		e, c, errs := fswalk.Walk(mount)
		ch <- result{e, c, errs}
	}()

	select {
	case res := <-ch:
		return res.e, res.c, res.errs, nil
	case <-time.After(timeout):
		return nil, fswalk.Census{}, nil, fmt.Errorf("walk timed out after %v", timeout)
	}
}
