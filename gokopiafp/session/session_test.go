package session

// Session-layer tests: drive the same op surface the C ABI exposes, against
// the P0 test repository (skipped with instructions when absent).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testRepoDir  = "/tmp/kopiabrowser-testrepo"
	testConfig   = testRepoDir + "/config"
	testPassword = "test-password"
	testSource   = "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source"
)

type response struct {
	Result json.RawMessage `json:"result"`
	Error  *errorBody      `json:"error"`
}

func call(t *testing.T, m *Manager, req map[string]any) json.RawMessage {
	t.Helper()

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	var resp response
	if err := json.Unmarshal(m.Call(data), &resp); err != nil {
		t.Fatalf("decoding response: %v", err)
	}

	if resp.Error != nil {
		t.Fatalf("op %v failed: %s: %s", req["op"], resp.Error.Code, resp.Error.Message)
	}

	return resp.Result
}

func callExpectError(t *testing.T, m *Manager, req map[string]any, wantCode string) {
	t.Helper()

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	var resp response
	if err := json.Unmarshal(m.Call(data), &resp); err != nil {
		t.Fatalf("decoding response: %v", err)
	}

	if resp.Error == nil {
		t.Fatalf("op %v succeeded, want error %s", req["op"], wantCode)
	}

	if resp.Error.Code != wantCode {
		t.Fatalf("op %v error code = %s (%s), want %s", req["op"], resp.Error.Code, resp.Error.Message, wantCode)
	}
}

