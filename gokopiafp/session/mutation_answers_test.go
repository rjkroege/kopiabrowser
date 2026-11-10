package session

// prompts/148 (120 sub-prompts H, I, J; 121 items 1 and 10): what item.create,
// item.modify and item.delete answer, checked against
// NSFileProviderReplicatedExtension.h.

import (
	"sort"
	"strings"
	"testing"
)

// deleteItemReq is an item.delete request.
func deleteItemReq(handle uint64, id string, recursive bool) map[string]any {
	return map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": id, "recursive": recursive},
	}
}

// deleteItem, "Error cases": "If the deletion targets an item that is
// unknown from the extension because that item may have already been
// deleted remotely, then the extension should report a success." Before
// 148 this was op-failed, which Swift maps to .serverUnreachable: retried
// forever (121 item 1).
func TestDeleteUnknownItemReportsSuccess(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	// An ID the store never allocated.
	call(t, m, deleteItemReq(handle, "i-never-allocated", false))
	call(t, m, deleteItemReq(handle, "i-never-allocated", true))

	// A local file deleted twice: the second delete targets an unknown item.
	created := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "gone-twice.txt", "type": "f", "contentPath": writeTemp(t, "x")},
	}))

	call(t, m, deleteItemReq(handle, created.ID, false))
	call(t, m, deleteItemReq(handle, created.ID, false))

	// A snapshot file deleted twice: the first leaves a tombstone.
	readme := enumerate(t, m, handle, "root")["README.txt"]
	call(t, m, deleteItemReq(handle, readme.ID, false))
	call(t, m, deleteItemReq(handle, readme.ID, false))

	// Still gone: the success did not bring anything back.
	if _, ok := enumerate(t, m, handle, "root")["README.txt"]; ok {
		t.Error("README.txt listed again after the repeated delete")
	}

	callExpectError(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": created.ID}}, CodeNotFound)

	// The never-index sentinel short-circuit stays a success too.
	call(t, m, deleteItemReq(handle, neverIndexSentinelIDFor("root"), false))

	// The root is not "unknown": it stays a failure (refused, prompts/153).
	callExpectError(t, m, deleteItemReq(handle, "root", false), CodeRefused)
}

// A read-only domain still refuses first, even for an unknown item: the
// refusal (.deletionRejected in Swift) comes before any store lookup.
func TestDeleteUnknownItemOnReadOnlyDomainIsRefused(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, true)

	callExpectError(t, m, deleteItemReq(handle, "i-never-allocated", false), CodeReadOnly)
}

// deleteItem: "If the deletion is recursive the provider should take care of
// reporting the deletion of all the deleted items through the working set."
// The purged descendants go to the change feed's removals; a package's own
// descendants never do (design.md §5.2: fileproviderd never sees them).
func TestRecursiveDeleteReportsPurgedDescendants(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	mk := func(parent, name, typ string) Item {
		args := map[string]any{"parentID": parent, "name": name, "type": typ}
		if typ == "f" {
			args["contentPath"] = writeTemp(t, name)
		}

		return itemFrom(t, call(t, m, map[string]any{"op": "item.create", "handle": handle, "args": args}))
	}

	tree := mk("root", "tree148", "d")
	a := mk(tree.ID, "a.txt", "f")
	sub := mk(tree.ID, "sub", "d")
	b := mk(sub.ID, "b.txt", "f")

	pkg := decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": tree.ID, "name": "MainMenu.nib", "type": "d",
			"contentPath": writeBundle(t, nibFiles), "packageType": nibType,
		},
	}))

	var pkgKids []string
	for _, rec := range s.st.ChildrenOf(pkg.ID) {
		pkgKids = append(pkgKids, rec.ID)
	}

	if len(pkgKids) == 0 {
		t.Fatal("the package has no stored children; the test needs some")
	}

	s.drainItemRemovals()
	s.drainItemUpdates()

	call(t, m, deleteItemReq(handle, tree.ID, true))

	removed := s.drainItemRemovals()
	sort.Strings(removed)

	want := []string{a.ID, sub.ID, b.ID, pkg.ID}
	sort.Strings(want)

	if strings.Join(removed, ",") != strings.Join(want, ",") {
		t.Errorf("working-set removals after a recursive delete = %v; want the purged descendants %v", removed, want)
	}

	for _, k := range pkgKids {
		for _, r := range removed {
			if r == k {
				t.Errorf("package descendant %q reported as removed", k)
			}
		}
	}

	// Deleting a package on its own (always recursive, package.go) reports
	// none of its descendants.
	pkg2 := decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "MainMenu.nib", "type": "d",
			"contentPath": writeBundle(t, nibFiles), "packageType": nibType,
		},
	}))

	s.drainItemRemovals()

	call(t, m, deleteItemReq(handle, pkg2.ID, false))

	if removed := s.drainItemRemovals(); len(removed) != 0 {
		t.Errorf("deleting a package reported %v as removed; want nothing", removed)
	}

	// A non-recursive delete reports nothing either: there is nothing else.
	leaf := mk("root", "leaf148.txt", "f")
	call(t, m, deleteItemReq(handle, leaf.ID, false))

	if removed := s.drainItemRemovals(); len(removed) != 0 {
		t.Errorf("a plain delete reported %v as removed; want nothing", removed)
	}
}

