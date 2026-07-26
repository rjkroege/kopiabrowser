package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This test justifies setLogPath's debug.SetCrashOutput call against the obvious
// objection: "kfp_call and kfp_read already defer recover(), so why redirect the
// runtime's crash output at all?"
//
// The answer is that recover() is goroutine-scoped and only catches *ordinary*
// panics. Two whole classes of failure walk straight past it:
//
//  1. A panic on a goroutine that has no recover() of its own — the kind kopia's
//     async workers or any background goroutine can raise. It does not unwind
//     into kfp_call's deferred recover(); it aborts the entire process.
//  2. Runtime-fatal errors (concurrent map writes, stack overflow, out of
//     memory, deadlock) — unrecoverable by construction.
//
// In every one of those cases the Go runtime prints a full traceback to fd 2 and
// exits. In the sandboxed FileProvider appex fd 2 is discarded, so without a
// durable copy that traceback — the only forensic record of the crash — vanishes.
// setLogPath calls debug.SetCrashOutput(logfile) so the runtime writes that
// traceback to the durable app-group log as well.
//
// The test drives a child process that installs recover() exactly the way
// kfp_call does, then panics on a background goroutine. It proves both halves:
//
//	(A) recover() does NOT save the process (it dies with the runtime's
//	    unrecovered-panic exit code, not our recover branch's exit 7).
//	(B) WITH setLogPath the traceback lands in the durable file; WITHOUT it the
//	    durable file never receives it (the traceback exists only on the fd the
//	    sandbox discards).

const (
	subprocMode    = "KFP_CRASH_TEST_MODE" // "redirect" | "noredirect"; unset = normal test run
	subprocLogPath = "KFP_CRASH_TEST_LOG"

	exitRecoverCaught = 7 // child's recover() branch — must never be reached
)

func TestMain(m *testing.M) {
	switch os.Getenv(subprocMode) {
	case "redirect":
		crashChild(true)
	case "noredirect":
		crashChild(false)
	default:
		os.Exit(m.Run())
	}
}

// crashChild runs in the subprocess. It optionally exercises the real
// kfp_set_log_path (the code under test), installs a kfp_call-style recover(),
// then panics on a background goroutine. It is expected to be killed by the
// runtime and never return.
func crashChild(redirect bool) {
	logPath := os.Getenv(subprocLogPath)

	if redirect {
		// Real production code: the Go-typed body of kfp_set_log_path —
		// log.SetOutput + debug.SetCrashOutput(logfile).
		setLogPath(logPath)
	}

	// Exactly the guard kfp_call/kfp_read use. It is on THIS goroutine.
	func() {
		defer func() {
			if recover() != nil {
				// If we ever land here, recover() caught the panic and the crash
				// redirect would be pointless. For a background-goroutine panic
				// we never do — that is the whole point.
				os.Exit(exitRecoverCaught)
			}
		}()

		// The panic happens on a goroutine kfp_call never wrapped. recover()
		// above cannot see it; the runtime aborts the process.
		go panic("fatal boom on an unrecovered goroutine")

		select {} // block until the runtime kills us
	}()

	os.Exit(0) // unreachable
}

func TestCrashOutputCapturesFatalTracebackThatRecoverMisses(t *testing.T) {
	// WITH the redirect: setLogPath sends the runtime's crash output to this file.
	withFile := filepath.Join(t.TempDir(), "with-redirect.log")
	withCode, _ := runCrashChild(t, "redirect", withFile)

	// WITHOUT the redirect: nothing captures the crash output, so it stays only
	// on the discarded fd.
	withoutFile := filepath.Join(t.TempDir(), "without-redirect.log")
	withoutCode, withoutDiscardedFd := runCrashChild(t, "noredirect", withoutFile)

	const marker = "fatal boom"

	// (A) recover() saved neither child. Both died at the runtime's hands, not
	// via the recover branch (exit 7) and not cleanly (exit 0).
	for name, code := range map[string]int{"with-redirect": withCode, "without-redirect": withoutCode} {
		if code == exitRecoverCaught {
			t.Fatalf("%s: recover() unexpectedly caught the goroutine panic", name)
		}
		if code == 0 {
			t.Fatalf("%s: child exited cleanly; the panic did not crash it", name)
		}
	}

	// (B1) WITH the redirect: the traceback is in the durable file. The runtime's
	// forensic record survives even though recover() never saw the panic.
	withLog := readFile(t, withFile)
	if !strings.Contains(withLog, marker) || !strings.Contains(withLog, "goroutine") {
		t.Fatalf("with redirect: durable log is missing the runtime traceback:\n%s", withLog)
	}

	// (B2) WITHOUT the redirect: the traceback exists ONLY on the fd the sandbox
	// throws away. No durable file receives it — this is exactly the diagnostic
	// that is lost in production without setLogPath's SetCrashOutput.
	if !strings.Contains(withoutDiscardedFd, marker) {
		t.Fatalf("without redirect: expected the traceback on fd 2, got:\n%s", withoutDiscardedFd)
	}
	if data, err := os.ReadFile(withoutFile); err == nil && strings.Contains(string(data), marker) {
		t.Fatalf("without redirect: durable file unexpectedly captured the traceback:\n%s", data)
	}
}

// runCrashChild re-execs this test binary in a crash mode and returns the child's
// exit code and everything it wrote to fd 2 (the pipe stands in for the fd the
// sandbox would discard). The returned exit code is the OS exit code; a killed-by-
// runtime child yields a non-zero, non-7 code.
func runCrashChild(t *testing.T, mode, logPath string) (exitCode int, discardedFd string) {
	t.Helper()

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), subprocMode+"="+mode, subprocLogPath+"="+logPath)

	var fd2 bytes.Buffer
	cmd.Stderr = &fd2 // the fd the appex sandbox discards; we capture it only to inspect it

	err := cmd.Run()
	if err == nil {
		return 0, fd2.String()
	}

	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("%s child failed to run: %v", mode, err)
	}

	return ee.ExitCode(), fd2.String()
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}

	return string(data)
}
