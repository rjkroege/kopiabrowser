package session

// prompts/150 (120 sub-prompt B step 1): a property test for dir.enumerate.
// Random create / rename / reparent / delete steps on one session (A),
// interleaved with rebases onto snapshots a second client (B) commits, with
// every directory re-listed after every step. Invariants (120 I1, I2):
//
//   - names are unique within a listing, and every child's parent is the
//     directory listed;
//   - the listing is exactly the model's live children (A's own items plus
//     B's committed files once A has rebased), with stable IDs;
//   - no tombstone and no package descendant is ever listed, and listing a
//     package itself lists nothing (fileproviderd knows a package as one
//     item, design.md §5.2);
//   - the `.metadata_never_index` sentinel is present, once, iff the
//     directory is named `.git`;
//   - every listed item agrees with item.get on identity, name, parent and
//     type (the full field-by-field comparison is sub-prompt A's, 146).
//
// Runs on fakeRepo (no fixture). B only adds, edits and deletes its own "b-"
// files in root and in "ext", which A never touches, so the expected merge is
// a plain union.
//
// propCommitMovesBeforeRebase: A commits an uncommitted rename or reparent
// before rebasing, and B rebases onto that commit before its own edits. With
// it off, this test finds a rebase bug (prompts/150 "New bugs"): rebaseDir
// matches a moved record by its current name, so an external commit that
// changes the destination directory forgets the moved item (the name isn't in
// the new listing), or swaps in another item's Base when the name is (a
// rename onto a deleted base name).

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

type propNode struct {
	id, name, parent string
	kind             string // "f", "d", or "p" (package)
}

type propBFile struct {
	dir  string // "root" or "ext", by A's IDs
	name string
	bID  string
}

type enumProp struct {
	t       *testing.T
	m       *Manager
	a, b    uint64
	s       *Session
	rng     *rand.Rand
	nodes   map[string]*propNode
	extID   string
	bExtID  string
	bFiles  []propBFile
	visible map[string][]string // dir ID -> B's names A has rebased onto
	bSeq    int
	moved   bool // a rename or reparent since A's last commit
	history []string
}

// tryCall is call without the failure: it returns the error code instead.
func tryCall(t *testing.T, m *Manager, req map[string]any) (json.RawMessage, string) {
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
		return nil, resp.Error.Code
	}

	return resp.Result, ""
}

// enumerateList is enumerate without the by-name map, so duplicates show.
func enumerateList(t *testing.T, m *Manager, handle uint64, itemID string) []Item {
	t.Helper()

	var out struct {
		Items []Item `json:"items"`
	}

	mustUnmarshal(t, call(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	}), &out)

	return out.Items
}

// propCommitMovesBeforeRebase: see the file comment. Turn it off to
// reproduce the rebase-of-moved-records bug.
const propCommitMovesBeforeRebase = true

