package session

// prompts/112: item.create and item.modify carry xattrs and mode, and every
// item the op layer returns reports the effective ones.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

func itemFrom(t *testing.T, res json.RawMessage) Item {
	t.Helper()

	var out struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Item
}

func TestItemOpsCarryXattrsAndMode(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	readme := root["README.txt"]
	if readme.Mode != 0o644 {
		t.Errorf("README.txt mode from the snapshot = %#o; want 0644", readme.Mode)
	}

	const tagName = "com.apple.metadata:_kMDItemUserTags"

	// item.modify with xattrs and a mode, no content. Values are base64 on the
	// FFI ("cmVk" is "red").
	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "xattrs": map[string]string{tagName: "cmVk"}, "mode": 0o755},
	}))

	if got.Mode != 0o755 || string(got.Xattrs[tagName]) != "red" || got.Version != readme.Version {
		t.Errorf("modified item: mode=%#o xattrs=%v version=%q; want 0755, the tag, and the unchanged content version %q",
			got.Mode, got.Xattrs, got.Version, readme.Version)
	}

	got = itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": readme.ID}}))
	if got.Mode != 0o755 || string(got.Xattrs[tagName]) != "red" {
		t.Errorf("item.get after modify: mode=%#o xattrs=%v", got.Mode, got.Xattrs)
	}

	// An empty xattrs object clears them; an absent one leaves them alone.
	got = itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "mode": 0o700},
	}))

	if got.Mode != 0o700 || string(got.Xattrs[tagName]) != "red" {
		t.Errorf("modify without xattrs: mode=%#o xattrs=%v; want the tag kept", got.Mode, got.Xattrs)
	}

	got = itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "xattrs": map[string]string{}},
	}))

	if len(got.Xattrs) != 0 {
		t.Errorf("modify with empty xattrs left %v", got.Xattrs)
	}

	// item.create with a mode and xattrs.
	tmp := writeTemp(t, "#!/bin/sh\n")
	got = itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "run.sh", "type": "f", "contentPath": tmp,
			"mode": 0o755, "xattrs": map[string]string{"org.liqui.test": "dg=="},
		},
	}))

	if got.Mode != 0o755 || string(got.Xattrs["org.liqui.test"]) != "v" {
		t.Errorf("created item: mode=%#o xattrs=%v", got.Mode, got.Xattrs)
	}
}

// FileProvider's fileSystemFlags carry only the owner's bits (prompts/111):
// a modify keeps the stored group/other bits, a create derives them.
func TestItemOpsUserMode(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	// chmod u+x on a 0644 file: group and other are zeroed (prompts/117).
	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "userMode": 0o700},
	}))

	if got.Mode != 0o700 {
		t.Errorf("u+x on 0644 gave %#o; want 0700", got.Mode)
	}

	for _, tc := range []struct {
		name, typ string
		user      uint32
		want      uint32
	}{
		{"plain.txt", "f", 0o600, 0o644},
		{"tool.sh", "f", 0o700, 0o755},
		{"private.txt", "f", 0o200, 0o200},
		{"newdir", "d", 0o700, 0o755},
	} {
		args := map[string]any{"parentID": "root", "name": tc.name, "type": tc.typ, "userMode": tc.user}
		if tc.typ == "f" {
			args["contentPath"] = writeTemp(t, tc.name)
		}

		got := itemFrom(t, call(t, m, map[string]any{"op": "item.create", "handle": handle, "args": args}))
		if got.Mode != tc.want {
			t.Errorf("create %s with user bits %#o gave %#o; want %#o", tc.name, tc.user, got.Mode, tc.want)
		}
	}
}

// The fixture's meta/ tree (tools/mkrepo.sh) carries an xattr, a Finder tag,
// an executable and a .nib with FinderInfo: dir.enumerate reports them, and a
// snapshot after an unrelated edit keeps every one of them in kopia.
func TestFixtureMetadataSurvivesSnapshot(t *testing.T) {
	m := NewManager()

	events := make(chan string, 8)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	meta, ok := root["meta"]
	if !ok {
		t.Skip("fixture has no meta/ tree; rebuild it with tools/rmrepo.sh && tools/mkrepo.sh")
	}

	kids := enumerate(t, m, handle, meta.ID)

	if kids["run.sh"].Mode != 0o755 {
		t.Errorf("run.sh mode = %#o; want 0755", kids["run.sh"].Mode)
	}

	if string(kids["xattr.txt"].Xattrs["org.example.fixture"]) != "fixture value" {
		t.Errorf("xattr.txt xattrs = %v", kids["xattr.txt"].Xattrs)
	}

	if len(kids["tagged.txt"].Xattrs["com.apple.metadata:_kMDItemUserTags"]) == 0 {
		t.Errorf("tagged.txt has no tag xattr: %v", kids["tagged.txt"].Xattrs)
	}

	lproj := enumerate(t, m, handle, kids["English.lproj"].ID)
	if len(lproj["MainMenu.nib"].Xattrs["com.apple.FinderInfo"]) != 32 {
		t.Errorf("MainMenu.nib FinderInfo = %v", lproj["MainMenu.nib"].Xattrs)
	}

	// Edit an unrelated file in meta/, so meta/ is recursed and its other
	// children are short-circuited clean nodes.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": kids["xattr.txt"].ID, "contentPath": writeTemp(t, "edited\n")},
	})

	waitForEvent(t, events, `"kind":"snapshot.completed"`, 5*time.Second)

	latest, err := s.repo.LatestSnapshot(contextForTest(), s.source)
	if err != nil {
		t.Fatal(err)
	}

	for p, name := range map[string]string{
		"meta/tagged.txt":                 "com.apple.metadata:_kMDItemUserTags",
		"meta/xattr.txt":                  "org.example.fixture",
		"meta/English.lproj/MainMenu.nib": "com.apple.FinderInfo",
	} {
		de := descendFixture(t, s, latest.RootEntry, p)

		if de.Attributes == nil || len(de.Attributes.Xattrs[name]) == 0 {
			t.Errorf("%s lost %s in the new snapshot: %+v", p, name, de.Attributes)
		}
	}
}

// descendFixture walks p (slash-separated) from rootJSON through the session's
// repository and returns the entry there.
func descendFixture(t *testing.T, s *Session, rootJSON []byte, p string) *snapshot.DirEntry {
	t.Helper()

	cur := rootJSON

	var de *snapshot.DirEntry

	for _, elem := range strings.Split(p, "/") {
		children, err := s.repo.ReadDir(contextForTest(), cur)
		if err != nil {
			t.Fatalf("ReadDir toward %s: %v", p, err)
		}

		de = nil

		for _, c := range children {
			d, err := gokopiafp.DecodeDirEntry(c)
			if err != nil {
				t.Fatal(err)
			}

			if d.Name == elem {
				de, cur = d, c
				break
			}
		}

		if de == nil {
			t.Fatalf("%s: no %q", p, elem)
		}
	}

	return de
}
