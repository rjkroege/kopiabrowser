// backlogserver tails the live KopiaBrowser extension log and serves a
// live-updating HTML dashboard of the attribution-logging data added by
// prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md:
// op call volume (item.get vs dir.enumerate, cache vs repo split), request
// inter-arrival/dispatch-rate percentiles per op, store lock-wait
// percentiles, and self-reported cold-start/relaunch events — plus every
// other stats kind already logged (snapshot/fetch/poll/rebase/prefetch/
// reconcile/store).
//
// This replaces the old one-off workflow in prompts/restart.md: a manually
// maintained HTML file with a hardcoded SAMPLES array, updated by a
// recurring Claude-driven cron job shelling out to sqlite3 and republishing
// to a claude.ai Artifact. That was never a reusable tool — just a session-
// scoped loop tied to one specific (now-stale) domain UUID's sqlite path.
// This is a standalone binary: point it at the log, leave it running.
//
// Also samples fileproviderd's and the live KopiaBrowser extension's own
// CPU usage (cpustats.go) using the technique ~/tools/_builds/mactop uses:
// cgo bindings straight to libproc/Mach (proc_pidinfo + sysctl
// KERN_PROC_ALL), not exec-ing ps/top/powermetrics.
//
// Usage:
//
//	backlogserver [-log <path>] [-addr <host:port>] [-domain <id|name>] [-reconciliation-db <path>|off]
//
// -log defaults to the standard App Group location
// (~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/logs/extension-stderr.log).
// The reconciliation chart samples fileproviderd's backlog (prompts/080 W7.1
// buckets, prompts/145) every -reconciliation-interval: for each mounted
// KopiaBrowser domain (or only -domain), it finds the domain's database by
// the xattr on its instance directory (fpdb.Locate), clones it (cp -c of
// db-wal then db) and queries the clone; fileproviderd's own files are
// never opened. Several domains are summed. -reconciliation-db <path>
// clones that file instead, unchecked (the dashboard flags it), and "off"
// disables the chart. Per-domain detail: gokopiafp/cmd/fpstate.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func defaultLogPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, "Library", "Group Containers",
		"L3UL39T9CD.org.liqui.kopiabrowser", "logs", "extension-stderr.log")
}

func main() {
	logPath := flag.String("log", defaultLogPath(), "path to extension-stderr.log to tail")
	addr := flag.String("addr", "localhost:8090", "address to serve the dashboard on")
	reconciliationDB := flag.String("reconciliation-db", "", "clone and chart this fileproviderd database file instead of locating each domain's by xattr; \"off\" disables the chart")
	domain := flag.String("domain", "", "chart only this domain (DomainConfig.id or display name); default: every mounted KopiaBrowser domain, summed")
	reconciliationInterval := flag.Duration("reconciliation-interval", 60*time.Second, "how often to sample fileproviderd's backlog")
	cpuInterval := flag.Duration("cpu-interval", 5*time.Second, "sample interval for fileproviderd/extension CPU%")
	capEvents := flag.Int("cap", 20000, "max stats events retained in memory (oldest evicted first)")
	flag.Parse()

	if *logPath == "" {
		log.Fatal("backlogserver: -log is required (could not resolve a default; $HOME unset?)")
	}

	if _, err := os.Stat(*logPath); err != nil {
		log.Fatalf("backlogserver: log %q not accessible: %v", *logPath, err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	store := NewStore(*capEvents)

	go func() {
		if err := tailAndParse(ctx, *logPath, store); err != nil && ctx.Err() == nil {
			log.Fatalf("backlogserver: tailing %q: %v", *logPath, err)
		}
	}()

	if *reconciliationDB == "off" {
		log.Print("backlogserver: -reconciliation-db=off; skipping the reconciliation_table chart")
	} else {
		go pollReconciliation(ctx, *reconciliationDB, *domain, *reconciliationInterval, store)
	}

	go pollCPU(ctx, *cpuInterval, store)

	log.Printf("backlogserver: tailing %s", *logPath)
	log.Printf("backlogserver: serving http://%s", *addr)

	if err := serve(ctx, *addr, store); err != nil {
		log.Fatalf("backlogserver: %v", err)
	}
}
