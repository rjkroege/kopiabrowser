package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// pollReconciliation periodically shells out to the sqlite3 CLI (prompts/080's
// technique; prompts/restart.md's own "is_pending semantics" notes explain
// what the resulting bucket numbers mean) to sample fileproviderd's
// reconciliation_table. This is deliberately best-effort: the database's
// path is a per-domain-instance UUID that churns on every domain remove/
// re-add and has been observed to stop resolving entirely across a macOS
// update (prompts/restart.md's own path no longer exists on this machine as
// of 2026-09-14) — a missing file or a failed query logs once and the
// dashboard just omits that chart, rather than the whole tool refusing to
// start.
func pollReconciliation(ctx context.Context, dbPath string, interval time.Duration, store *Store) {
	if _, err := os.Stat(dbPath); err != nil {
		log.Printf("backlogserver: reconciliation-db %q not accessible, skipping: %v", dbPath, err)
		return
	}

	sample := func() {
		s, err := queryReconciliation(ctx, dbPath)
		if err != nil {
			log.Printf("backlogserver: reconciliation_table query failed: %v", err)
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
