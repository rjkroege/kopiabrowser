// actionaudit cross-checks what the Go extension log
// (extension-stderr.log) says a KopiaBrowser session did — session-driven
// uploads and externally-driven rebases — against what the kopia
// repository's own snapshot history actually shows changed, via a
// from-scratch tree diff (gokopiafp.SnapshotDiff; `kopia diff` itself has no
// JSON output, see prompts/045-audit-harness-fileprovider-cross-check.md's
// addendum).
//
// An expected change (a FileProvider-requested create/modify/delete, logged
// on its way into an upload) absent from the resulting manifest's diff is a
// MISSING finding — a lost write. A diff entry with no logged cause is an
// UNEXPLAINED finding — the direct signature of
// prompts/046-second-writer-resurrects-committed-delete.md /
// prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md's
// tombstone-purge-on-write race: an item reappearing with nothing in the log
// to explain it.
//
// Read-only against both the log file and the repository (same posture as
// cmd/childaudit and cmd/kopia-paths); safe to run against a live domain.
//
// Usage:
//
//	actionaudit -log <extension-stderr.log> -config <kopia-config-path> [-password <pw>] [-store <store.bbolt>] [-source <src>] [-subpath <dir>] [-json]
//
// -subpath audits a slice (a subdomain mounted at a directory of its source,
// prompts/091): logged paths are relative to the slice, diffs to the source,
// so logged paths get the subpath prefix, and diff entries outside it are
// INFO (another slice of the same source), not UNEXPLAINED (prompts/131).
// Slices of one source share a writer log with no session tag, so a batch or
// rebase whose diff has nothing under the subpath is reported as INFO
// ("belongs to another slice") rather than as findings.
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
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// severity distinguishes findings the audit is confident about from coarser,
// informational ones — see run's final exit-code decision.
type severity string

const (
	sevMissing    severity = "MISSING"     // logged as changed, absent from the diff: a lost write
	sevUnexpected severity = "UNEXPLAINED" // present in the diff, nothing logged explains it: 046/047's signature
	sevMismatch   severity = "MISMATCH"    // an externally-driven rebase's diff entry count disagrees with its logged counts
	sevInfo       severity = "INFO"        // not itself a correctness claim (unresolvable manifest, incomplete batch, ambiguous window)
)