// propBundle is a package bundle without writeBundle's symlink, which the
// fake's snapshot doesn't model.
func propBundle(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "bundle")
	for rel, content := range nibFiles {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

var propNames = []string{"a", "b", "c", "d0", "d1", ".git", "x y"}

func (p *enumProp) logf(format string, args ...any) {
	p.history = append(p.history, fmt.Sprintf(format, args...))
}

func (p *enumProp) fatalf(format string, args ...any) {
	p.t.Helper()
	p.t.Fatalf("%s\nhistory:\n  %s", fmt.Sprintf(format, args...), strings.Join(p.history, "\n  "))
}

func (p *enumProp) create(parent, name, kind string) string {
	p.t.Helper()

	args := map[string]any{"parentID": parent, "name": name, "type": "d"}

	switch kind {
	case "f":
		args["type"] = "f"
		args["contentPath"] = writeTemp(p.t, "content of "+name)
	case "p":
		args["contentPath"] = propBundle(p.t)
		args["packageType"] = nibType
	}

	res, code := tryCall(p.t, p.m, map[string]any{"op": "item.create", "handle": p.a, "args": args})
	want := ""
	if p.childNamed(parent, name) {
		want = CodeAlreadyExists
	}

	p.logf("create %s %q in %s -> %q", kind, name, parent, code)

	if code != want {
		p.fatalf("create %q in %s: code %q, want %q", name, parent, code, want)
	}

	if code != "" {
		return ""
	}

	it := decodeItem(p.t, res)
	p.nodes[it.ID] = &propNode{id: it.ID, name: name, parent: parent, kind: kind}

	return it.ID
}

func (p *enumProp) childNamed(parent, name string) bool {
	for _, n := range p.nodes {
		if n.parent == parent && n.name == name {
			return true
		}
	}

	return false
}

// dirs lists the directories A may create into or move into: root and every
// A-owned plain directory except ext.
func (p *enumProp) dirs() []string {
	out := []string{"root"}

	for _, n := range p.sortedNodes() {
		if n.kind == "d" && n.id != p.extID {
			out = append(out, n.id)
		}
	}

	return out
}

// movable lists the A-owned items A may rename, move or delete.
func (p *enumProp) movable() []*propNode {
	var out []*propNode

	for _, n := range p.sortedNodes() {
		if n.id != p.extID {
			out = append(out, n)
		}
	}

	return out
}

func (p *enumProp) sortedNodes() []*propNode {
	out := make([]*propNode, 0, len(p.nodes))
	for _, n := range p.nodes {
		out = append(out, n)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })

	return out
}

// within reports whether id is anc or under it.
func (p *enumProp) within(id, anc string) bool {
	for cur := id; cur != "" && cur != "root"; {
		if cur == anc {
			return true
		}

		n, ok := p.nodes[cur]
		if !ok {
			return false
		}

		cur = n.parent
	}

	return anc == "root"
}

// holderOf is the A node named name under parent, or nil.
func (p *enumProp) holderOf(parent, name string) *propNode {
	for _, n := range p.nodes {
		if n.parent == parent && n.name == name {
			return n
		}
	}

	return nil
}

// parked follows a holder that a rename onto its name parked under a hidden
// temporary name (prompts/158, decision 23): the model takes the name
// item.get now reports.
func (p *enumProp) parked(holder *propNode) {
	p.t.Helper()

	if holder == nil {
		return
	}

	it := itemFrom(p.t, call(p.t, p.m, map[string]any{"op": "item.get", "handle": p.a,
		"args": map[string]any{"itemID": holder.id}}))

	if !strings.HasPrefix(it.Name, store.ParkedNamePrefix) || it.Parent != holder.parent {
		p.fatalf("holder %s (%q) after the collision: %q under %s, want a parked name under %s", holder.id, holder.name, it.Name, it.Parent, holder.parent)
	}

	p.logf("  parked %s %q as %q", holder.id, holder.name, it.Name)
	holder.name = it.Name
}

// A rename or reparent onto a held name succeeds and parks the holder; it
// used to be CodeAlreadyExists (prompts/158).
func (p *enumProp) rename(n *propNode, name string) {
	p.t.Helper()

	holder := p.holderOf(n.parent, name)

	_, code := tryCall(p.t, p.m, map[string]any{"op": "item.modify", "handle": p.a,
		"args": map[string]any{"itemID": n.id, "newName": name}})

	p.logf("rename %s %q -> %q -> %q", n.id, n.name, name, code)

	if code != "" {
		p.fatalf("rename %s to %q: code %q, want success", n.id, name, code)
	}

	p.parked(holder)
	n.name = name
	p.moved = true
}

func (p *enumProp) reparent(n *propNode, parent string) {
	p.t.Helper()

	holder := p.holderOf(parent, n.name)

	_, code := tryCall(p.t, p.m, map[string]any{"op": "item.modify", "handle": p.a,
		"args": map[string]any{"itemID": n.id, "newParentID": parent}})

	p.logf("reparent %s %q from %s to %s -> %q", n.id, n.name, n.parent, parent, code)

	if code != "" {
		p.fatalf("reparent %s to %s: code %q, want success", n.id, parent, code)
	}

	p.parked(holder)
	n.parent = parent
	p.moved = true
}