// 120 sub-prompt I step 5: Swift sets packageType = contentType.identifier
// on every contents change, files included. For a file, Go ignores it: the
// item stays a plain file with no package type, and the new bytes land.
func TestModifyFileContentsIgnoresPackageType(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	f := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "notes148.txt", "type": "f", "contentPath": writeTemp(t, "v1")},
	}))

	got := itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": f.ID, "contentPath": writeTemp(t, "version two"), "packageType": "public.plain-text"},
	}))

	if got.Type != "f" || got.PackageType != "" || got.Size != int64(len("version two")) {
		t.Errorf("modified file: type=%q packageType=%q size=%d; want f, none, %d", got.Type, got.PackageType, got.Size, len("version two"))
	}

	again := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": f.ID}}))
	if again.Type != "f" || again.PackageType != "" {
		t.Errorf("item.get after modify: type=%q packageType=%q", again.Type, again.PackageType)
	}

	if e := enumerate(t, m, handle, "root")["notes148.txt"]; e.PackageType != "" {
		t.Errorf("dir.enumerate after modify: packageType=%q", e.PackageType)
	}

	// The same on a snapshot file (a Base, no delta yet).
	readme := enumerate(t, m, handle, "root")["README.txt"]
	got = itemFrom(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": readme.ID, "contentPath": writeTemp(t, "readme v2"), "packageType": "public.plain-text"},
	}))

	if got.Type != "f" || got.PackageType != "" {
		t.Errorf("modified README.txt: type=%q packageType=%q", got.Type, got.PackageType)
	}
}

// 120 sub-prompt I step 2 / invariant I6 for fileSystemFlags (prompts/117):
// fileproviderd sends only the owner's rwx. Whatever owner bits a chmod asks
// for come back in the returned item (and item.get), so the flags match the
// request and nothing is pushed back to disk. Group and other are zeroed.
// No owner bits at all (chmod 000) can't be stored: the item keeps its mode
// (a documented limit, design.md Q5).
func TestChmodOwnerBitsRoundTrip(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	for _, start := range []struct {
		name string
		make func() Item
	}{
		{"local", func() Item {
			return itemFrom(t, call(t, m, map[string]any{
				"op": "item.create", "handle": handle,
				"args": map[string]any{"parentID": "root", "name": "chmod148.sh", "type": "f", "contentPath": writeTemp(t, "#!/bin/sh\n"), "userMode": 0o600},
			}))
		}},
		{"snapshot", func() Item { return enumerate(t, m, handle, "root")["README.txt"] }},
	} {
		it := start.make()

		for _, user := range []uint32{0o700, 0o600, 0o500, 0o400, 0o200, 0o300} {
			got := itemFrom(t, call(t, m, map[string]any{
				"op": "item.modify", "handle": handle,
				"args": map[string]any{"itemID": it.ID, "userMode": user},
			}))

			if got.Mode != user {
				t.Errorf("%s: chmod to owner bits %#o returned mode %#o; want %#o (owner bits as asked, group/other zero)", start.name, user, got.Mode, user)
			}

			back := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": it.ID}}))
			if back.Mode != got.Mode {
				t.Errorf("%s: item.get mode %#o differs from the modify answer %#o", start.name, back.Mode, got.Mode)
			}
		}

		got := itemFrom(t, call(t, m, map[string]any{
			"op": "item.modify", "handle": handle,
			"args": map[string]any{"itemID": it.ID, "userMode": 0},
		}))

		if got.Mode != 0o300 {
			t.Errorf("%s: chmod 000 changed the mode to %#o; want it kept (%#o)", start.name, got.Mode, 0o300)
		}
	}
}

