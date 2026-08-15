// childaudit cross-checks a KopiaBrowser metadata store's registered
// directory children against what each directory's own recorded Base
// ObjectID structurally contains in the backing kopia repository — the
// remedial audit proposed by
// prompts/042-kopia-paths-diff-pim-divergence-not-staleness.md.
//
// kopia is content-addressed: a directory's Base ObjectID is supposed to
// deterministically imply its full, correct child set. A directory whose
// registered (locally tracked) children are missing some of what its own
// Base ObjectID actually contains is one accidental local edit away from
// silently, permanently dropping that content from the backing repository —
// see 042 for the exact mechanism (an interrupted gokopiafp/rebase.go
// rebaseDir pass, fixed by reordering AdvanceBase to happen after, not
// before, a directory's children are fully reconciled). This tool finds any
// directory already left in that state, whether by that bug or otherwise.
//
// Read-only against both the store (bolt.Options{ReadOnly: true}, same
// posture as cmd/kvdump) and the repository (gokopiafp.OpenRepository, same
// posture as cmd/kopia-paths); safe to run against a live domain — it never
// writes to store.bbolt or the repository.
//
// Usage:
//
//	childaudit -store <path-to-store.bbolt> -config <kopia-config-path> [-password <pw>] [-root <domain-relative-path>] [-workers N] [-json]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// dirNode is one directory record from the local store, flattened into a
// walkable list before any repository call is made — so the (potentially
// very large) local walk costs nothing but memory, and only directories
// that actually need a repository ReadDir cost a network round trip.
type dirNode struct {
	id, path string
	rec      store.Record
}

// finding reports one directory whose registered children disagree with
// what its own recorded Base ObjectID actually contains.
//
// Registered distinguishes the two very different shapes this produces: a
// directory nobody has ever browsed has Registered == 0 and every real
// child listed as Missing — expected, lazy, not a bug (dir.enumerate faults
// it in correctly on first access). A directory with 0 < Registered <
// len(true children) is the actual 042 signature: something (an
// interrupted rebaseDir pass, or a partial FileProvider enumeration) left
// it stuck between "some children known" and "fully listed," which won't
// self-correct until its own Base ObjectID changes again or it's browsed
// directly. Partial is true for that second, actionable case.
type finding struct {
	ID         string   `json:"id"`
	Path       string   `json:"path"`
	ObjectID   string   `json:"objectId"`
	Registered int      `json:"registered"`
	Partial    bool     `json:"partial"`
	Missing    []string `json:"missing,omitempty"` // real children: not registered, not tombstoned
	Extra      []string `json:"extra,omitempty"`   // registered, clean (not dirty), but the repo no longer has them
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("childaudit", flag.ContinueOnError)
	fs.SetOutput(stderr)

	storePath := fs.String("store", "", "path to store.bbolt (required)")
	configPath := fs.String("config", "", "path to kopia repository config (required)")
	password := fs.String("password", "", "repository password (default: $KOPIA_PASSWORD, then system kopia's persisted credentials)")
	root := fs.String("root", "", "domain-relative path to scope the audit (default: whole store)")
	workers := fs.Int("workers", 8, "concurrent repository ReadDir calls")
	jsonOut := fs.Bool("json", false, "emit findings as ndjson instead of human-readable text")
	all := fs.Bool("all", false, "also report directories with 0 registered children (ordinary never-browsed dirs, not a bug — noisy)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *storePath == "" || *configPath == "" {
		fmt.Fprintln(stderr, "childaudit: -store and -config are required")
		fs.Usage()

		return 2
	}

	items, err := loadItems(*storePath)
	if err != nil {
		fmt.Fprintf(stderr, "childaudit: %v\n", err)
		return 1
	}

	children := buildChildren(items)
	tombstones := buildTombstones(items)

	rootID, rootPath, err := resolveRoot(items, children, *root)
	if err != nil {
		fmt.Fprintf(stderr, "childaudit: %v\n", err)
		return 1
	}

	dirs := flattenDirs(items, children, rootID, rootPath)
	fmt.Fprintf(stderr, "childaudit: %d directories to check under %q\n", len(dirs), rootPathLabel(*root))

	r, err := gokopiafp.OpenRepository(ctx, *configPath, resolvePassword(*password, *configPath))
	if err != nil {
		fmt.Fprintf(stderr, "childaudit: opening repository: %v\n", err)
		return 1
	}
	defer r.Close(ctx) //nolint:errcheck

	rawFindings, readErrs := auditAll(ctx, r, dirs, children, items, tombstones, *workers, stderr)

	var findings []finding

	unbrowsed := 0

	for _, f := range rawFindings {
		if f.Registered == 0 {
			unbrowsed++

			if !*all {
				continue
			}
		}

		findings = append(findings, f)
	}

	sort.Slice(findings, func(i, j int) bool { return findings[i].Path < findings[j].Path })

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		for _, f := range findings {
			enc.Encode(f) //nolint:errcheck
		}
	} else {
		for _, f := range findings {
			tag := "STALE-EXTRA"
			switch {
			case f.Registered == 0:
				tag = "unbrowsed"
			case f.Partial:
				tag = "PARTIAL-GAP"
			}

			fmt.Fprintf(stdout, "[%s] %s (%s)  obj=%s  registered=%d\n", tag, f.Path, f.ID, f.ObjectID, f.Registered)
			if len(f.Missing) > 0 {
				fmt.Fprintf(stdout, "  missing (real, unregistered, not tombstoned): %s\n", strings.Join(f.Missing, ", "))
			}
			if len(f.Extra) > 0 {
				fmt.Fprintf(stdout, "  extra (registered, clean, repo no longer has): %s\n", strings.Join(f.Extra, ", "))
			}
		}
	}

	partial := 0

	for _, f := range rawFindings {
		if f.Partial {
			partial++
		}
	}

	fmt.Fprintf(stderr, "childaudit: checked %d directories — %d partial-gap (actionable), %d unbrowsed (expected, %s), %d ReadDir errors\n",
		len(dirs), partial, unbrowsed, map[bool]string{true: "shown", false: "hidden, use -all to show"}[*all], readErrs)

	if partial > 0 || readErrs > 0 {
		return 1
	}

	return 0
}