func (p *enumProp) remove(n *propNode) {
	p.t.Helper()

	_, code := tryCall(p.t, p.m, map[string]any{"op": "item.delete", "handle": p.a,
		"args": map[string]any{"itemID": n.id, "recursive": true}})

	p.logf("delete %s %q -> %q", n.id, n.name, code)

	if code != "" {
		p.fatalf("delete %s: code %q", n.id, code)
	}

	var gone []string

	for _, o := range p.sortedNodes() {
		if p.within(o.id, n.id) {
			gone = append(gone, o.id)
		}
	}

	for _, id := range gone {
		delete(p.nodes, id)
	}
}

// externalCommit has B add, edit or delete its own files, commit, and A rebase
// onto the result.
func (p *enumProp) externalCommit() {
	p.t.Helper()

	if propCommitMovesBeforeRebase && p.moved {
		commit(p.t, p.m, p.a)
		rebase(p.t, p.m, p.b)
		p.moved = false
		p.logf("A commit (moves), B rebase")
	}

	for k := 1 + p.rng.Intn(3); k > 0; k-- {
		switch op := p.rng.Intn(3); {
		case op == 0 || len(p.bFiles) == 0:
			dir, bDir := "root", "root"
			if p.rng.Intn(2) == 0 {
				dir, bDir = p.extID, p.bExtID
			}

			p.bSeq++
			name := fmt.Sprintf("b-%d", p.bSeq)
			it := createFile(p.t, p.m, p.b, bDir, name, "external "+name)
			p.bFiles = append(p.bFiles, propBFile{dir: dir, name: name, bID: it.ID})
			p.logf("B create %q in %s", name, dir)
		case op == 1:
			f := p.bFiles[p.rng.Intn(len(p.bFiles))]
			call(p.t, p.m, map[string]any{"op": "item.modify", "handle": p.b,
				"args": map[string]any{"itemID": f.bID, "contentPath": writeTemp(p.t, fmt.Sprintf("edit %d", p.bSeq))}})
			p.logf("B edit %q", f.name)
		default:
			i := p.rng.Intn(len(p.bFiles))
			f := p.bFiles[i]
			call(p.t, p.m, map[string]any{"op": "item.delete", "handle": p.b,
				"args": map[string]any{"itemID": f.bID}})
			p.bFiles = append(p.bFiles[:i], p.bFiles[i+1:]...)
			p.logf("B delete %q", f.name)
		}
	}

	commit(p.t, p.m, p.b)
	rebase(p.t, p.m, p.a)
	p.logf("A rebase")

	p.visible = map[string][]string{}
	for _, f := range p.bFiles {
		p.visible[f.dir] = append(p.visible[f.dir], f.name)
	}
}

func (p *enumProp) dirName(id string) string {
	if n, ok := p.nodes[id]; ok {
		return n.name
	}

	return ""
}

