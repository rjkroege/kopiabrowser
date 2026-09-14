package main

import (
	"context"
	"time"
)

// cpuTarget names one process this tool watches: comm is its kinfo_proc
// command name (findPID's exact-match key); pathContains, when non-empty,
// disambiguates same-named processes by full executable path.
type cpuTarget struct {
	label, comm, pathContains string
}

var cpuTargets = []cpuTarget{
	{label: "fileproviderd", comm: "fileproviderd"},
	// "Provider" alone would also match any other FileProvider extension's
	// host process (e.g. iCloud Drive's) — KopiaBrowser.app appears in both
	// the app/build/Debug and DerivedData live-binary paths this project's
	// own deployment skill documents switching between.
	{label: "kopiabrowser-extension", comm: "Provider", pathContains: "KopiaBrowser.app"},
}

// pollCPU periodically samples each cpuTarget's CPU% using the same
// technique ~/tools/_builds/mactop uses (cpustats.go's package comment) —
// cgo bindings straight to libproc/Mach, not exec-ing ps/top/powermetrics —
// and records "cpu" stats events (fields: process, pid, cpu_percent).
// Re-resolves each target's PID every sample rather than once at startup,
// so a relaunch (prompts/087) is picked up automatically: CPUSampler keys
// its delta state by PID, so a changed PID naturally starts a fresh
// baseline (its first sample reports 0, same as any never-before-seen pid)
// instead of silently diffing against a dead process's stale reading.
func pollCPU(ctx context.Context, interval time.Duration, store *Store) {
	sampler := NewCPUSampler()

	sample := func() {
		for _, target := range cpuTargets {
			pid, err := findPID(target.comm, target.pathContains)
			if err != nil {
				continue // not running right now; try again next tick
			}

			pct, err := sampler.CPUPercent(pid)
			if err != nil {
				continue
			}

			store.AddEvent(Event{
				Time: time.Now(),
				Kind: "cpu",
				Fields: map[string]any{
					"process":     target.label,
					"pid":         pid,
					"cpu_percent": pct,
				},
			})
		}
	}

	// The very first CPUPercent call for any pid always reports 0 (no prior
	// sample to diff against) — establish that baseline here, unstored,
	// rather than let it land in the series as a misleading opening zero.
	for _, target := range cpuTargets {
		if pid, err := findPID(target.comm, target.pathContains); err == nil {
			sampler.CPUPercent(pid) //nolint:errcheck
		}
	}

	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Second):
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
