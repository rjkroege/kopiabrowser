package session

// Error-branch and previously-untested-op coverage for ops.go. Each test
// targets one specific gap identified via `go tool cover -func`: either a whole
// op nobody called (opRepoConnect, snapshot.list, snapshot.latest) or a single
// error branch inside an otherwise-covered op. Where the real P0 fixture repo
// can't provoke a failure cheaply (a missing manifest, a corrupt base child, a
// backend outage), these use fakeRepo directly — including the failList /
// failCreateSnapshot injection points added to fakeRepo for this purpose.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob/filesystem"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// ------------------------------------------------------------ repo.connect

// initFSStorage creates a fresh, empty filesystem-backed kopia repository
// (storage only — no config written) and returns its path and password, so
// opRepoConnect's own config-writing/connect path can be exercised against it.
func initFSStorage(t *testing.T) (storagePath, password string) {
	t.Helper()

	ctx := t.Context()
	storagePath = filepath.Join(t.TempDir(), "repo")
	password = "connect-test-pw"

	st, err := filesystem.New(ctx, &filesystem.Options{Path: storagePath}, true)
	if err != nil {
		t.Fatalf("filesystem.New: %v", err)
	}

	if err := repo.Initialize(ctx, st, nil, password); err != nil {
		t.Fatalf("repo.Initialize: %v", err)
	}

	return storagePath, password
}

func TestOpRepoConnect(t *testing.T) {
	storagePath, password := initFSStorage(t)
	m := NewManager()

	t.Run("success", func(t *testing.T) {
		cfg := filepath.Join(t.TempDir(), "config")

		call(t, m, map[string]any{
			"op": "repo.connect",
			"args": map[string]any{
				"configPath":  cfg,
				"password":    password,
				"storageType": "filesystem",
				"storagePath": storagePath,
			},
		})

		if _, err := os.Stat(cfg); err != nil {
			t.Fatalf("repo.connect did not write a config: %v", err)
		}

		// The written config actually connects.
		if _, err := gokopiafp.OpenRepository(t.Context(), cfg, password); err != nil {
			t.Fatalf("opening repo via the written config: %v", err)
		}
	})

	t.Run("unsupported storage type", func(t *testing.T) {
		callExpectError(t, m, map[string]any{
			"op":   "repo.connect",
			"args": map[string]any{"storageType": "s3"},
		}, CodeUnimplemented)
	})

	t.Run("malformed args", func(t *testing.T) {
		callExpectError(t, m, map[string]any{
			"op":   "repo.connect",
			"args": "not-an-object",
		}, CodeInvalidRequest)
	})

	t.Run("bad storage path", func(t *testing.T) {
		callExpectError(t, m, map[string]any{
			"op": "repo.connect",
			"args": map[string]any{
				"configPath":  filepath.Join(t.TempDir(), "config"),
				"password":    password,
				"storageType": "filesystem",
				"storagePath": filepath.Join(t.TempDir(), "does-not-exist"),
			},
		}, CodeOpFailed)
	})

	t.Run("wrong password", func(t *testing.T) {
		callExpectError(t, m, map[string]any{
			"op": "repo.connect",
			"args": map[string]any{
				"configPath":  filepath.Join(t.TempDir(), "config"),
				"password":    "definitely-not-it",
				"storageType": "filesystem",
				"storagePath": storagePath,
			},
		}, CodeOpFailed)
	})
}

// ---------------------------------------------------------- snapshot.{list,latest}

func TestOpSnapshotListAndLatest(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	res := call(t, m, map[string]any{"op": "snapshot.list", "handle": handle, "args": map[string]any{}})

	var listed struct {
		Manifests []manifestOut `json:"manifests"`
	}

	if err := json.Unmarshal(res, &listed); err != nil {
		t.Fatal(err)
	}

	if len(listed.Manifests) < 3 {
		t.Fatalf("snapshot.list returned %d manifests, want >= 3 (mkrepo.sh takes 3)", len(listed.Manifests))
	}

	for _, mf := range listed.Manifests {
		if mf.ID == "" || mf.Source != testSource || mf.StartTime.IsZero() {
			t.Errorf("manifest entry looks wrong: %+v", mf)
		}
		// testSource's fixture manifests are all directory-rooted (prompts/061:
		// rootType lets Swift tell a file-rooted source apart without a failed
		// ReadDir).
		if mf.RootType != "d" {
			t.Errorf("manifest %s rootType = %q, want \"d\"", mf.ID, mf.RootType)
		}
	}

	latestRes := call(t, m, map[string]any{"op": "snapshot.latest", "handle": handle, "args": map[string]any{}})

	var latest struct {
		Manifest manifestOut `json:"manifest"`
	}

	if err := json.Unmarshal(latestRes, &latest); err != nil {
		t.Fatal(err)
	}

	if latest.Manifest.ID == "" || latest.Manifest.Source != testSource {
		t.Errorf("snapshot.latest result looks wrong: %+v", latest.Manifest)
	}
	if latest.Manifest.RootType != "d" {
		t.Errorf("snapshot.latest rootType = %q, want \"d\"", latest.Manifest.RootType)
	}

	// explicit source arg (sourceArg's non-fallback branch); an unknown source
	// filters to an empty list rather than erroring.
	emptyRes := call(t, m, map[string]any{
		"op": "snapshot.list", "handle": handle,
		"args": map[string]any{"source": "nobody@nowhere:/nothing"},
	})

	var empty struct {
		Manifests []manifestOut `json:"manifests"`
	}

	if err := json.Unmarshal(emptyRes, &empty); err != nil {
		t.Fatal(err)
	}

	if len(empty.Manifests) != 0 {
		t.Errorf("snapshot.list with unknown source returned %d manifests, want 0", len(empty.Manifests))
	}
}

