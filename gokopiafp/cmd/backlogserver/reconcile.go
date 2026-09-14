package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// rediscoverInterval is how often auto-discovery re-globs and re-picks a
// candidate database, even if the current one still answers queries —
// domain-instance UUIDs under ~/Library/Application Support/FileProvider/
// churn on every domain remove/re-add (prompts/070/071's history), and a
// stale-but-still-openable database wouldn't otherwise be noticed.
const rediscoverInterval = 5 * time.Minute

// pollReconciliation periodically shells out to the sqlite3 CLI (prompts/080's
// technique; prompts/restart.md's own "is_pending semantics" notes explain
// what the resulting bucket numbers mean) to sample fileproviderd's
// reconciliation_table.
//
// If dbPath is "", it auto-discovers a candidate (discoverReconciliationDB)
// instead of requiring the caller to know the path — see that function's
// doc comment for what "discover" can and can't actually verify. Either
// way this stays best-effort: a missing/broken database logs once and the
// dashboard just omits that chart rather than the whole tool refusing to
// start.
func pollReconciliation(ctx context.Context, dbPath string, interval time.Duration, store *Store) {
	explicit := dbPath != ""

	if explicit {
		if _, err := os.Stat(dbPath); err != nil {
			log.Printf("backlogserver: reconciliation-db %q not accessible, skipping: %v", dbPath, err)
			store.SetReconciliationSource(ReconciliationSource{})

			return
		}

		store.SetReconciliationSource(ReconciliationSource{Path: dbPath, AutoDiscovered: false, OK: true})
	}

	var lastDiscoveryAttempt time.Time

	sample := func() {
		if !explicit {
			maybeRediscover(ctx, store, &dbPath, &lastDiscoveryAttempt)

			if dbPath == "" {
				return // discovery found nothing this round; try again next tick
			}
		}

		s, err := queryReconciliation(ctx, dbPath)
		if err != nil {
			log.Printf("backlogserver: reconciliation_table query failed: %v", err)

			if !explicit {
				// The auto-discovered candidate stopped answering — likely a
				// churned/abandoned UUID directory. Force a fresh discovery
				// pass on the next tick instead of waiting out the full
				// rediscoverInterval.
				dbPath = ""
				store.SetReconciliationSource(ReconciliationSource{})
			}

			return
		}

		store.AddReconciliation(s)
	}

	sample()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}

// maybeRediscover re-runs discoverReconciliationDB when dbPath is currently
// empty (nothing found yet, or the last candidate just stopped answering)
// or rediscoverInterval has elapsed since the last attempt, and updates
// both dbPath and the Store's published ReconciliationSource. lastAttempt
// is caller-owned state (one pollReconciliation goroutine per process, so
// a plain *time.Time suffices — no shared/global mutable state).
func maybeRediscover(ctx context.Context, store *Store, dbPath *string, lastAttempt *time.Time) {
	if *dbPath != "" && time.Since(*lastAttempt) < rediscoverInterval {
		return
	}

	*lastAttempt = time.Now()

	src, err := discoverReconciliationDB(ctx)
	if err != nil {
		if *dbPath == "" { // only log repeatedly-failing discovery once per empty stretch
			log.Printf("backlogserver: reconciliation_table auto-discovery: %v", err)
		}

		store.SetReconciliationSource(ReconciliationSource{})
		*dbPath = ""

		return
	}

	if src.Path != *dbPath {
		log.Printf("backlogserver: reconciliation_table auto-discovered %s (best-effort match, not confirmed to belong to this domain — see runbook.md)", src.Path)
	}

	store.SetReconciliationSource(*src)
	*dbPath = src.Path
}

// discoverReconciliationDB globs every FileProvider extension's database
// under the standard container path, sanity-checks each as a real,
// queryable reconciliation_table database, and returns the most recently
// *actively written* one (by its -wal sidecar's mtime, where present — that
// reflects real write activity; the base db file itself can go untouched
// for a long time under WAL mode even while the database is very much
// live).
//
// What this does NOT do, and why: verify the chosen database actually
// belongs to KopiaBrowser specifically, as opposed to some other
// FileProvider extension (iCloud Drive uses this exact same top-level
// path). The per-domain UUID this directory is keyed by is FileProvider's
// own internal identifier — confirmed this session to be neither our own
// app's DomainConfig id nor stable across time (prompts/restart.md
// recorded a different UUID for the same domain than what's found now). A
// stronger check (cross-referencing `fileproviderctl dump`'s per-domain
// "UUID=" field against candidate paths) was considered and rejected: that
// tool is documented elsewhere in this project (prompts/restart.md,
// prompts/080) as unreliable and slow under exactly the kind of load this
// chart exists to diagnose, so leaning on it here would undermine the one
// thing auto-discovery is for. "Most recently actively written, and
// actually queryable" is the honest ceiling of what's verifiable
// cheaply — the dashboard surfaces this as an explicit, visible caveat
// (ReconciliationSource.AutoDiscovered) rather than silently presenting a
// guess as fact.
func discoverReconciliationDB(ctx context.Context) (*ReconciliationSource, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolving $HOME: %w", err)
	}

	pattern := filepath.Join(home, "Library", "Application Support", "FileProvider", "*", "database", "db")

	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("globbing %s: %w", pattern, err)
	}

	type candidate struct {
		path      string
		freshness time.Time
	}

	var candidates []candidate

	for _, m := range matches {
		if !sanityCheckReconciliationDB(ctx, m) {
			continue
		}

		freshnessPath := m
		if wal := m + "-wal"; fileExists(wal) {
			freshnessPath = wal
		}

		fi, err := os.Stat(freshnessPath)
		if err != nil {
			continue
		}

		candidates = append(candidates, candidate{path: m, freshness: fi.ModTime()})
	}

	if len(candidates) == 0 {
		return nil, fmt.Errorf("no queryable reconciliation_table database found under %s", pattern)
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].freshness.After(candidates[j].freshness) })

	return &ReconciliationSource{Path: candidates[0].path, AutoDiscovered: true, OK: true}, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sanityCheckReconciliationDB confirms path opens read-only and actually
// has a reconciliation_table — the cheap, real verification auto-discovery
// can offer (as opposed to confirming *whose* domain it is; see
// discoverReconciliationDB's doc comment).
func sanityCheckReconciliationDB(ctx context.Context, path string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	uri := fmt.Sprintf("file:%s?mode=ro", path)
	cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", uri, "SELECT COUNT(*) FROM reconciliation_table LIMIT 1;")

	return cmd.Run() == nil
}

func queryReconciliation(ctx context.Context, dbPath string) (ReconciliationSample, error) {
	uri := fmt.Sprintf("file:%s?mode=ro", dbPath)

	cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", uri,
		"SELECT is_pending, COUNT(*) FROM reconciliation_table GROUP BY is_pending;")

	out, err := cmd.Output()
	if err != nil {
		return ReconciliationSample{}, fmt.Errorf("sqlite3: %w", err)
	}

	s := ReconciliationSample{Time: time.Now(), Buckets: map[string]int{}}

	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}

		bucket, countStr, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}

		n, cerr := strconv.Atoi(countStr)
		if cerr != nil {
			continue
		}

		s.Buckets[bucket] = n
	}

	return s, nil
}
