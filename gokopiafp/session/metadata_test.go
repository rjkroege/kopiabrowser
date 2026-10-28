package session

// prompts/112: item.create and item.modify carry xattrs and mode, and every
// item the op layer returns reports the effective ones.

import (
	"encoding/json"
	"testing"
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

	// chmod u+x on a 0644 file: group/other keep r--.
	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "userMode": 0o700},
	}))

	if got.Mode != 0o744 {
		t.Errorf("u+x on 0644 gave %#o; want 0744", got.Mode)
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
