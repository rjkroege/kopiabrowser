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

	// chmod u+x on a 0644 file with only the owner's bits: rule (a) of
	// prompts/117 mirrors the execute bit where group/other can read.
	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "userMode": 0o700},
	}))

	if got.Mode != 0o755 {
		t.Errorf("u+x on 0644 gave %#o; want 0755", got.Mode)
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

func u32(v uint32) *uint32 { return &v }

// chmodTable is prompts/117 step 1's table: each chmod on a 0644 and a 0755
// file whose user-visible file shows its real mode. fallback is what rule (a)
// stores from the owner's bits alone; exact what rule (b) stores from the
// disk mode. Where exact is not the chmod's mode, that is the guard's limit
// (design.md Q5 "Limits").
var chmodTable = []struct {
	name            string
	cur, disk       uint32
	fallback, exact uint32
}{
	{"0644 chmod 755", 0o644, 0o755, 0o755, 0o755},
	{"0644 chmod 750", 0o644, 0o750, 0o755, 0o750},
	{"0644 chmod 700", 0o644, 0o700, 0o755, 0o755}, // guard: disk has no group/other
	{"0644 chmod 600", 0o644, 0o600, 0o644, 0o644}, // guard
	{"0644 chmod 644", 0o644, 0o644, 0o644, 0o644},
	{"0644 chmod a-x", 0o644, 0o644, 0o644, 0o644},
	{"0755 chmod 755", 0o755, 0o755, 0o755, 0o755},
	{"0755 chmod 750", 0o755, 0o750, 0o755, 0o750},
	{"0755 chmod 700", 0o755, 0o700, 0o755, 0o755}, // guard
	{"0755 chmod 600", 0o755, 0o600, 0o644, 0o644}, // guard
	{"0755 chmod 644", 0o755, 0o644, 0o644, 0o644},
	{"0755 chmod a-x", 0o755, 0o644, 0o644, 0o644},
	// An item fileproviderd wrote from a snapshot shows only its owner bits
	// (0644 as -rw-------, prompts/112 Task 9).
	{"faulted 0644 chmod 755", 0o644, 0o755, 0o755, 0o755},
	{"faulted 0644 chmod u+x", 0o644, 0o700, 0o755, 0o755}, // guard
	// Nothing stored for group/other: the disk's none is the user's.
	{"0700 chmod 600", 0o700, 0o600, 0o600, 0o600},
	{"0600 chmod 640", 0o600, 0o640, 0o600, 0o640},
	{"0644 chmod 711", 0o644, 0o711, 0o755, 0o711},
	{"0644 chmod 744", 0o644, 0o744, 0o755, 0o744},
	{"setgid kept", 0o2755, 0o2750, 0o2755, 0o2750},
}

func TestChmodModeTable(t *testing.T) {
	for _, tc := range chmodTable {
		user := tc.disk & 0o700

		if got := chmodMode(tc.cur, &user, nil); got != tc.fallback {
			t.Errorf("%s, owner bits only: %#o; want %#o", tc.name, got, tc.fallback)
		}

		if got := chmodMode(tc.cur, &user, u32(tc.disk)); got != tc.exact {
			t.Errorf("%s, disk %#o: %#o; want %#o", tc.name, tc.disk, got, tc.exact)
		}
	}

	// The owner's bits are fileproviderd's when the two disagree (a later
	// chmod not reported yet), so the returned item matches what it sent.
	if got := chmodMode(0o644, u32(0o600), u32(0o755)); got != 0o655 {
		t.Errorf("owner bits from flags: %#o; want 0655", got)
	}

	if got := chmodMode(0o644, nil, u32(0o750)); got != 0o750 {
		t.Errorf("disk only: %#o; want 0750", got)
	}

	if got := chmodMode(0o644, nil, nil); got != 0o644 {
		t.Errorf("nothing known: %#o; want 0644", got)
	}

	if got := chmodMode(0, u32(0o700), nil); got != 0o755 {
		t.Errorf("unknown stored mode: %#o; want 0755", got)
	}
}

// A create's content file carries the creator's umask (prompts/117 step 1:
// touch under 022 and 077).
func TestCreateModeTable(t *testing.T) {
	for _, tc := range []struct {
		name       string
		user, disk *uint32
		want       uint32
	}{
		{"umask 022 file", u32(0o600), u32(0o644), 0o644},
		{"umask 077 file", u32(0o600), u32(0o600), 0o600},
		{"umask 022 script", u32(0o700), u32(0o755), 0o755},
		{"umask 077 script", u32(0o700), u32(0o700), 0o700},
		{"umask 022, no disk", u32(0o600), nil, 0o644},
		{"umask 077, no disk (the guess)", u32(0o600), nil, 0o644},
		{"folder, umask 077 (no content file)", u32(0o700), nil, 0o755},
		{"disk only", nil, u32(0o640), 0o640},
		{"owner from flags", u32(0o700), u32(0o644), 0o744},
		{"nothing", nil, nil, 0},
	} {
		if got := createMode(tc.user, tc.disk); got != tc.want {
			t.Errorf("%s: %#o; want %#o", tc.name, got, tc.want)
		}
	}
}

// The FFI path: item.modify and item.create with diskMode (rule (b)) and
// with only userMode (rule (a)).
func TestItemOpsDiskMode(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")
	id := root["README.txt"].ID

	modify := func(args map[string]any) Item {
		args["itemID"] = id
		return itemFrom(t, call(t, m, map[string]any{"op": "item.modify", "handle": handle, "args": args}))
	}

	// prompts/117's live case: chmod 755 on a 0644 file.
	if got := modify(map[string]any{"userMode": 0o700, "diskMode": 0o755}); got.Mode != 0o755 {
		t.Errorf("chmod 755 on 0644 with the disk mode gave %#o; want 0755", got.Mode)
	}

	if got := modify(map[string]any{"userMode": 0o700, "diskMode": 0o750}); got.Mode != 0o750 {
		t.Errorf("chmod 750 gave %#o; want 0750", got.Mode)
	}

	if got := modify(map[string]any{"userMode": 0o600, "diskMode": 0o644}); got.Mode != 0o644 {
		t.Errorf("chmod 644 gave %#o; want 0644", got.Mode)
	}

	// Guard: a disk with no group/other bits does not erase stored ones.
	if got := modify(map[string]any{"userMode": 0o700, "diskMode": 0o700}); got.Mode != 0o755 {
		t.Errorf("u+x on a disk showing -rw------- gave %#o; want 0755", got.Mode)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
		want uint32
	}{
		{"umask022.txt", map[string]any{"userMode": 0o600, "diskMode": 0o644}, 0o644},
		{"umask077.txt", map[string]any{"userMode": 0o600, "diskMode": 0o600}, 0o600},
		{"umask077.sh", map[string]any{"userMode": 0o700, "diskMode": 0o700}, 0o700},
		{"guess.txt", map[string]any{"userMode": 0o600}, 0o644},
	} {
		args := tc.args
		args["parentID"], args["name"], args["type"] = "root", tc.name, "f"
		args["contentPath"] = writeTemp(t, tc.name)

		got := itemFrom(t, call(t, m, map[string]any{"op": "item.create", "handle": handle, "args": args}))
		if got.Mode != tc.want {
			t.Errorf("create %s gave %#o; want %#o", tc.name, got.Mode, tc.want)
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