type finding struct {
	Severity severity `json:"severity"`
	Manifest string   `json:"manifest,omitempty"`
	Path     string   `json:"path,omitempty"`
	Detail   string   `json:"detail"`
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("actionaudit", flag.ContinueOnError)
	fs.SetOutput(stderr)

	logPath := fs.String("log", "", "path to extension-stderr.log (required)")
	configPath := fs.String("config", "", "path to kopia repository config (required)")
	password := fs.String("password", "", "repository password (default: $KOPIA_PASSWORD, then system kopia's persisted credentials)")
	storePath := fs.String("store", "", "path to store.bbolt (optional — resolves parent/name into full paths; without it, findings report parentID/name instead)")
	source := fs.String("source", "", "source to scope the manifest history to (default: all manifests in the repository)")
	subpathFlag := fs.String("subpath", "", "audit a slice mounted at this directory of the source (prompts/091, 131)")
	jsonOut := fs.Bool("json", false, "emit findings as ndjson instead of human-readable text")
	since := fs.String("since", "", "only diff batches/rebases logged at or after this time (\"2006/01/02 15:04:05\"; default: the log's own earliest timestamp)")
	until := fs.String("until", "", "only diff batches/rebases logged at or before this time (default: the log's own latest timestamp)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	subpath := strings.Trim(*subpathFlag, "/")

	if *logPath == "" || *configPath == "" {
		fmt.Fprintln(stderr, "actionaudit: -log and -config are required")
		fs.Usage()

		return 2
	}

	f, err := os.Open(*logPath)
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: opening log: %v\n", err)
		return 1
	}
	defer f.Close() //nolint:errcheck

	pl, err := parseLog(f)
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: parsing log: %v\n", err)
		return 1
	}

	fmt.Fprintf(stderr, "actionaudit: parsed %d upload batch(es), %d rebase(s), %d poll(s) from %s (log covers %s .. %s)\n",
		len(pl.Batches), len(pl.Rebases), len(pl.Polls), *logPath, pl.Start.Format(logTimeLayout), pl.End.Format(logTimeLayout))

	sinceT, err := parseWindowFlag(*since, pl.Start)
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: -since: %v\n", err)
		return 2
	}

	untilT, err := parseWindowFlag(*until, pl.End)
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: -until: %v\n", err)
		return 2
	}

	fmt.Fprintf(stderr, "actionaudit: only diffing repository snapshots logged within %s .. %s (the log's own coverage window unless -since/-until override it)\n",
		sinceT.Format(logTimeLayout), untilT.Format(logTimeLayout))

	var items map[string]store.Record

	if *storePath != "" {
		items, err = loadItems(*storePath)
		if err != nil {
			// Non-fatal: store.bbolt is normally held open read-write by a
			// live extension (an exclusive flock for its whole process
			// lifetime — see loadItems' Timeout comment), so failing to read
			// it concurrently is the expected case against a running domain,
			// not a reason to abort. resolvePath already falls back to raw
			// parentID/name when items is nil.
			fmt.Fprintf(stderr, "actionaudit: loading store (continuing without path resolution — findings will show parentID/name instead of full paths): %v\n", err)
			items = nil
		}
	}

	fmt.Fprintf(stderr, "actionaudit: opening repository %s ...\n", *configPath)
	openStart := time.Now()

	r, err := gokopiafp.OpenRepository(ctx, *configPath, resolvePassword(*password, *configPath))
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: opening repository: %v\n", err)
		return 1
	}
	defer r.Close(ctx) //nolint:errcheck

	fmt.Fprintf(stderr, "actionaudit: repository open in %s; listing manifests for source %q ...\n",
		time.Since(openStart).Round(time.Millisecond), *source)
	listStart := time.Now()

	history, err := r.ListSnapshotManifests(ctx, *source)
	if err != nil {
		fmt.Fprintf(stderr, "actionaudit: listing manifests: %v\n", err)
		return 1
	}

	fmt.Fprintf(stderr, "actionaudit: %d manifest(s) in the full source history, listed in %s\n",
		len(history), time.Since(listStart).Round(time.Millisecond))

	pos := make(map[string]int, len(history))
	for i, m := range history {
		pos[m.ID] = i
	}

	var (
		findings []finding
		inWindow int
	)

	for _, b := range pl.Batches {
		if !b.Time.IsZero() && (b.Time.Before(sinceT) || b.Time.After(untilT)) {
			continue
		}

		inWindow++
	}

	for _, rb := range pl.Rebases {
		if !rb.Time.IsZero() && (rb.Time.Before(sinceT) || rb.Time.After(untilT)) {
			continue
		}

		inWindow++
	}

	fmt.Fprintf(stderr, "actionaudit: %d of %d logged transitions fall in the window and will be diffed against the repository\n",
		inWindow, len(pl.Batches)+len(pl.Rebases))

	done := 0

	for _, b := range pl.Batches {
		if !b.Time.IsZero() && (b.Time.Before(sinceT) || b.Time.After(untilT)) {
			continue
		}

		done++

		start := time.Now()
		fmt.Fprintf(stderr, "actionaudit: [%d/%d] diffing upload manifest=%s trigger=%s logged=%s ...\n",
			done, inWindow, b.Manifest, b.Trigger, b.Time.Format(logTimeLayout))

		bf := auditBatch(ctx, r, history, pos, b, items, subpath)
		findings = append(findings, bf...)

		fmt.Fprintf(stderr, "actionaudit: [%d/%d] done in %s, %d finding(s)\n", done, inWindow, time.Since(start).Round(time.Millisecond), len(bf))
	}

	for _, rb := range pl.Rebases {
		if !rb.Time.IsZero() && (rb.Time.Before(sinceT) || rb.Time.After(untilT)) {
			continue
		}

		done++

		start := time.Now()
		fmt.Fprintf(stderr, "actionaudit: [%d/%d] diffing rebase manifest=%s logged=%s ...\n",
			done, inWindow, rb.Manifest, rb.Time.Format(logTimeLayout))

		rf := auditRebase(ctx, r, history, pos, rb, subpath)
		findings = append(findings, rf...)

		fmt.Fprintf(stderr, "actionaudit: [%d/%d] done in %s, %d finding(s)\n", done, inWindow, time.Since(start).Round(time.Millisecond), len(rf))
	}

	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Severity < findings[j].Severity })

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		for _, fnd := range findings {
			enc.Encode(fnd) //nolint:errcheck
		}
	} else {
		for _, fnd := range findings {
			fmt.Fprintf(stdout, "[%s] manifest=%s path=%q %s\n", fnd.Severity, fnd.Manifest, fnd.Path, fnd.Detail)
		}
	}

	counts := map[severity]int{}
	for _, fnd := range findings {
		counts[fnd.Severity]++
	}

	fmt.Fprintf(stderr, "actionaudit: %d missing, %d unexplained, %d mismatch, %d info\n",
		counts[sevMissing], counts[sevUnexpected], counts[sevMismatch], counts[sevInfo])

	if counts[sevMissing]+counts[sevUnexpected]+counts[sevMismatch] > 0 {
		return 1
	}

	return 0
}

