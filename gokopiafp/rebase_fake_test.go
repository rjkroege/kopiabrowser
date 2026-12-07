package gokopiafp

// Unit tests for rebase.go driven by an in-memory DirReader, so they run
// without the fixture repository (tools/mkrepo.sh) and can construct precise
// edge cases that are awkward to reproduce from real snapshot history —
// notably the "a clean ancestor vanishes upstream while sheltering local
// content" and "a path changes kind while dirty" scenarios, both of which
// used to silently destroy local, never-uploaded edits (see forgetSubtree in
// rebase.go). TestRebaseFastForwardsMutableTop (rebase_test.go) covers the
// fixture-driven end-to-end path; these cover rebaseDir's reconciliation
// rules in isolation.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// fakeDirReader is an in-memory DirReader keyed by directory ObjectID.
// ReadDir on an object ID that was never registered via set is a test
// failure, not a silent empty listing — that's how tests assert a directory
// whose ObjectID didn't change was pruned rather than recursed into (design's
// "O(changed subtree)" claim).
type fakeDirReader struct {
	children  map[string][][]byte
	reads     map[string]int
	manifests map[string]string // manifest ID -> Parent tag, for the lineage descent check
}

func newFakeDirReader() *fakeDirReader {
	return &fakeDirReader{children: map[string][][]byte{}, reads: map[string]int{}, manifests: map[string]string{}}
}

func (f *fakeDirReader) set(objID string, children ...[]byte) {
	f.children[objID] = children
}

// setManifestParent registers manifestID's lineage Parent tag, mirroring what
// Repo.CreateSnapshot sets in production — needed only by tests that exercise
// lineageChecker's descent walk. A manifest ID never registered here is
// treated as untraceable (LoadManifestInfo errors, same as an unrecognized
// ReadDir object below), which lineageChecker already treats as "cannot
// prove descent" — the safe default for tests that don't care about lineage.
func (f *fakeDirReader) setManifestParent(manifestID, parent string) {
	f.manifests[manifestID] = parent
}

func (f *fakeDirReader) LoadManifestInfo(_ context.Context, manifestID string) (ManifestInfo, error) {
	parent, ok := f.manifests[manifestID]
	if !ok {
		return ManifestInfo{}, errors.Errorf("fakeDirReader: unregistered manifest %q", manifestID)
	}

	return ManifestInfo{ID: manifestID, Parent: parent}, nil
}

func (f *fakeDirReader) ReadDir(_ context.Context, dirEntryJSON []byte) ([][]byte, error) {
	de, err := DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return nil, err
	}

	id := de.ObjectID.String()
	f.reads[id]++

	children, ok := f.children[id]
	if !ok {
		return nil, errors.Errorf("fakeDirReader: unexpected ReadDir(%s) %q", id, de.Name)
	}

	return children, nil
}

// entryJSON builds placeholder-compatible DirEntry JSON for tests.
func entryJSON(name string, typ snapshot.EntryType, objID string) []byte {
	return []byte(fmt.Sprintf(`{"name":%q,"type":%q,"obj":%q}`, name, typ, objID))
}

func newFakeStore(t *testing.T, rootObjID string) *store.Store {
	t.Helper()

	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(entryJSON("", snapshot.EntryTypeDirectory, rootObjID), "", "manifest-1", time.Now()); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	return st
}

func TestRebaseNoOpWhenRootObjectIDUnchanged(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")
	r := newFakeDirReader() // deliberately empty: any ReadDir call fails the test

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "1111111111"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if len(res.Updated)+len(res.Added)+len(res.Removed)+len(res.Conflicts) != 0 {
		t.Errorf("unchanged root produced a non-empty result: %+v", res)
	}

	if got := st.GetMeta("baseManifest"); got != "manifest-2" {
		t.Errorf("baseManifest = %q; want manifest-2 even on a content no-op", got)
	}
}