// TestOpRepoSourcesReportsRootType covers prompts/061's rootType field on
// repo.sources — the picker's discovery listing needs this to recognize a
// file-rooted source without a session even being open yet.
func TestOpRepoSourcesReportsRootType(t *testing.T) {
	m := NewManager()

	res := call(t, m, map[string]any{
		"op": "repo.sources",
		"args": map[string]any{"configPath": testConfig, "password": testPassword},
	})

	var listed struct {
		Sources []struct {
			Source         string    `json:"source"`
			LatestSnapshot time.Time `json:"latestSnapshot"`
			RootType       string    `json:"rootType"`
		} `json:"sources"`
	}

	if err := json.Unmarshal(res, &listed); err != nil {
		t.Fatal(err)
	}

	found := false

	for _, src := range listed.Sources {
		if src.Source != testSource {
			continue
		}

		found = true

		if src.RootType != "d" {
			t.Errorf("source %s rootType = %q, want \"d\"", src.Source, src.RootType)
		}
	}

	if !found {
		t.Fatalf("repo.sources didn't list %s: %+v", testSource, listed.Sources)
	}
}

// TestOpSnapshotListLatestError drives the ListSnapshotManifests/LatestSnapshot
// failure branches of snapshot.list and snapshot.latest via fakeRepo — a real
// backend never fails these calls in the test fixture, so there is no way to
// reach these branches without a fake.
func TestOpSnapshotListLatestError(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	fake.mu.Lock()
	fake.failList = errors.New("simulated backend outage")
	fake.mu.Unlock()

	callExpectError(t, m, map[string]any{
		"op": "snapshot.list", "handle": handle, "args": map[string]any{},
	}, CodeOpFailed)

	callExpectError(t, m, map[string]any{
		"op": "snapshot.latest", "handle": handle, "args": map[string]any{},
	}, CodeOpFailed)
}

// -------------------------------------------------------------- repo.validate

func TestOpRepoValidateInvalidArgs(t *testing.T) {
	m := NewManager()

	callExpectError(t, m, map[string]any{
		"op":   "repo.validate",
		"args": map[string]any{"password": testPassword}, // missing configPath
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op":   "repo.validate",
		"args": "not-an-object",
	}, CodeInvalidRequest)
}

// TestOpRepoValidateNoSnapshotsAtAll covers the "this repository contains no
// snapshots at all" diagnostic branch: a freshly initialized, never-snapshotted
// repository, validated against a source that (necessarily) has no snapshot.
func TestOpRepoValidateNoSnapshotsAtAll(t *testing.T) {
	storagePath, password := initFSStorage(t)
	m := NewManager()

	cfg := filepath.Join(t.TempDir(), "config")

	call(t, m, map[string]any{
		"op": "repo.connect",
		"args": map[string]any{
			"configPath":  cfg,
			"password":    password,
			"storageType": "filesystem",
			"storagePath": storagePath,
		},
	})

	callExpectError(t, m, map[string]any{
		"op": "repo.validate",
		"args": map[string]any{
			"configPath": cfg,
			"password":   password,
			"source":     "nobody@nowhere:/nothing",
		},
	}, CodeOpFailed)
}

// ------------------------------------------------------------- item.get / dir.enumerate

func TestOpItemGetErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	callExpectError(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{},
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item"},
	}, CodeNotFound)
}

func TestOpDirEnumerateErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	callExpectError(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{},
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item"},
	}, CodeNotFound)

	// A file or a symlink is a document, which fileproviderd may also open an
	// enumerator on (prompts/150): it lists nothing, and is no error.
	for _, name := range []string{"README.txt", "link-to-readme"} {
		var out struct {
			Items []Item `json:"items"`
		}

		mustUnmarshal(t, call(t, m, map[string]any{
			"op": "dir.enumerate", "handle": handle,
			"args": map[string]any{"itemID": root[name].ID},
		}), &out)

		if out.Items == nil || len(out.Items) != 0 {
			t.Errorf("dir.enumerate %s = %+v, want an empty items list", name, out.Items)
		}
	}

	// A tombstoned item is gone as far as dir.enumerate is concerned.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": root["empty.txt"].ID},
	})

	callExpectError(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{"itemID": root["empty.txt"].ID},
	}, CodeNotFound)
}

// TestOpDirEnumerateBaseFaults drives the base-child fault-in error branches
// (ReadDir failure, undecodable child JSON, a child DirEntry Register rejects)
// against fakeRepo, which lets the test corrupt the underlying object store
// directly instead of waiting for a real backend to fail.
func TestOpDirEnumerateBaseFaults(t *testing.T) {
	t.Run("base ReadDir fails", func(t *testing.T) {
		m := NewManager()
		handle, fake := newFakeSession(t, m)

		rootOID := mintOID('d', nil)

		fake.mu.Lock()
		delete(fake.dirs, rootOID.String())
		fake.mu.Unlock()

		callExpectError(t, m, map[string]any{
			"op": "dir.enumerate", "handle": handle,
			"args": map[string]any{"itemID": "root"},
		}, CodeOpFailed)
	})

	t.Run("undecodable child", func(t *testing.T) {
		m := NewManager()
		handle, fake := newFakeSession(t, m)

		rootOID := mintOID('d', nil)

		fake.mu.Lock()
		fake.dirs[rootOID.String()] = [][]byte{[]byte("not valid json")}
		fake.mu.Unlock()

		callExpectError(t, m, map[string]any{
			"op": "dir.enumerate", "handle": handle,
			"args": map[string]any{"itemID": "root"},
		}, CodeOpFailed)
	})

	t.Run("child Register rejects a nameless entry", func(t *testing.T) {
		m := NewManager()
		handle, fake := newFakeSession(t, m)

		rootOID := mintOID('d', nil)

		nameless, err := gokopiafp.EncodeDirEntry(&snapshot.DirEntry{
			Name: "", Type: snapshot.EntryTypeFile, ObjectID: mintOID('f', []byte("nameless")),
		})
		if err != nil {
			t.Fatal(err)
		}

		fake.mu.Lock()
		fake.dirs[rootOID.String()] = [][]byte{nameless}
		fake.mu.Unlock()

		callExpectError(t, m, map[string]any{
			"op": "dir.enumerate", "handle": handle,
			"args": map[string]any{"itemID": "root"},
		}, CodeOpFailed)
	})
}

// -------------------------------------------------------------------- repo.poll

func TestOpRepoPollError(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	fake.mu.Lock()
	fake.failList = errors.New("simulated backend outage")
	fake.mu.Unlock()

	callExpectError(t, m, map[string]any{
		"op": "repo.poll", "handle": handle,
	}, CodeOpFailed)
}

// ---------------------------------------------------------------- snapshot.create

func TestOpSnapshotCreateError(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	fake.mu.Lock()
	fake.failCreateSnapshot = errors.New("simulated upload failure")
	fake.mu.Unlock()

	callExpectError(t, m, map[string]any{
		"op": "snapshot.create", "handle": handle,
	}, CodeOpFailed)
}

// -------------------------------------------------------------------- item.create

func TestOpItemCreateErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root"}, // missing name
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "bad-content.txt", "type": "f", "contentPath": "/no/such/path"},
	}, CodeOpFailed)

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "weird.thing", "type": "x"},
	}, CodeInvalidRequest)
}

// -------------------------------------------------------------------- item.modify

func TestOpItemModifyErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{}, // missing itemID
	}, CodeInvalidRequest)

	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item", "newName": "x"},
	}, CodeNotFound)

	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": "/no/such/path"},
	}, CodeOpFailed)

	// Moving under a file never succeeds: a permanent CodeRefused, not the
	// generic CodeOpFailed (prompts/153). Renaming onto an existing sibling's
	// name parks that sibling instead of failing (prompts/158,
	// TestOpItemModifyRenameOntoHeldNameParksTheHolder).
	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "newParentID": root["empty.txt"].ID},
	}, CodeRefused)

	// Content on a directory item: UpdateContent's "not a file" branch. Give it
	// a real, openable file so the failure is UpdateContent's type check, not
	// the earlier os.Open error already covered above.
	tmp := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(tmp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["docs"].ID, "contentPath": tmp},
	}, CodeOpFailed)
}

// -------------------------------------------------------------------- item.delete

func TestOpItemDeleteErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	callExpectError(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{}, // missing itemID
	}, CodeInvalidRequest)

	// An unknown item is a success, not an error (deleteItem header;
	// prompts/148, TestDeleteUnknownItemReportsSuccess).
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item"},
	})

	// A directory with a local child can't be deleted out from under it.
	res := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "nonempty-dir", "type": "d"},
	})

	var created struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": created.Item.ID, "name": "child.txt", "type": "d"},
	})

	// Distinct from generic op-failed: the framework maps this to a permanent
	// NSFileProviderError.directoryNotEmpty rather than a transient one, so it
	// must ride its own code (prompts/runbook.md, the "pi-game-boy" incident).
	callExpectError(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID},
	}, CodeNotEmpty)
}

// TestOpItemCreateAlreadyExistsCode verifies a name-collision create is
// reported as CodeAlreadyExists, not the generic CodeOpFailed — Swift maps it
// to the permanent NSFileProviderError.filenameCollision rather than the
// op-failed default (.serverUnreachable), which would otherwise tell
// fileproviderd to retry a request that can never succeed unchanged.
func TestOpItemCreateAlreadyExistsCode(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "dup", "type": "d"},
	})

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "dup", "type": "d"},
	}, CodeAlreadyExists)
}

// TestOpItemModifyRenameOntoHeldNameParksTheHolder: the rename path no
// longer answers CodeAlreadyExists. fileproviderd never resolved that
// rejection for a coalesced swap and retried it forever (prompts/158), so,
// per decision 23, the holder is parked under a hidden temporary name and the
// rename succeeds.
func TestOpItemModifyRenameOntoHeldNameParksTheHolder(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	taken := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "taken", "type": "d"},
	}))

	res := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "mover", "type": "d"},
	})

	var created struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	moved := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID, "newName": "taken"},
	}))

	if moved.Name != "taken" {
		t.Errorf("renamed item is %q, want taken", moved.Name)
	}

	holder := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": taken.ID}}))
	if !strings.HasPrefix(holder.Name, store.ParkedNamePrefix) {
		t.Errorf("former holder is %q, want a parked %q name", holder.Name, store.ParkedNamePrefix)
	}
}

// TestOpItemDeleteRecursive is the op-level regression for the
// "pi-game-boy" incident: fileproviderd asks us to delete a directory with
// registered children and expects recursive semantics
// (NSFileProviderDeleteItemOptions.recursive), not an outright rejection.
func TestOpItemDeleteRecursive(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	res := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "recursive-dir", "type": "d"},
	})

	var created struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	childRes := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": created.Item.ID, "name": "child.txt", "type": "d"},
	})

	var child struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(childRes, &child); err != nil {
		t.Fatal(err)
	}

	// Without recursive, still rejected (regression guard for the non-recursive path).
	callExpectError(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID},
	}, CodeNotEmpty)

	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID, "recursive": true},
	})

	callExpectError(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID},
	}, CodeNotFound)

	callExpectError(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": child.Item.ID},
	}, CodeNotFound)
}

// TestWriteOpEventsClassifyNewVsDuplicate backs the backlogserver dashboard's
// 2026-09-14 write-volume split (prompts/090): a genuinely new item.create
// must log outcome "new", and a name-collision retry of the identical
// request — exactly what fileproviderd does at scale while re-proposing
// already-materialized items during a reconciliation replay (prompts/088)
// — must log outcome "duplicate", not silently share the same bucket.
func TestWriteOpEventsClassifyNewVsDuplicate(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	buf := captureStatsLog(t)

	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "dup", "type": "d"},
	})

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "dup", "type": "d"},
	}, CodeAlreadyExists)

	log := buf.Snapshot().String()

	if got := strings.Count(log, `"op":"item.create","outcome":"new"`); got != 1 {
		t.Errorf(`item.create outcome:new events = %d, want 1; log:%s`, got, log)
	}

	if got := strings.Count(log, `"op":"item.create","outcome":"duplicate"`); got != 1 {
		t.Errorf(`item.create outcome:duplicate events = %d, want 1; log:%s`, got, log)
	}
}

// TestWriteOpEventModifyRenameOntoHeldNameIsNew is
// TestWriteOpEventsClassifyNewVsDuplicate's counterpart for item.modify's
// rename path. A rename onto a held name now parks the holder and succeeds
// (prompts/158), so it is a "new" write, not a "duplicate".
func TestWriteOpEventModifyRenameOntoHeldNameIsNew(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "taken", "type": "d"},
	})

	res := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "mover", "type": "d"},
	})

	var created struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	buf := captureStatsLog(t)

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.Item.ID, "newName": "taken"},
	})

	log := buf.Snapshot().String()

	if got := strings.Count(log, `"op":"item.modify","outcome":"new"`); got != 1 {
		t.Errorf(`item.modify outcome:new events = %d, want 1; log:%s`, got, log)
	}
}