// auditBatch checks one session-driven upload: every record it logged as
// going into the upload (minus any it logged skipping) must appear in the
// diff between the manifest immediately preceding it and the manifest it
// produced; every diff entry in that window must be explained by one of
// those records.
//
// With a subpath, logged paths are prefixed with it, diff entries outside it
// become one INFO summary, and a diff with nothing under it is another
// slice's upload (one INFO).
func auditBatch(ctx context.Context, r gokopiafp.ManifestRootReader, history []gokopiafp.ManifestInfo, pos map[string]int, b uploadBatch, items map[string]store.Record, subpath string) []finding {
	if b.Manifest == "" {
		return []finding{{Severity: sevInfo, Detail: fmt.Sprintf("trigger=%s: %d modified record(s) logged going into upload, never confirmed with a manifest (upload failed, or the log ends mid-upload)", b.Trigger, len(b.Modified))}}
	}

	i, ok := pos[b.Manifest]
	if !ok {
		return []finding{{Severity: sevInfo, Manifest: b.Manifest, Detail: "manifest logged as an upload result is not in the current repository history (thinned by retention since?)"}}
	}

	if i == 0 {
		return nil // first-ever snapshot for this source: nothing to diff against
	}

	prevManifest := history[i-1].ID

	diff, err := gokopiafp.SnapshotDiff(ctx, r, prevManifest, b.Manifest)
	if err != nil {
		return []finding{{Severity: sevInfo, Manifest: b.Manifest, Detail: fmt.Sprintf("SnapshotDiff(%s, %s): %v", prevManifest, b.Manifest, err)}}
	}

	diff, outside := splitBySlice(diff, subpath)
	expected := b.expected()

	var findings []finding

	if subpath != "" && len(diff) == 0 && len(expected) > 0 {
		return []finding{{Severity: sevInfo, Manifest: b.Manifest, Detail: fmt.Sprintf("trigger=%s: %d logged record(s), but the diff against %s has nothing under %q (%d entries elsewhere): another slice's upload in a shared log", b.Trigger, len(expected), prevManifest, subpath, len(outside))}}
	}

	if len(outside) > 0 {
		findings = append(findings, finding{Severity: sevInfo, Manifest: b.Manifest, Detail: fmt.Sprintf("%d diff entries against %s outside %q (other slices of the source), e.g. %s", len(outside), prevManifest, subpath, outside[0].Path)})
	}

	diffByPath := map[string]bool{}
	for _, d := range diff {
		diffByPath[d.Path] = true
	}

	explained := map[string]bool{}

	for _, m := range expected {
		path := joinSlice(subpath, resolvePath(items, m.ParentID, m.Name))
		explained[path] = true

		if !diffByPath[path] {
			findings = append(findings, finding{
				Severity: sevMissing, Manifest: b.Manifest, Path: path,
				Detail: fmt.Sprintf("trigger=%s id=%s logged going into this upload (tombstone=%v) but absent from the diff against %s", b.Trigger, m.ID, m.Tombstone, prevManifest),
			})
		}
	}

	for _, d := range diff {
		if explained[d.Path] {
			continue
		}

		findings = append(findings, finding{
			Severity: sevUnexpected, Manifest: b.Manifest, Path: d.Path,
			Detail: fmt.Sprintf("%s (%s) in the diff against %s, but no logged action for this path went into this upload — the 046/047 resurrection shape if this path was previously deleted", d.Kind, d.Type, prevManifest),
		})
	}

	return findings
}

// auditRebase checks one externally-driven fast-forward: the diff's entry
// count against the logged updated+added+removed. Coarser than auditBatch —
// per-path ids aren't threaded through the rebase stats event yet — so a
// mismatch is reported as MISMATCH rather than per-path MISSING/UNEXPLAINED.
//
// With a subpath only the diff entries under it count: a slice's rebase
// counts its own subtree (prompts/131).
func auditRebase(ctx context.Context, r gokopiafp.ManifestRootReader, history []gokopiafp.ManifestInfo, pos map[string]int, rb rebaseSample, subpath string) []finding {
	if _, ok := pos[rb.PrevManifest]; !ok {
		return []finding{{Severity: sevInfo, Manifest: rb.Manifest, Detail: fmt.Sprintf("rebase's prev manifest %s not in current repository history", rb.PrevManifest)}}
	}

	if _, ok := pos[rb.Manifest]; !ok {
		return []finding{{Severity: sevInfo, Manifest: rb.Manifest, Detail: "rebase's manifest not in current repository history (thinned by retention since?)"}}
	}

	diff, err := gokopiafp.SnapshotDiff(ctx, r, rb.PrevManifest, rb.Manifest)
	if err != nil {
		return []finding{{Severity: sevInfo, Manifest: rb.Manifest, Detail: fmt.Sprintf("SnapshotDiff(%s, %s): %v", rb.PrevManifest, rb.Manifest, err)}}
	}

	diff, outside := splitBySlice(diff, subpath)

	// The diff lists leaves; Rebase also reports each registered directory
	// whose ObjectID changed, i.e. some ancestor of a diff entry (one the
	// session had enumerated). So the logged sum lies between the leaf
	// count and the leaf count plus those ancestors.
	want := rb.Updated + rb.Added + rb.Removed
	if want >= len(diff) && want <= len(diff)+len(changedAncestors(diff)) {
		return nil
	}

	if subpath != "" && len(diff) == 0 {
		return []finding{{
			Severity: sevInfo, Manifest: rb.Manifest,
			Detail: fmt.Sprintf("rebase from %s logged %d change(s) but the diff has nothing under %q (%d entries elsewhere): another slice's rebase in a shared log", rb.PrevManifest, want, subpath, len(outside)),
		}}
	}

	return []finding{{
		Severity: sevMismatch, Manifest: rb.Manifest,
		Detail: fmt.Sprintf("rebase from %s logged updated=%d added=%d removed=%d (sum %d) but the diff has %d entries",
			rb.PrevManifest, rb.Updated, rb.Added, rb.Removed, want, len(diff)),
	}}
}