func openSession(t *testing.T, m *Manager, readOnly bool) uint64 {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig,
			"password":   testPassword,
			"source":     testSource,
			"stateDir":   t.TempDir(),
			"readOnly":   readOnly,
		},
	})

	var out struct {
		Handle       uint64 `json:"handle"`
		Root         Item   `json:"root"`
		BaseManifest string `json:"baseManifest"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if out.Root.ID != "root" || out.Root.Type != "d" || out.BaseManifest == "" {
		t.Fatalf("repo.open result unexpected: %+v", out)
	}

	// Neutralize the auto-snapshot debounce so close-flush can't snapshot the
	// shared fixture source. Tests that exercise the debounce install their own
	// (see retargetSession), pointed at a throwaway source.
	if s, ok := m.session(out.Handle); ok {
		s.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))
	}

	t.Cleanup(func() {
		data, _ := json.Marshal(map[string]any{"op": "repo.close", "handle": out.Handle}) //nolint:errcheck
		m.Call(data)
	})

	return out.Handle
}

func enumerate(t *testing.T, m *Manager, handle uint64, itemID string) map[string]Item {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	})

	var out struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	byName := map[string]Item{}
	for _, it := range out.Items {
		byName[it.Name] = it
	}

	return byName
}

func TestOpenEnumerateReadClose(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	root := enumerate(t, m, handle, "root")

	for _, name := range []string{"README.txt", "media", "docs", "code", "link-to-readme"} {
		if _, ok := root[name]; !ok {
			t.Errorf("root enumeration missing %q", name)
		}
	}

	if root["link-to-readme"].Type != "s" {
		t.Errorf("link-to-readme type = %q, want s", root["link-to-readme"].Type)
	}

	// stable IDs: enumerating again returns the same IDs
	again := enumerate(t, m, handle, "root")
	if again["README.txt"].ID != root["README.txt"].ID {
		t.Error("item IDs not stable across enumerations")
	}

	// item.get round-trips
	res := call(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID},
	})

	var got struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &got); err != nil {
		t.Fatal(err)
	}

	// clean items carry the kopia object ID as version (files are bare hex,
	// directories are k-prefixed) — never a "local:" placeholder version
	if got.Item.Name != "README.txt" || got.Item.Version == "" || strings.HasPrefix(got.Item.Version, "local:") {
		t.Errorf("item.get = %+v, want README.txt with kopia object version", got.Item)
	}

	// Read: whole file matches the on-disk fixture
	want, err := os.ReadFile(testRepoDir + "/source/README.txt")
	if err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, len(want)+16)

	n := m.Read(handle, root["README.txt"].ID, 0, buf)
	if n != int64(len(want)) || string(buf[:n]) != string(want) {
		t.Errorf("Read = %d bytes %q, want %d bytes", n, buf[:max(n, 0)], len(want))
	}

	// Read error paths
	if n := m.Read(handle, "no-such-item", 0, buf); n != ReadErrNotFound {
		t.Errorf("Read(bad item) = %d, want %d", n, ReadErrNotFound)
	}

	if n := m.Read(999, root["README.txt"].ID, 0, buf); n != ReadErrBadHandle {
		t.Errorf("Read(bad handle) = %d, want %d", n, ReadErrBadHandle)
	}

	if n := m.Read(handle, "root", 0, buf); n != ReadErrNotFile {
		t.Errorf("Read(directory) = %d, want %d", n, ReadErrNotFile)
	}
}

func TestRangedReadThroughSession(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	media := enumerate(t, m, handle, enumerate(t, m, handle, "root")["media"].ID)

	big := media["bigasset.bin"]
	if big.Size != 64<<20 {
		t.Fatalf("bigasset size = %d, want %d", big.Size, 64<<20)
	}

	ref, err := os.ReadFile(testRepoDir + "/source/media/bigasset.bin")
	if err != nil {
		t.Fatal(err)
	}

	const (
		offset = 1<<20 + 7
		length = 64 << 10
	)

	buf := make([]byte, length)

	if n := m.Read(handle, big.ID, offset, buf); n != length {
		t.Fatalf("ranged Read = %d, want %d", n, length)
	}

	if string(buf) != string(ref[offset:offset+length]) {
		t.Error("ranged read content mismatch")
	}
}

func TestWriteOpsAndSnapshot(t *testing.T) {
	m := NewManager()

	var events []string

	m.SetEventSink(func(j string) { events = append(events, j) })

	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	// modify content via a temp file (the FFI contract: bytes travel by path)
	tmp := filepath.Join(t.TempDir(), "new-readme")
	newContent := "rewritten via session\n"

	if err := os.WriteFile(tmp, []byte(newContent), 0o644); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	// dirty read serves the delta content
	buf := make([]byte, 128)

	n := m.Read(handle, root["README.txt"].ID, 0, buf)
	if string(buf[:max(n, 0)]) != newContent {
		t.Errorf("dirty read = %q, want %q", buf[:max(n, 0)], newContent)
	}

	// create dir + file, delete a file, rename another
	res := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "sessiondir", "type": "d"},
	})

	var created struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": created.Item.ID, "name": "inner.txt", "type": "f", "contentPath": tmp},
	})

	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": root["empty.txt"].ID},
	})

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["link-to-readme"].ID, "newName": "renamed-link"},
	})

	// snapshot under a throwaway source so the fixture stays untouched;
	// retarget the session source for this test via snapshot ops default
	// (session source is fixed, so snapshot.create uses it — use a fresh
	// manager+session per-source instead: here we accept a new snapshot of
	// the fixture source would pollute it, so use snapshot.create against
	// a unique source by reopening) — instead, verify snapshot.create via
	// its own scoped session below.
	listing := enumerate(t, m, handle, "root")

	if _, ok := listing["empty.txt"]; ok {
		t.Error("deleted empty.txt still enumerated")
	}

	if _, ok := listing["renamed-link"]; !ok {
		t.Error("renamed-link missing from enumeration")
	}

	if _, ok := listing["sessiondir"]; !ok {
		t.Error("created sessiondir missing from enumeration")
	}

	if !listing["README.txt"].Dirty || !strings.HasPrefix(listing["README.txt"].Version, "local:") {
		t.Errorf("modified README.txt not dirty/local in listing: %+v", listing["README.txt"])
	}

	_ = events
}

// TestSnapshotCreateViaSession drives snapshot.create through the op layer
// against a throwaway source and checks the completion event fires.
func TestSnapshotCreateViaSession(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()

	eventCh := make(chan string, 4)

	m.SetEventSink(func(j string) { eventCh <- j })

	// open against the fixture source (hydration base)…
	handle := openSession(t, m, false)

	// …but snapshot under a unique source: patch the session directly since
	// the FFI keeps source fixed per domain (P4 wires one session per domain).
	uniq := fmt.Sprintf("test@kopiabrowser:/p3/%s-%d", t.Name(), time.Now().UnixNano())
	s, _ := m.session(handle)
	s.source = uniq

	root := enumerate(t, m, handle, "root")

	tmp := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(tmp, []byte("session snapshot content\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	res := call(t, m, map[string]any{
		"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "session-test"},
	})

	var out struct {
		Manifest manifestOut `json:"manifest"`
		Counters struct {
			CleanFileOpens int64 `json:"CleanFileOpens"`
			DirtyFileOpens int64 `json:"DirtyFileOpens"`
		} `json:"counters"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if out.Manifest.Source != uniq || out.Manifest.ID == "" {
		t.Errorf("snapshot manifest = %+v, want source %q", out.Manifest, uniq)
	}

	if out.Counters.CleanFileOpens != 0 || out.Counters.DirtyFileOpens != 1 {
		t.Errorf("counters = %+v, want 0 clean / 1 dirty", out.Counters)
	}

	select {
	case ev := <-eventCh:
		if !strings.Contains(ev, `"kind":"snapshot.completed"`) || !strings.Contains(ev, out.Manifest.ID) {
			t.Errorf("event = %q, want snapshot.completed with manifest ID", ev)
		}
	case <-time.After(time.Second):
		t.Error("no snapshot.completed event")
	}

	// after commit the item is clean and Read serves the repo content
	listing := enumerate(t, m, handle, "root")
	if listing["README.txt"].Dirty {
		t.Error("README.txt still dirty after snapshot")
	}

	buf := make([]byte, 64)

	n := m.Read(handle, root["README.txt"].ID, 0, buf)
	if string(buf[:max(n, 0)]) != "session snapshot content\n" {
		t.Errorf("post-snapshot read = %q", buf[:max(n, 0)])
	}
}

