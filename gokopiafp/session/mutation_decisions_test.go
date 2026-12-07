package session

// prompts/164 decisions 5, 6 and 8 (prompts/148 proposals, 143, 154): a
// date-only modify is stored, a reimport (.mayAlreadyExist) is matched to the
// record it already is, and a delete with an out-of-date baseVersion is
// rejected.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// createResult is item.create's answer with the item kept optional: a
// reimport with no match and no contents answers no item (154).
func createResult(t *testing.T, res json.RawMessage) *Item {
	t.Helper()

	var out struct {
		Item *Item `json:"item"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Item
}

func reimportReq(handle uint64, args map[string]any) map[string]any {
	args["mayAlreadyExist"] = true

	return map[string]any{"op": "item.create", "handle": handle, "args": args}
}

// 154 / decision 6: createItem, "In case the NSFileProviderCreateItemMayAlreadyExist
// option is passed, the content may be nil if the item is found by the system
// without any associated content. In that case, you should return a nil item
// if you are not able to match the created item with an existing item from
// the provider." Before the fix this opened "" and answered op-failed
// (.serverUnreachable in Swift): retried forever.
func TestReimportDatalessFileWithNoMatchAnswersNoItem(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	res := call(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "dataless-154.txt", "type": "f", "size": 12,
		"modTime": time.Unix(1_600_000_000, 0).UTC(),
	}))

	if it := createResult(t, res); it != nil {
		t.Fatalf("dataless reimport with no match answered item %+v; want none", *it)
	}

	if _, ok := enumerate(t, m, handle, "root")["dataless-154.txt"]; ok {
		t.Error("a record was created for the unmatched dataless reimport")
	}

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount = %d after an unmatched dataless reimport; want 0", n)
	}

	// An unknown parent can't match either: still no item, not not-found.
	res = call(t, m, reimportReq(handle, map[string]any{
		"parentID": "i-never-allocated", "name": "x.txt", "type": "f",
	}))
	if it := createResult(t, res); it != nil {
		t.Errorf("dataless reimport under an unknown parent answered %+v; want none", *it)
	}
}

// Decision 6: same parent, name and type, then for a file the same size and
// mtime (to the second) as a clean record. A match answers that record (its
// ID and version) and stores nothing.
func TestReimportMatchesCleanFileBySizeAndMtime(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	readme := enumerate(t, m, handle, "root")["README.txt"]
	if readme.ID == "" {
		t.Fatal("fixture has no README.txt")
	}

	// fileproviderd's date may carry a fraction the snapshot doesn't, or the
	// other way round: compared to the second.
	sameSecond := readme.ModTime.Truncate(time.Second).Add(400 * time.Millisecond)

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"dataless", map[string]any{"size": readme.Size}},
		{"with contents", map[string]any{"contentPath": writeTemp(t, string(make([]byte, readme.Size)))}},
	} {
		args := map[string]any{"parentID": "root", "name": "README.txt", "type": "f", "modTime": sameSecond}
		for k, v := range tc.args {
			args[k] = v
		}

		it := createResult(t, call(t, m, reimportReq(handle, args)))
		if it == nil {
			t.Fatalf("%s: reimport of README.txt answered no item; want the existing record", tc.name)
		}

		if it.ID != readme.ID || it.Version != readme.Version {
			t.Errorf("%s: reimport answered id=%q version=%q; want the existing %q %q", tc.name, it.ID, it.Version, readme.ID, readme.Version)
		}
	}

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount = %d after matched reimports; want 0 (no upload)", n)
	}

	// Less than a second apart but across a whole-second boundary (the
	// snapshot's 12:00:00.966 against 12:00:01.216): still the same mtime to
	// the second. Truncating each side to its second missed it (164 final
	// gate: the Swift reimport test failed whenever the fixture's README
	// fraction was ≥ .75).
	for _, d := range []time.Duration{999 * time.Millisecond, -999 * time.Millisecond} {
		edge := readme.ModTime.Add(d)
		if edge.Truncate(time.Second).Equal(readme.ModTime.Truncate(time.Second)) {
			continue // this fixture's fraction keeps it in one second; the other sign crosses
		}

		if it := createResult(t, call(t, m, reimportReq(handle, map[string]any{
			"parentID": "root", "name": "README.txt", "type": "f", "size": readme.Size, "modTime": edge,
		}))); it == nil || it.ID != readme.ID {
			t.Errorf("reimport %v from the snapshot's mtime, across a second boundary: answered %+v; want the existing record", d, it)
		}
	}

	// A second or more apart: no match. Dataless → no item; with contents
	// the name is taken, so the usual collision.
	other := readme.ModTime.Add(-time.Hour)

	for _, d := range []time.Duration{time.Second, -time.Second} {
		if it := createResult(t, call(t, m, reimportReq(handle, map[string]any{
			"parentID": "root", "name": "README.txt", "type": "f", "size": readme.Size, "modTime": readme.ModTime.Add(d),
		}))); it != nil {
			t.Errorf("reimport %v from the snapshot's mtime matched %+v; want none", d, *it)
		}
	}

	if it := createResult(t, call(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "README.txt", "type": "f", "size": readme.Size, "modTime": other,
	}))); it != nil {
		t.Errorf("reimport with another mtime matched %+v", *it)
	}

	callExpectError(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "README.txt", "type": "f", "modTime": other,
		"contentPath": writeTemp(t, string(make([]byte, readme.Size))),
	}), CodeAlreadyExists)

	// A different size: no match.
	if it := createResult(t, call(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "README.txt", "type": "f", "size": readme.Size + 1, "modTime": sameSecond,
	}))); it != nil {
		t.Errorf("reimport with another size matched %+v", *it)
	}

	// A directory by that name doesn't match a file.
	callExpectError(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "README.txt", "type": "d",
	}), CodeAlreadyExists)

	// Without the option, the same request is a collision as before.
	callExpectError(t, m, map[string]any{"op": "item.create", "handle": handle, "args": map[string]any{
		"parentID": "root", "name": "README.txt", "type": "f", "modTime": sameSecond,
		"contentPath": writeTemp(t, string(make([]byte, readme.Size))),
	}}, CodeAlreadyExists)
}

// Decision 6: only a clean record matches. A locally edited one (dirty) or a
// local-only one doesn't, even with the same size and mtime.
func TestReimportDoesNotMatchModifiedRecord(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	when := time.Unix(1_600_000_000, 0).UTC()

	local := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "local-154.txt", "type": "f", "contentPath": writeTemp(t, "abc"), "modTime": when},
	}))

	readme := enumerate(t, m, handle, "root")["README.txt"]
	edited := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "contentPath": writeTemp(t, "edited"), "modTime": when},
	}))

	for _, it := range []Item{local, edited} {
		if got := createResult(t, call(t, m, reimportReq(handle, map[string]any{
			"parentID": "root", "name": it.Name, "type": "f", "size": it.Size, "modTime": it.ModTime,
		}))); got != nil {
			t.Errorf("reimport of modified %q matched %+v", it.Name, *got)
		}
	}
}

// Decision 6: a directory matches on name and type (its children are then
// reimported one by one). A file by that name doesn't match it.
func TestReimportMatchesDirectoryByNameAndType(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	docs := root["docs"]
	if docs.Type != "d" {
		t.Fatalf("fixture docs = %+v; want a directory", docs)
	}

	it := createResult(t, call(t, m, reimportReq(handle, map[string]any{"parentID": "root", "name": "docs", "type": "d"})))
	if it == nil || it.ID != docs.ID {
		t.Fatalf("reimport of docs answered %+v; want %q", it, docs.ID)
	}

	// A locally created directory matches too: name and type only.
	mine := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle, "args": map[string]any{"parentID": "root", "name": "mine-154", "type": "d"},
	}))

	it = createResult(t, call(t, m, reimportReq(handle, map[string]any{"parentID": "root", "name": "mine-154", "type": "d"})))
	if it == nil || it.ID != mine.ID {
		t.Fatalf("reimport of mine-154 answered %+v; want %q", it, mine.ID)
	}

	// A dataless file named like a directory: no match, no item.
	if got := createResult(t, call(t, m, reimportReq(handle, map[string]any{"parentID": "root", "name": "docs", "type": "f"}))); got != nil {
		t.Errorf("file reimport matched directory docs: %+v", *got)
	}

	// The children, reimported one by one, match theirs.
	for name, kid := range enumerate(t, m, handle, docs.ID) {
		args := map[string]any{"parentID": docs.ID, "name": name, "type": kid.Type}
		if kid.Type == "f" {
			args["size"], args["modTime"] = kid.Size, kid.ModTime
		}

		if kid.Type == "s" {
			continue
		}

		got := createResult(t, call(t, m, reimportReq(handle, args)))
		if got == nil || got.ID != kid.ID {
			t.Errorf("reimport of docs/%s answered %+v; want %q", name, got, kid.ID)
		}
	}

	if n := s.st.DirtyCount(); n != 1 { // mine-154 only
		t.Errorf("DirtyCount = %d; want 1 (the local directory)", n)
	}
}

// 154 live check (guest, 2026-11-15): after reimportItems(below: root), the
// fixture's link-to-readme was answered already-exists on every retry
// (0, 5, 11, 18 s, ...): a symlink never matched, so it was never resolved.
// A symlink matches a clean record by name, type and target.
func TestReimportMatchesCleanSymlinkByTarget(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	link := enumerate(t, m, handle, "root")["link-to-readme"]
	if link.Type != "s" || link.SymlinkTarget == "" {
		t.Fatalf("fixture link-to-readme = %+v; want a symlink with a target", link)
	}

	it := createResult(t, call(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "link-to-readme", "type": "s", "symlinkTarget": link.SymlinkTarget,
	})))
	if it == nil || it.ID != link.ID || it.Version != link.Version {
		t.Fatalf("reimport of link-to-readme answered %+v; want the existing %q %q", it, link.ID, link.Version)
	}

	// Another target: no match, so the name collides as before.
	callExpectError(t, m, reimportReq(handle, map[string]any{
		"parentID": "root", "name": "link-to-readme", "type": "s", "symlinkTarget": "elsewhere",
	}), CodeAlreadyExists)

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount = %d after a matched symlink reimport; want 0", n)
	}
}

// 154 live check: a Release build discards Go's log, so the answer itself
// says how a reimport was handled, for Swift to log: "matched" (an existing
// record), "none" (a file without contents that matched nothing: no item) or
// "created" (no match, created as usual). A plain create has no "reimport".
func TestReimportAnswerSaysHowItWasHandled(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	readme := enumerate(t, m, handle, "root")["README.txt"]

	reimport := func(res []byte) string {
		t.Helper()

		var out struct {
			Reimport *string `json:"reimport"`
		}
		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}

		if out.Reimport == nil {
			return "<absent>"
		}

		return *out.Reimport
	}

	for _, tc := range []struct {
		name string
		req  map[string]any
		want string
	}{
		{"matched", reimportReq(handle, map[string]any{
			"parentID": "root", "name": "README.txt", "type": "f", "size": readme.Size, "modTime": readme.ModTime,
		}), "matched"},
		{"dataless, unmatched", reimportReq(handle, map[string]any{
			"parentID": "root", "name": "none-154.txt", "type": "f", "size": 3,
		}), "none"},
		{"with contents, unmatched", reimportReq(handle, map[string]any{
			"parentID": "root", "name": "created-154.txt", "type": "f", "contentPath": writeTemp(t, "abc"),
		}), "created"},
		{"plain create", map[string]any{"op": "item.create", "handle": handle, "args": map[string]any{
			"parentID": "root", "name": "plain-154.txt", "type": "f", "contentPath": writeTemp(t, "abc"),
		}}, "<absent>"},
	} {
		if got := reimport(call(t, m, tc.req)); got != tc.want {
			t.Errorf("%s: reimport = %q; want %q", tc.name, got, tc.want)
		}
	}
}

// 143 / decision 5: a date-only modify (touch -t, fields=192 without
// contents) is stored on its own: the answer and item.get carry the new
// date, the record is pending upload, and the next snapshot has it.
func TestModifyModTimeAloneIsStored(t *testing.T) {
	m := NewManager()

	events := make(chan string, 8)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	readme := enumerate(t, m, handle, "root")["README.txt"]
	when := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "modTime": when},
	}))

	if !got.ModTime.Equal(when) {
		t.Errorf("date-only modify answered modTime %v; want %v", got.ModTime, when)
	}

	if got.Version != readme.Version || got.Size != readme.Size {
		t.Errorf("date-only modify changed content: version %q→%q size %d→%d", readme.Version, got.Version, readme.Size, got.Size)
	}

	back := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": readme.ID}}))
	if !back.ModTime.Equal(when) {
		t.Errorf("item.get after a date-only modify: modTime %v; want %v", back.ModTime, when)
	}

	waitForEvent(t, events, `"kind":"snapshot.completed"`, 5*time.Second)

	latest, err := s.repo.LatestSnapshot(contextForTest(), s.source)
	if err != nil {
		t.Fatal(err)
	}

	if de := descendFixture(t, s, latest.RootEntry, "README.txt"); !de.ModTime.ToTime().Equal(when) {
		t.Errorf("snapshot README.txt mtime = %v; want %v", de.ModTime.ToTime(), when)
	}

	after := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": readme.ID}}))
	if !after.ModTime.Equal(when) || after.Dirty {
		t.Errorf("after the commit: modTime %v dirty %v; want %v, clean", after.ModTime, after.Dirty, when)
	}

	// A locally created file takes a date-only modify too. (A folder
	// doesn't, since prompts/126 decision 4: TestModifyFolderDateAloneIsNotStored.)
	local := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "touch-143.txt", "type": "f", "contentPath": writeTemp(t, "x")},
	}))

	for _, it := range []Item{local} {
		got := itemFrom(t, call(t, m, map[string]any{
			"op": "item.modify", "handle": handle, "args": map[string]any{"itemID": it.ID, "modTime": when},
		}))
		if !got.ModTime.Equal(when) {
			t.Errorf("date-only modify of %s answered %v; want %v", it.Name, got.ModTime, when)
		}
	}
}

// prompts/126 decision 4: a folder's date alone is not a change. It isn't
// stored, nothing becomes modified, and no commit follows; the answer
// carries the folder's date as it was.
func TestModifyFolderDateAloneIsNotStored(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed: %v", err)
	}

	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	root := enumerate(t, m, handle, "root")
	when := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	created := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle, "args": map[string]any{"parentID": "root", "name": "touch-126-dir", "type": "d"},
	}))

	for _, name := range []string{"docs", "media"} {
		dir := root[name]

		got := itemFrom(t, call(t, m, map[string]any{
			"op": "item.modify", "handle": handle, "args": map[string]any{"itemID": dir.ID, "modTime": when},
		}))
		if !got.ModTime.Equal(dir.ModTime) {
			t.Errorf("date-only modify of folder %s answered %v; want its own date %v", name, got.ModTime, dir.ModTime)
		}
	}

	if n := s.st.DirtyCount(); n != 1 {
		t.Errorf("%d modified records after date-only folder modifies; want 1 (the created folder)", n)
	}

	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle, "args": map[string]any{"itemID": created.ID, "modTime": when},
	}))
	if got.ModTime.Equal(when) {
		t.Errorf("date-only modify of a new folder was stored: %v", got.ModTime)
	}
}

func deleteWithBaseReq(handle uint64, id, baseVersion string) map[string]any {
	return map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": id, "baseVersion": baseVersion},
	}
}

// Decision 8: deleteItem, "Error cases": "The extension may fail the
// deletion in different scenarios, for instance because the baseVersion is
// out of date [...] with the NSFileProviderErrorDeletionRejected error code
// which will cause the system to re-create the deleted item on disk based on
// the latest metadata available from the extension." A clean file whose
// content a rebase changed after fileproviderd's last known version keeps
// the remote edit: the delete is refused (→ .deletionRejected).
func TestDeleteWithOutOfDateBaseVersionIsRejected(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")
	readme := root["README.txt"]

	var other Item

	for _, it := range enumerate(t, m, handle, root["docs"].ID) {
		if it.Type == "f" && it.Version != readme.Version {
			other = it
			break
		}
	}

	if other.ID == "" {
		t.Fatal("fixture docs/ has no file with other content")
	}

	// A rebase brings another client's README.txt: same name, other bytes.
	rec, _ := s.st.Get(readme.ID)
	otherRec, _ := s.st.Get(other.ID)

	var base map[string]json.RawMessage
	if err := json.Unmarshal(rec.Base, &base); err != nil {
		t.Fatal(err)
	}

	otherDE, err := gokopiafp.DecodeDirEntry(otherRec.Base)
	if err != nil {
		t.Fatal(err)
	}

	base["obj"], _ = json.Marshal(otherDE.ObjectID.String()) //nolint:errchkjson

	newBase, _ := json.Marshal(base) //nolint:errchkjson
	if err := s.st.AdvanceBase(readme.ID, newBase); err != nil {
		t.Fatal(err)
	}

	now := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": readme.ID}}))
	if now.Version == readme.Version {
		t.Fatalf("rebase left the version at %q", now.Version)
	}

	// fileproviderd still holds the old version: refused, record kept.
	callExpectError(t, m, deleteWithBaseReq(handle, readme.ID, readme.Version), CodeRefused)

	if _, ok := enumerate(t, m, handle, "root")["README.txt"]; !ok {
		t.Fatal("README.txt gone after a refused delete")
	}

	// With the current version, or none (unknown), the delete goes through.
	call(t, m, deleteWithBaseReq(handle, readme.ID, now.Version))

	if _, ok := enumerate(t, m, handle, "root")["README.txt"]; ok {
		t.Error("README.txt still listed after a current-version delete")
	}

	call(t, m, deleteWithBaseReq(handle, other.ID, ""))

	// A locally edited file is not checked: modify keeps LWW, and fileproviderd
	// made the edit itself.
	local := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "local-d8.txt", "type": "f", "contentPath": writeTemp(t, "x")},
	}))
	call(t, m, deleteWithBaseReq(handle, local.ID, "local:999"))
}