// check lists every directory and asserts the invariants above.
func (p *enumProp) check() {
	p.t.Helper()

	all := append(p.dirs(), p.extID)

	for _, dir := range all {
		items := enumerateList(p.t, p.m, p.a, dir)

		want := map[string]string{} // name -> A's ID, or "" for a B file / the sentinel
		for _, n := range p.nodes {
			if n.parent == dir {
				want[n.name] = n.id
			}
		}

		for _, name := range p.visible[dir] {
			want[name] = ""
		}

		isGit := p.dirName(dir) == ".git"
		if isGit {
			want[neverIndexSentinelName] = ""
		}

		seen := map[string]bool{}

		for _, it := range items {
			if seen[it.Name] {
				p.fatalf("dir %s lists %q twice: %+v", dir, it.Name, items)
			}

			seen[it.Name] = true

			if it.Parent != dir {
				p.fatalf("dir %s lists %q (%s) with parent %q", dir, it.Name, it.ID, it.Parent)
			}

			wantID, ok := want[it.Name]
			if !ok {
				p.fatalf("dir %s lists unexpected %q (%s)", dir, it.Name, it.ID)
			}

			if wantID != "" && it.ID != wantID {
				p.fatalf("dir %s lists %q as %s, want the stable ID %s", dir, it.Name, it.ID, wantID)
			}

			if it.Name == neverIndexSentinelName {
				if it.ID != neverIndexSentinelIDFor(dir) || it.Type != "f" {
					p.fatalf("dir %s: sentinel %+v", dir, it)
				}

				continue
			}

			rec, ok := p.s.st.Get(it.ID)
			if !ok || rec.Tombstone {
				p.fatalf("dir %s lists %q (%s), which has no live record (tombstone=%v)", dir, it.Name, it.ID, rec.Tombstone)
			}

			if root, inside := p.s.packageRootOf(it.ID); inside {
				p.fatalf("dir %s lists %q (%s) from inside package %s", dir, it.Name, it.ID, root)
			}

			got := itemGet(p.t, p.m, p.a, it.ID)
			if got.ID != it.ID || got.Name != it.Name || got.Parent != it.Parent || got.Type != it.Type {
				p.fatalf("dir %s: enumerate %+v disagrees with item.get %+v", dir, it, got)
			}
		}

		for name := range want {
			if !seen[name] {
				p.fatalf("dir %s (%q) is missing %q; listed %+v", dir, p.dirName(dir), name, items)
			}
		}
	}

	// A package is one item to fileproviderd: listing it shows nothing.
	for _, n := range p.sortedNodes() {
		if n.kind != "p" {
			continue
		}

		if items := enumerateList(p.t, p.m, p.a, n.id); len(items) != 0 {
			p.fatalf("package %s (%q) lists %d descendant(s): %+v", n.id, n.name, len(items), items)
		}
	}
}

func (p *enumProp) step() {
	p.t.Helper()

	movable := p.movable()

	switch r := p.rng.Intn(10); {
	case r < 3 || len(movable) == 0:
		kinds := []string{"f", "f", "d", "d", "p"}
		dirs := p.dirs()
		p.create(dirs[p.rng.Intn(len(dirs))], propNames[p.rng.Intn(len(propNames))], kinds[p.rng.Intn(len(kinds))])
	case r < 5:
		n := movable[p.rng.Intn(len(movable))]
		if name := propNames[p.rng.Intn(len(propNames))]; name != n.name {
			p.rename(n, name)
		}
	case r < 7:
		n := movable[p.rng.Intn(len(movable))]
		dirs := p.dirs()
		if to := dirs[p.rng.Intn(len(dirs))]; to != n.parent && !p.within(to, n.id) {
			p.reparent(n, to)
		}
	case r < 8:
		p.remove(movable[p.rng.Intn(len(movable))])
	default:
		p.externalCommit()
	}
}

func TestDirEnumerateProperty(t *testing.T) {
	seeds, steps := 12, 80
	if testing.Short() {
		seeds, steps = 3, 40
	}

	for seed := int64(1); seed <= int64(seeds); seed++ {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			m := NewManager()
			a, fake := newFakeSession(t, m)
			s, _ := m.session(a)

			p := &enumProp{t: t, m: m, a: a, s: s, rng: rand.New(rand.NewSource(seed)),
				nodes: map[string]*propNode{}, visible: map[string][]string{}}

			// The base: a small tree, committed by A before anything moves.
			d0 := p.create("root", "d0", "d")
			d1 := p.create("root", "d1", "d")
			git := p.create("root", ".git", "d")
			p.extID = p.create("root", "ext", "d")
			p.create("root", "f0", "f")
			p.create(d0, "f1", "f")
			p.create(d0, "f2", "f")
			sub := p.create(d1, "sub", "d")
			p.create(sub, "f3", "f")
			p.create(git, "HEAD", "f")
			commit(t, m, a)
			p.logf("A commit (base)")

			p.b = openOnFake(t, m, fake, s.source)
			p.bExtID = resolvePath(t, m, p.b, "ext")

			// A package, dirty from here on.
			p.create(d0, "MainMenu.nib", "p")

			p.check()

			for i := 0; i < steps; i++ {
				p.step()
				p.check()
			}
		})
	}
}