// 120 sub-prompt I step 4. modifyItem, "Structural consistency and Cycle
// handling": "the provider must validate that the call of modifyItem is not
// creating a cycle with a change it observed from the server. If such a
// cycle is detected, the provider must fix the conflict by breaking the
// cycle". A rebase never reparents an existing ID (kopia has no moves: an
// external rename is a remove plus an add with a new ID), so a cycle can
// only come from a modify that asks for one. This is that modify: moving a
// directory under its own child must be refused, not stored.
func TestReparentIntoOwnDescendantIsRefused(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	mkdir := func(parent, name string) Item {
		return itemFrom(t, call(t, m, map[string]any{
			"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": parent, "name": name, "type": "d"},
		}))
	}

	a := mkdir("root", "cycleA148")
	b := mkdir(a.ID, "cycleB148")
	c := mkdir(b.ID, "cycleC153")

	reparent := func(id, parent string) map[string]any {
		return map[string]any{
			"op": "item.modify", "handle": handle,
			"args": map[string]any{"itemID": id, "newParentID": parent},
		}
	}

	// Under its own child, its own grandchild, and itself: each would make a
	// cycle. prompts/153: a permanent "refused" (.cannotSynchronize in
	// Swift), not op-failed (.serverUnreachable, retried forever).
	callExpectError(t, m, reparent(a.ID, b.ID), CodeRefused)
	callExpectError(t, m, reparent(a.ID, c.ID), CodeRefused)
	callExpectError(t, m, reparent(a.ID, a.ID), CodeRefused)

	// Nothing moved.
	if got := enumerate(t, m, handle, "root")["cycleA148"]; got.ID != a.ID {
		t.Errorf("root/cycleA148 = %q, want %q (the refused move changed the tree)", got.ID, a.ID)
	}

	if got := enumerate(t, m, handle, a.ID)["cycleB148"]; got.ID != b.ID {
		t.Errorf("cycleA148/cycleB148 = %q, want %q", got.ID, b.ID)
	}
}

// prompts/153: the new parent of a move must be a live directory. A file
// can't hold children, and a deleted directory (a tombstone in the store) is
// gone: either move would put the item where no listing and no snapshot
// reaches it.
func TestReparentUnderFileOrDeletedDirIsRefused(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	mover := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "mover153.txt", "type": "f", "contentPath": writeTemp(t, "m")},
	}))

	file := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "notadir153.txt", "type": "f", "contentPath": writeTemp(t, "f")},
	}))

	// A snapshot directory, deleted: the store keeps it as a tombstone.
	docs := enumerate(t, m, handle, "root")["docs"]
	call(t, m, deleteItemReq(handle, docs.ID, true))

	reparent := func(parent string) map[string]any {
		return map[string]any{
			"op": "item.modify", "handle": handle,
			"args": map[string]any{"itemID": mover.ID, "newParentID": parent},
		}
	}

	callExpectError(t, m, reparent(file.ID), CodeRefused)
	callExpectError(t, m, reparent(docs.ID), CodeRefused)

	if got := enumerate(t, m, handle, "root")["mover153.txt"]; got.ID != mover.ID {
		t.Errorf("root/mover153.txt = %q, want %q (the refused move changed the tree)", got.ID, mover.ID)
	}
}

// prompts/153 (from 148): deleting the root can never succeed, so it is a
// permanent "refused" (.deletionRejected in Swift), not op-failed.
func TestDeleteRootIsRefused(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	callExpectError(t, m, deleteItemReq(handle, "root", false), CodeRefused)
	callExpectError(t, m, deleteItemReq(handle, "root", true), CodeRefused)
}