// splitBySlice splits diff into the entries under subpath and the rest. An
// entry at the subpath itself or at one of its ancestors is "rest": it is the
// slice root or a directory above it, not a change inside the slice. With an
// empty subpath everything is inside.
func splitBySlice(diff []gokopiafp.DiffEntry, subpath string) (inside, outside []gokopiafp.DiffEntry) {
	if subpath == "" {
		return diff, nil
	}

	for _, d := range diff {
		if strings.HasPrefix(d.Path, subpath+"/") {
			inside = append(inside, d)
		} else {
			outside = append(outside, d)
		}
	}

	return inside, outside
}

// joinSlice prefixes a slice-relative path with the slice's subpath.
func joinSlice(subpath, p string) string {
	if subpath == "" {
		return p
	}

	return subpath + "/" + p
}

// parseWindowFlag parses a -since/-until value in the log's own timestamp
// format, falling back to fallback (the log's actual Start/End) when empty.
func parseWindowFlag(v string, fallback time.Time) (time.Time, error) {
	if v == "" {
		return fallback, nil
	}

	return time.Parse(logTimeLayout, v)
}

// resolvePath resolves a modified-entry's (parentID, name) into a full
// domain-relative path via the store, when -store was given; falls back to
// "parentID/name" (informational, not a real path) otherwise.
func resolvePath(items map[string]store.Record, parentID, name string) string {
	if items == nil {
		if parentID == "" || parentID == store.RootID {
			return name
		}

		return parentID + "/" + name
	}

	parent := pathFor(items, parentID, map[string]string{})
	if parent == "" {
		return name
	}

	return parent + "/" + name
}

// pathFor walks a store item's ParentID chain to a full path, memoized
// per call to avoid recomputing shared ancestor prefixes.
func pathFor(items map[string]store.Record, id string, memo map[string]string) string {
	if id == "" || id == store.RootID {
		return ""
	}

	if p, ok := memo[id]; ok {
		return p
	}

	rec, ok := items[id]
	if !ok {
		return "" // unresolvable (purged, or -store is stale relative to the log); best-effort
	}

	parent := pathFor(items, rec.ParentID, memo)

	p := rec.Name
	if parent != "" {
		p = parent + "/" + rec.Name
	}

	memo[id] = p

	return p
}

// loadItems reads every record in the store's items bucket, read-only —
// same posture and shape as cmd/childaudit's loadItems.
func loadItems(dbPath string) (map[string]store.Record, error) {
	// Timeout is required, not just nice-to-have: the live extension holds
	// store.bbolt open read-write (store/store.go's own bolt.Open, an
	// exclusive flock) for its entire process lifetime. bbolt's flock retry
	// loop (bolt_unix.go) only gives up when Timeout is nonzero — omitting it
	// blocks this Open forever against a running domain instead of erroring,
	// the same 3s convention cmd/childaudit's loadItems already uses.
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

// resolvePassword tries, in order: the -password flag, the KOPIA_PASSWORD
// env var, and a pre-existing system kopia install's persisted credentials
// for configPath (systemauth.go, copied from cmd/childaudit/cmd/kopia-paths).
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

// changedAncestors is the set of directories (below the root) holding a
// diff entry: their ObjectIDs changed too.
func changedAncestors(diff []gokopiafp.DiffEntry) map[string]bool {
	out := map[string]bool{}

	for _, d := range diff {
		p := d.Path
		for {
			i := strings.LastIndex(p, "/")
			if i <= 0 {
				break
			}

			p = p[:i]
			out[p] = true
		}
	}

	return out
}
