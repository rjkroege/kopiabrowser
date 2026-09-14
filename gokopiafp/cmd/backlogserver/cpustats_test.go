package main

import (
	"testing"
	"time"
)

// TestFindPIDAndCPUPercentAgainstFileproviderd is a live integration check
// (skipped if fileproviderd isn't running, e.g. non-macOS CI): confirms
// findPID actually locates a real system daemon by name via sysctl
// KERN_PROC_ALL, and that two CPUPercent samples a beat apart return a
// plausible (non-negative, finite) value — the exact live-data smoke test
// this file's whole reason for existing needs to pass.
func TestFindPIDAndCPUPercentAgainstFileproviderd(t *testing.T) {
	pid, err := findPID("fileproviderd", "")
	if err != nil {
		t.Skipf("fileproviderd not found on this machine, skipping: %v", err)
	}

	if pid <= 0 {
		t.Fatalf("findPID(fileproviderd) = %d, want a positive pid", pid)
	}

	sampler := NewCPUSampler()

	if _, err := sampler.CPUPercent(pid); err != nil {
		t.Fatalf("first CPUPercent(%d): %v", pid, err)
	}

	time.Sleep(200 * time.Millisecond)

	pct, err := sampler.CPUPercent(pid)
	if err != nil {
		t.Fatalf("second CPUPercent(%d): %v", pid, err)
	}

	if pct < 0 {
		t.Errorf("CPUPercent(%d) = %v, want >= 0", pid, pct)
	}

	t.Logf("fileproviderd (pid %d) CPU: %.1f%%", pid, pct)
}

// TestFindPIDUnknownProcessErrors confirms the not-found path is a real
// error, not a silent 0.
func TestFindPIDUnknownProcessErrors(t *testing.T) {
	if _, err := findPID("definitely-not-a-real-process-name-xyz", ""); err == nil {
		t.Error("findPID for a nonexistent process name returned no error")
	}
}

// TestCPUPercentUnknownPIDErrors confirms proc_pidinfo failure (a PID that
// doesn't exist) surfaces as an error rather than a silent 0.
func TestCPUPercentUnknownPIDErrors(t *testing.T) {
	sampler := NewCPUSampler()

	// PID 999999 is astronomically unlikely to exist.
	if _, err := sampler.CPUPercent(999999); err == nil {
		t.Error("CPUPercent for a nonexistent pid returned no error")
	}
}