// resolvePassword tries, in order: the -password flag, the KOPIA_PASSWORD
// env var, and a pre-existing system kopia install's persisted credentials
// for configPath (systemauth.go, copied from cmd/kopia-paths).
func resolvePassword(flagValue, configPath string) string {
	if flagValue != "" {
		return flagValue
	}

	if v := os.Getenv("KOPIA_PASSWORD"); v != "" {
		return v
	}

	if pw, ok := systemKopiaPassword(configPath); ok {
		return pw
	}

	return ""
}

func rootPathLabel(root string) string {
	if root == "" {
		return "/ (whole store)"
	}

	return root
}

// loadItems reads every record in the items bucket. Read-only, single
// transaction; costs O(store), same as cmd/kvdump's unfiltered dump.
func loadItems(dbPath string) (map[string]store.Record, error) {
	db, err := bolt.Open(dbPath, 0o600, &bolt.Options{ReadOnly: true, Timeout: 3 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("opening store: %w", err)
	}
	defer db.Close() //nolint:errcheck

	items := map[string]store.Record{}

	err = db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("items"))
		if b == nil {
			return fmt.Errorf("store has no items bucket")
		}

		return b.ForEach(func(k, v []byte) error {
			var rec store.Record
			if err := json.Unmarshal(v, &rec); err != nil {
				return fmt.Errorf("decoding item %s: %w", k, err)
			}

			items[string(k)] = rec

			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	return items, nil
}

// buildChildren indexes non-tombstone records by their current ParentID —
// equivalent to store.Store.ChildrenOf, without the pending-write overlay
// (none exists once written to a fully drained on-disk store).
func buildChildren(items map[string]store.Record) map[string][]string {
	children := map[string][]string{}

	for id, rec := range items {
		if rec.Tombstone || rec.ParentID == "" {
			continue
		}

		children[rec.ParentID] = append(children[rec.ParentID], id)
	}

	return children
}

// buildTombstones indexes tombstoned names by the parent they mask —
// equivalent to store.Store.TombstonesUnder. Delete() leaves a tombstone's
// ParentID/Name at its base placement, so this is exactly the set of names
// a directory's registered listing intentionally omits.
func buildTombstones(items map[string]store.Record) map[string]map[string]bool {
	tomb := map[string]map[string]bool{}

	for _, rec := range items {
		if !rec.Tombstone {
			continue
		}

		if tomb[rec.ParentID] == nil {
			tomb[rec.ParentID] = map[string]bool{}
		}

		tomb[rec.ParentID][rec.Name] = true
	}

	return tomb
}

// resolveRoot walks a slash-separated domain-relative path through the
// local child index to find its item ID, mirroring rebase_test.go's
// storeChildID. An empty path is the domain root.
func resolveRoot(items map[string]store.Record, children map[string][]string, root string) (id, path string, err error) {
	root = strings.Trim(root, "/")
	if root == "" {
		return store.RootID, "", nil
	}

	cur := store.RootID

	for _, name := range strings.Split(root, "/") {
		found := ""

		for _, cid := range children[cur] {
			if items[cid].Name == name {
				found = cid
				break
			}
		}

		if found == "" {
			return "", "", fmt.Errorf("resolving %q: no child %q under item %s", root, name, cur)
		}

		cur = found
	}

	return cur, root, nil
}

// flattenDirs walks the local store (no repository access) from rootID and
// collects every directory record with a Base to check against the
// repository. Unregistered subtrees simply don't appear here — they fault
// in correctly on first access via the ordinary Register path, which this
// bug does not touch, so there is nothing for the audit to check there.
func flattenDirs(items map[string]store.Record, children map[string][]string, rootID, rootPath string) []dirNode {
	var out []dirNode

	var walk func(id, p string)

	walk = func(id, p string) {
		rec, ok := items[id]
		if !ok || rec.Tombstone || rec.Type != string(snapshot.EntryTypeDirectory) {
			return
		}

		if rec.Base != nil {
			out = append(out, dirNode{id: id, path: p, rec: rec})
		}

		for _, cid := range children[id] {
			c, ok := items[cid]
			if !ok || c.Tombstone {
				continue
			}

			cp := c.Name
			if p != "" {
				cp = p + "/" + c.Name
			}

			walk(cid, cp)
		}
	}

	walk(rootID, rootPath)

	return out
}

// auditAll runs auditOne over dirs with a bounded worker pool (kopia
// repository read handles are safe for concurrent use — the same handle
// already serves concurrent FileProvider requests in production) and prints
// periodic progress, since a full-store audit can cover a very large number
// of directories.
func auditAll(ctx context.Context, r gokopiafp.DirReader, dirs []dirNode, children map[string][]string, items map[string]store.Record, tombstones map[string]map[string]bool, workers int, stderr io.Writer) ([]finding, int) {
	var (
		next     int64
		done     int64
		errCount int64
		mu       sync.Mutex
		findings []finding
		wg       sync.WaitGroup
	)

	stop := make(chan struct{})
	defer close(stop)

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				fmt.Fprintf(stderr, "childaudit: %d/%d checked, %d flagged so far\n", atomic.LoadInt64(&done), len(dirs), len(findingsSnapshot(&mu, &findings)))
			}
		}
	}()

	if workers < 1 {
		workers = 1
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for {
				n := int(atomic.AddInt64(&next, 1)) - 1
				if n >= len(dirs) {
					return
				}

				d := dirs[n]

				f, err := auditOne(ctx, r, d, children, items, tombstones)

				atomic.AddInt64(&done, 1)

				if err != nil {
					fmt.Fprintf(stderr, "childaudit: %s (%s): %v\n", d.path, d.id, err)
					atomic.AddInt64(&errCount, 1)

					continue
				}

				if f != nil {
					mu.Lock()
					findings = append(findings, *f)
					mu.Unlock()
				}
			}
		}()
	}

	wg.Wait()

	return findings, int(errCount)
}