func TestRebaseSkipsUnchangedNestedDirectory(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"))
	if err != nil {
		t.Fatalf("Register docs: %v", err)
	}

	fileID, err := st.Register(store.RootID, entryJSON("a.txt", snapshot.EntryTypeFile, "4444444444"))
	if err != nil {
		t.Fatalf("Register a.txt: %v", err)
	}

	r := newFakeDirReader()
	r.set("2222222222",
		entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"),
		entryJSON("a.txt", snapshot.EntryTypeFile, "5555555555"),
	)
	// "3333333333" is deliberately not configured: rebaseDir must not read it.

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if !contains(res.Updated, fileID) {
		t.Errorf("changed file not reported as updated: %+v", res)
	}

	if contains(res.Updated, docsID) || contains(res.Added, docsID) {
		t.Errorf("unchanged directory was reported as touched: %+v", res)
	}

	if n := r.reads["3333333333"]; n != 0 {
		t.Errorf("unchanged directory was recursed into (%d ReadDir calls); an unchanged ObjectID must prune its subtree", n)
	}

	rec, _ := st.Get(fileID)

	de, err := DecodeDirEntry(rec.Base)
	if err != nil {
		t.Fatalf("decode base: %v", err)
	}

	if de.ObjectID.String() != "5555555555" {
		t.Errorf("a.txt base ObjectID = %q; want 5555555555", de.ObjectID.String())
	}
}

func TestRebaseAddsNewExternalChildWithoutRecursing(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("newdir", snapshot.EntryTypeDirectory, "6666666666"))
	// "6666666666" is deliberately not configured: a freshly-registered
	// subtree must fault in lazily on first enumeration, not eagerly here.

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if len(res.Added) != 1 {
		t.Fatalf("res.Added = %v; want exactly one new item", res.Added)
	}

	if _, ok := st.ChildID(store.RootID, "newdir"); !ok {
		t.Error("newdir was not registered under root")
	}

	if n := r.reads["6666666666"]; n != 0 {
		t.Errorf("newly-registered subtree was recursed into eagerly (%d ReadDir calls)", n)
	}
}