func TestReadOnlyModeRejectsMutations(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, true)
	root := enumerate(t, m, handle, "root")

	callExpectError(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID},
	}, CodeReadOnly)

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "x", "type": "d"},
	}, CodeReadOnly)

	callExpectError(t, m, map[string]any{
		"op": "snapshot.create", "handle": handle, "args": map[string]any{},
	}, CodeReadOnly)
}

func TestErrorEnvelopes(t *testing.T) {
	m := NewManager()

	callExpectError(t, m, map[string]any{"op": "no.such.op"}, CodeUnknownOp)
	callExpectError(t, m, map[string]any{"op": "item.get", "handle": 42, "args": map[string]any{"itemID": "x"}}, CodeBadHandle)
	callExpectError(t, m, map[string]any{"op": "changes.since"}, CodeUnimplemented)

	if !json.Valid(m.Call([]byte("not json"))) {
		t.Error("response to malformed request is not valid JSON")
	}
}

func TestStatePersistsAcrossReopen(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()
	stateDir := t.TempDir()

	open := func() uint64 {
		res := call(t, m, map[string]any{
			"op": "repo.open",
			"args": map[string]any{
				"configPath": testConfig, "password": testPassword,
				"source": testSource, "stateDir": stateDir,
			},
		})

		var out struct {
			Handle uint64 `json:"handle"`
		}

		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}

		return out.Handle
	}

	h1 := open()
	root := enumerate(t, m, h1, "root")
	readmeID := root["README.txt"].ID

	call(t, m, map[string]any{"op": "repo.close", "handle": h1})

	h2 := open()
	defer call(t, m, map[string]any{"op": "repo.close", "handle": h2})

	// same state dir ⇒ same item IDs (FileProvider stability contract)
	root2 := enumerate(t, m, h2, "root")
	if root2["README.txt"].ID != readmeID {
		t.Errorf("item ID changed across reopen: %q → %q", readmeID, root2["README.txt"].ID)
	}
}