func findingsSnapshot(mu *sync.Mutex, findings *[]finding) []finding {
	mu.Lock()
	defer mu.Unlock()

	return *findings
}

// auditOne compares one directory's real repository children (read at its
// own recorded Base ObjectID) against what's locally registered.
func auditOne(ctx context.Context, r gokopiafp.DirReader, d dirNode, children map[string][]string, items map[string]store.Record, tombstones map[string]map[string]bool) (*finding, error) {
	trueChildren, err := r.ReadDir(ctx, d.rec.Base)
	if err != nil {
		return nil, fmt.Errorf("ReadDir: %w", err)
	}

	trueNames := make(map[string]bool, len(trueChildren))

	for _, c := range trueChildren {
		de, derr := gokopiafp.DecodeDirEntry(c)
		if derr != nil {
			return nil, fmt.Errorf("decoding child DirEntry: %w", derr)
		}

		trueNames[de.Name] = true
	}

	registered := map[string]store.Record{}

	for _, cid := range children[d.id] {
		c := items[cid]
		registered[c.Name] = c
	}

	tomb := tombstones[d.id]

	var missing, extra []string

	for name := range trueNames {
		if _, ok := registered[name]; ok || tomb[name] {
			continue
		}

		missing = append(missing, name)
	}

	for name, rec := range registered {
		if rec.Dirty || trueNames[name] {
			continue // local-only edit not yet in the repo: expected, not a bug
		}

		extra = append(extra, name)
	}

	if len(missing) == 0 && len(extra) == 0 {
		return nil, nil
	}

	sort.Strings(missing)
	sort.Strings(extra)

	objID := ""

	if de, derr := gokopiafp.DecodeDirEntry(d.rec.Base); derr == nil {
		objID = de.ObjectID.String()
	}

	return &finding{
		ID:         d.id,
		Path:       d.path,
		ObjectID:   objID,
		Registered: len(registered),
		Partial:    len(registered) > 0 && len(missing) > 0,
		Missing:    missing,
		Extra:      extra,
	}, nil
}