func TestRebaseTombstoneNotResurrected(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("a.txt", snapshot.EntryTypeFile, "7777777777"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.Delete(id, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, ok := st.ChildID(store.RootID, "a.txt"); ok {
		t.Fatal("a.txt still resolves after local delete")
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("a.txt", snapshot.EntryTypeFile, "7777777777"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if _, ok := st.ChildID(store.RootID, "a.txt"); ok {
		t.Error("tombstoned a.txt was resurrected by rebase")
	}

	for _, added := range res.Added {
		if added != id {
			continue
		}

		t.Errorf("tombstoned path reported as newly added: %+v", res.Added)
	}
}

// TestRebaseDoesNotResurrectTombstoneAcrossStaleManifestEvenAfterOwnCommit
// answers prompts/034/046/047's history at the raw Rebase-primitive level.
// This test used to be named TestRebaseResurrectsTombstoneAlreadyPurgedByOwnCommit
// and demonstrated the pre-047 bug directly: store.CommitSnapshot purged
// a.txt's tombstone the instant it was captured, so a later Rebase fed a
// stale/unrelated manifest that still listed a.txt had no record it was ever
// deleted and silently resurrected it. Since prompts/047's Part B
// (store.CommitSnapshot no longer purges a captured tombstone — it stays,
// tagged with the manifest that captured it, until rebaseDir's lineage
// descent check proves a reappearance is a legitimate downstream recreation),
// the same setup must now NOT resurrect a.txt: "manifest-1-stale" below is
// never registered with the fake's lineage bookkeeping, so it cannot be
// proven to descend from "manifest-2" (the capture manifest) — the
// conservative default blocks it.
func TestRebaseDoesNotResurrectTombstoneAcrossStaleManifestEvenAfterOwnCommit(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("a.txt", snapshot.EntryTypeFile, "7777777777"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.Delete(id, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// Our own upload commits the deletion: root's base advances to the
	// post-delete tree (3333333333); a.txt's tombstone is in the modified set
	// so CommitSnapshot tags it with this manifest's ID instead of purging it.
	updates := map[string]json.RawMessage{
		store.RootID: entryJSON("", snapshot.EntryTypeDirectory, "3333333333"),
	}
	if err := st.CommitSnapshot(updates, map[string]uint64{}, nil, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	if manifestID, _, ok := st.TombstoneManifestFor(store.RootID, "a.txt"); !ok || manifestID != "manifest-2" {
		t.Fatalf("test setup invalid: TombstoneManifestFor = (%q, %v), want (\"manifest-2\", true) — the tombstone must survive its own capturing commit", manifestID, ok)
	}

	// A stale read handle still reports the pre-delete manifest (root
	// 1111111111, still listing a.txt) as "latest" — older than the base
	// CommitSnapshot already advanced to (3333333333).
	r := newFakeDirReader()
	r.set("1111111111", entryJSON("a.txt", snapshot.EntryTypeFile, "7777777777"))

	// "manifest-1-stale" is deliberately never registered via
	// r.setManifestParent: its lineage is untraceable, so it cannot be proven
	// to descend from "manifest-2" — the conservative default.
	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "1111111111"), "manifest-1-stale", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if _, resolved := st.ChildID(store.RootID, "a.txt"); resolved {
		t.Error("a.txt was resurrected by Rebase even though its capturing manifest could not be proven ancestral to the stale one fed in")
	}

	if len(res.Added) != 0 {
		t.Errorf("res.Added = %v, want none", res.Added)
	}

	if !contains(res.Conflicts, id) {
		t.Errorf("expected a.txt's tombstoned item %q to be reported as a conflict, got res.Conflicts = %v", id, res.Conflicts)
	}
}

// TestRebaseAllowsLegitimateRecreationProvenByLineage is
// TestRebaseDoesNotResurrectTombstoneAcrossStaleManifestEvenAfterOwnCommit's
// positive counterpart: a manifest whose own lineage genuinely descends from
// the tombstone's capturing commit (i.e. some client actually synced past our
// delete before recreating the same name) must be allowed through as a real
// recreation, not permanently blocked. Without this case, "never resurrect a
// deleted name" would be indistinguishable from "a deleted name can never be
// reused again," which is not the intended policy.
func TestRebaseAllowsLegitimateRecreationProvenByLineage(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("a.txt", snapshot.EntryTypeFile, "7777777777"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.Delete(id, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// Our own upload commits the deletion (manifest-2, built from manifest-1).
	updates := map[string]json.RawMessage{
		store.RootID: entryJSON("", snapshot.EntryTypeDirectory, "3333333333"),
	}
	if err := st.CommitSnapshot(updates, map[string]uint64{}, nil, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	// A downstream manifest (manifest-4) recreates a.txt with fresh content —
	// but its lineage genuinely descends from manifest-2 (the delete's own
	// capture): manifest-4's Parent is manifest-3, whose own Parent is
	// manifest-2. Some client synced past our delete (manifest-2) before
	// recreating the name.
	r := newFakeDirReader()
	r.set("4444444444", entryJSON("a.txt", snapshot.EntryTypeFile, "9999999999"))
	r.setManifestParent("manifest-4", "manifest-3")
	r.setManifestParent("manifest-3", "manifest-2")

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "4444444444"), "manifest-4", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	newID, resolved := st.ChildID(store.RootID, "a.txt")
	if !resolved {
		t.Fatal("a.txt was not re-registered even though the recreating manifest's lineage genuinely descends from the delete's own capture")
	}

	if !contains(res.Added, newID) {
		t.Errorf("a.txt resolved but wasn't reported in res.Added: %+v", res)
	}

	if _, _, ok := st.TombstoneManifestFor(store.RootID, "a.txt"); ok {
		t.Error("tombstone bookkeeping for a.txt should have been cleared by the proven-legitimate recreation")
	}
}

// TestRebasePreservesDirtyDescendantWhenCleanAncestorVanishes reproduces a
// data-loss bug: a directory can be Clean (its own DirEntry matches the base)
// while sheltering locally-created dirty children, because CreateFile never
// touches the parent's record. When that directory vanishes from the
// upstream listing (renamed/removed by another kopia client), rebaseDir used
// to call forgetSubtree unconditionally, which recurses through every
// registered child regardless of dirty state and deletes their delta
// content — permanently losing bytes that were never uploaded anywhere.
func TestRebasePreservesDirtyDescendantWhenCleanAncestorVanishes(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "8888888888"))
	if err != nil {
		t.Fatalf("Register docs: %v", err)
	}

	notesID, err := st.CreateFile(docsID, "notes.txt", strings.NewReader("important local work"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	rec, _ := st.Get(notesID)
	contentPath := st.ContentPath(&rec)

	if docsRec, _ := st.Get(docsID); docsRec.Dirty {
		t.Fatal("test setup invalid: docs must stay clean for this scenario")
	}

	// Upstream: docs is gone (renamed or deleted by another client); root now
	// lists something unrelated.
	r := newFakeDirReader()
	r.set("2222222222", entryJSON("other.txt", snapshot.EntryTypeFile, "9999999999"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if _, ok := st.Get(notesID); !ok {
		t.Fatal("local file with unsynced content was destroyed by rebase")
	}

	if _, err := os.Stat(contentPath); err != nil {
		t.Fatalf("delta content for local file was deleted by rebase: %v", err)
	}

	content, err := os.ReadFile(contentPath)
	if err != nil || string(content) != "important local work" {
		t.Errorf("local content corrupted: %q, %v", content, err)
	}

	if !contains(res.Conflicts, docsID) {
		t.Errorf("vanished-but-dirty-inside directory not reported as a conflict: %+v", res)
	}

	if docsRec, ok := st.Get(docsID); !ok {
		t.Error("docs record itself was forgotten even though it shelters local content")
	} else if docsRec.Base != nil {
		// prompts/126 decision 2: only the local edit comes back, so docs
		// is a local folder now, not the deleted base folder.
		t.Error("docs is still base-backed: the deleted folder's other contents would come back")
	}
}

// TestRebaseForgetsCleanSubtreeWhenAncestorVanishes is the counterpart to
// TestRebasePreservesDirtyDescendantWhenCleanAncestorVanishes: when
// subtreeHasLocalEdits is false — no local, never-uploaded bytes anywhere
// under the vanished directory — rebaseDir must still take the ordinary
// forgetSubtree path (design's "vanished clean records are forgotten"), not
// over-conservatively flag a conflict. Nests a clean child under the clean
// directory so the recursive (non-self) leg of subtreeHasLocalEdits is
// exercised too, not just the single-record base case.
func TestRebaseForgetsCleanSubtreeWhenAncestorVanishes(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "8888888888"))
	if err != nil {
		t.Fatalf("Register docs: %v", err)
	}

	noteID, err := st.Register(docsID, entryJSON("note.txt", snapshot.EntryTypeFile, "8888888801"))
	if err != nil {
		t.Fatalf("Register note.txt: %v", err)
	}

	// Upstream: docs is gone; root now lists something unrelated.
	r := newFakeDirReader()
	r.set("2222222222", entryJSON("other.txt", snapshot.EntryTypeFile, "9999999999"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if !contains(res.Removed, docsID) || !contains(res.Removed, noteID) {
		t.Errorf("clean vanished subtree not forgotten: res=%+v", res)
	}

	if contains(res.Conflicts, docsID) {
		t.Errorf("clean vanished subtree incorrectly flagged as a conflict: %+v", res)
	}

	if _, ok := st.Get(docsID); ok {
		t.Error("docs record still present after being forgotten")
	}

	if _, ok := st.Get(noteID); ok {
		t.Error("nested clean child still present after ancestor was forgotten")
	}
}

// TestRebaseForgetsCleanRecordWhenUpstreamChangesKind is the counterpart to
// TestRebaseKeepsDirtyRecordWhenUpstreamChangesKind: when the record at a
// path that changed kind carries no local content (subtreeHasLocalEdits
// false), rebaseDir must forget the old record and register a fresh item for
// the new kind, rather than conservatively preserving the stale one.
func TestRebaseForgetsCleanRecordWhenUpstreamChangesKind(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("thing", snapshot.EntryTypeFile, "aaaaaaaaaa"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("thing", snapshot.EntryTypeDirectory, "bbbbbbbbbb"))
	// "bbbbbbbbbb" deliberately not configured: the freshly-registered
	// replacement must fault in lazily, not be recursed into eagerly here.

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if !contains(res.Removed, id) {
		t.Errorf("clean record at kind-changed path not forgotten: %+v", res)
	}

	if contains(res.Conflicts, id) {
		t.Errorf("clean record at kind-changed path incorrectly flagged as a conflict: %+v", res)
	}

	if _, ok := st.Get(id); ok {
		t.Error("old file record still present after its path became a directory upstream")
	}

	newID, ok := st.ChildID(store.RootID, "thing")
	if !ok {
		t.Fatal("thing does not resolve after kind change")
	}

	if newID == id {
		t.Error("thing kept the old item ID; kind-change must register a fresh one")
	}

	newRec, ok := st.Get(newID)
	if !ok || newRec.Type != string(snapshot.EntryTypeDirectory) {
		t.Errorf("new record = %+v (ok=%v); want a directory", newRec, ok)
	}

	if !contains(res.Added, newID) {
		t.Errorf("new directory not reported as added: %+v", res)
	}
}

// TestRebaseKeepsDirtyFileNoConflictWhenUpstreamUnchanged exercises the
// rec.Dirty branch of rebaseDir's "present in both listings, same kind" leg:
// a locally dirty file whose path still resolves upstream to the same
// ObjectID we based our edit on must stay dirty with no conflict — nothing
// changed upstream, so LWW has nothing to arbitrate.
func TestRebaseKeepsDirtyFileNoConflictWhenUpstreamUnchanged(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("thing.txt", snapshot.EntryTypeFile, "aaaaaaaaaa"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.UpdateContent(id, strings.NewReader("local unsynced bytes"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("thing.txt", snapshot.EntryTypeFile, "aaaaaaaaaa"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if contains(res.Conflicts, id) {
		t.Errorf("dirty file unchanged upstream incorrectly flagged as a conflict: %+v", res)
	}

	got, ok := st.Get(id)
	if !ok || !got.Dirty {
		t.Errorf("record after rebase = %+v (ok=%v); want unchanged dirty file", got, ok)
	}
}

// TestRebaseFlagsConflictWhenDirtyFileAlsoChangedUpstream is the sibling
// case: the same path was edited both locally (dirty, uploaded nowhere yet)
// and upstream (a different ObjectID than our base) — LWW keeps the local
// edit but must surface the collision as a conflict.
func TestRebaseFlagsConflictWhenDirtyFileAlsoChangedUpstream(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("thing.txt", snapshot.EntryTypeFile, "aaaaaaaaaa"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.UpdateContent(id, strings.NewReader("local unsynced bytes"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	rec, _ := st.Get(id)
	contentPath := st.ContentPath(&rec)

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("thing.txt", snapshot.EntryTypeFile, "cccccccccc"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if !contains(res.Conflicts, id) {
		t.Errorf("dirty file also changed upstream not reported as a conflict: %+v", res)
	}

	got, ok := st.Get(id)
	if !ok || !got.Dirty {
		t.Errorf("record after rebase = %+v (ok=%v); want the dirty local record kept (LWW)", got, ok)
	}

	if content, err := os.ReadFile(contentPath); err != nil || string(content) != "local unsynced bytes" {
		t.Errorf("local content lost or overwritten: %q, %v", content, err)
	}
}

// TestRebaseMarksChangedDirectoriesEnumerated is the rebase half of
// prompts/005-dir-enumerate-cache.md Step 3: a directory rebaseDir just fully
// reconciled (root, or a changed subdirectory it recursed into) must come out
// of Rebase already marked enumerated at its new ObjectID, so a
// reconciliation storm landing right after a poll-triggered rebase doesn't
// re-pay a repo ReadDir for content the rebase just walked.
func TestRebaseMarksChangedDirectoriesEnumerated(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"))
	if err != nil {
		t.Fatalf("Register docs: %v", err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("docs", snapshot.EntryTypeDirectory, "4444444444"))
	r.set("4444444444", entryJSON("note.txt", snapshot.EntryTypeFile, "5555555555"))

	if _, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now()); err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	rootRec, ok := st.Get(store.RootID)
	if !ok || rootRec.EnumeratedObjectID != "2222222222" {
		t.Errorf("root EnumeratedObjectID = %q, ok=%v; want 2222222222", rootRec.EnumeratedObjectID, ok)
	}

	docsRec, ok := st.Get(docsID)
	if !ok || docsRec.EnumeratedObjectID != "4444444444" {
		t.Errorf("docs EnumeratedObjectID = %q, ok=%v; want 4444444444", docsRec.EnumeratedObjectID, ok)
	}

	// The rebase's own listing is the only ReadDir docs should ever need at
	// this ObjectID — a later dir.enumerate call is expected to skip it
	// entirely (verified at the op layer by
	// TestDirEnumerateSkipsRepoReadOnUnchangedBase in gokopiafp/session).
	if n := r.reads["4444444444"]; n != 1 {
		t.Errorf("ReadDir(4444444444) called %d times, want 1", n)
	}
}

// TestRebaseKeepsDirtyRecordWhenUpstreamChangesKind reproduces the same class
// of bug for the file⇄dir "changed kind" branch: a dirty (locally-modified)
// file must not be discarded just because another client replaced the same
// path with a directory. The old code forgot the record (deleting its
// unsynced content) and registered a brand-new item ID for the new
// directory, which both loses data and breaks FileProvider's item-identifier
// stability guarantee.
func TestRebaseKeepsDirtyRecordWhenUpstreamChangesKind(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("thing", snapshot.EntryTypeFile, "aaaaaaaaaa"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := st.UpdateContent(id, strings.NewReader("local unsynced bytes"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	rec, _ := st.Get(id)
	contentPath := st.ContentPath(&rec)

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("thing", snapshot.EntryTypeDirectory, "bbbbbbbbbb"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	got, ok := st.Get(id)
	if !ok {
		t.Fatal("dirty record was destroyed when its path changed kind upstream")
	}

	if !got.Dirty || got.Type != string(snapshot.EntryTypeFile) {
		t.Errorf("record after rebase = %+v; want unchanged dirty file", got)
	}

	if _, err := os.ReadFile(contentPath); err != nil {
		t.Errorf("local content deleted: %v", err)
	}

	if childID, ok := st.ChildID(store.RootID, "thing"); !ok || childID != id {
		t.Errorf("thing resolves to %q (ok=%v); want stable original ID %q", childID, ok, id)
	}

	if !contains(res.Conflicts, id) {
		t.Errorf("kind-change over a dirty record not reported as a conflict: %+v", res)
	}
}

// TestRebaseDirSelfHealsAfterInterruptedChildRegistration reproduces
// prompts/042-kopia-paths-diff-pim-divergence-not-staleness.md's root cause
// and its fix: an interruption partway through reconciling a directory's
// children (error, panic, cancellation, crash — a ReadDir failure stands in
// for all of them here) must leave that directory's own Base at its OLD
// ObjectID, not the new one, so a later retry's changed check reprocesses
// the whole subtree from scratch instead of silently skipping it forever.
//
// Tree: root -> A -> x. A and x both advance (A1->A2, X1->X2) in the same
// rebase; x's own ReadDir is deliberately left unconfigured so recursing
// into it fails, interrupting A's reconciliation before A's own AdvanceBase
// (which — per the fix — now runs only after that recursive call returns).
func TestRebaseDirSelfHealsAfterInterruptedChildRegistration(t *testing.T) {
	// object.ID requires hex-decodable content hashes (Kopia validates on
	// decode), so placeholders use digit strings rather than the A1/X2-style
	// names used in comments/variable names below.
	const (
		objR1 = "1111111111" // root, before
		objR2 = "2222222222" // root, after
		objA1 = "3333333333" // A, before
		objA2 = "4444444444" // A, after
		objX1 = "5555555555" // x, before
		objX2 = "6666666666" // x, after
		objF1 = "7777777777" // newfile.txt
	)

	ctx := context.Background()
	st := newFakeStore(t, objR1)

	aID, err := st.Register(store.RootID, entryJSON("A", snapshot.EntryTypeDirectory, objA1))
	if err != nil {
		t.Fatalf("Register A: %v", err)
	}

	xID, err := st.Register(aID, entryJSON("x", snapshot.EntryTypeDirectory, objX1))
	if err != nil {
		t.Fatalf("Register x: %v", err)
	}

	baseObjectID := func(t *testing.T, id string) string {
		t.Helper()

		rec, ok := st.Get(id)
		if !ok {
			t.Fatalf("Get(%s): not found", id)
		}

		de, err := DecodeDirEntry(rec.Base)
		if err != nil {
			t.Fatalf("decode base of %s: %v", id, err)
		}

		return de.ObjectID.String()
	}

	// Attempt 1: A and x both change, but x's new ObjectID is deliberately
	// unconfigured in the fake reader, so recursing into it fails.
	r1 := newFakeDirReader()
	r1.set(objR2, entryJSON("A", snapshot.EntryTypeDirectory, objA2))
	r1.set(objA2, entryJSON("x", snapshot.EntryTypeDirectory, objX2))
	// objX2 deliberately not configured: the interruption point.

	if _, err := Rebase(ctx, r1, st, entryJSON("", snapshot.EntryTypeDirectory, objR2), "manifest-2", time.Now()); err == nil {
		t.Fatal("Rebase: want an error from the unconfigured X2 read, got nil")
	}

	if got := baseObjectID(t, aID); got != objA1 {
		t.Errorf("after interrupted rebase, A's Base ObjectID = %q; want unchanged %q (self-healing requires this)", got, objA1)
	}

	if got := baseObjectID(t, xID); got != objX1 {
		t.Errorf("after interrupted rebase, x's Base ObjectID = %q; want unchanged %q", got, objX1)
	}

	// Attempt 2 (retry): same targets, this time X2 is fully configured with
	// a new child. Under the pre-fix ordering this would silently no-op — A's
	// Base would already read objA2 from attempt 1, so the changed check
	// above would skip A (and thus x) entirely, forever. The fix requires
	// this retry to reprocess A and x from scratch and pick up the new child.
	r2 := newFakeDirReader()
	r2.set(objR2, entryJSON("A", snapshot.EntryTypeDirectory, objA2))
	r2.set(objA2, entryJSON("x", snapshot.EntryTypeDirectory, objX2))
	r2.set(objX2, entryJSON("newfile.txt", snapshot.EntryTypeFile, objF1))

	res, err := Rebase(ctx, r2, st, entryJSON("", snapshot.EntryTypeDirectory, objR2), "manifest-3", time.Now())
	if err != nil {
		t.Fatalf("retry Rebase: %v", err)
	}

	if got := baseObjectID(t, aID); got != objA2 {
		t.Errorf("after retry, A's Base ObjectID = %q; want %q", got, objA2)
	}

	if got := baseObjectID(t, xID); got != objX2 {
		t.Errorf("after retry, x's Base ObjectID = %q; want %q", got, objX2)
	}

	newFileID, ok := st.ChildID(xID, "newfile.txt")
	if !ok {
		t.Fatal("retry did not register x's new child newfile.txt — the exact 042 data shape (a real child left permanently unregistered)")
	}

	if !contains(res.Added, newFileID) {
		t.Errorf("newfile.txt registered but not reported in res.Added: %+v", res)
	}
}
