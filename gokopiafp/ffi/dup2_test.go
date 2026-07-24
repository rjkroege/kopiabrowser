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

// This test justifies the syscall.Dup2 in kfp_set_log_path against the obvious
// objection: "kfp_call and kfp_read already defer recover(), so why redirect
// fd 2 at all?"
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
// exits. In the sandboxed FileProvider appex fd 2 is discarded, so without the
// dup2 that traceback — the only forensic record of the crash — vanishes.
//
// The test drives a child process that installs recover() exactly the way
// kfp_call does, then panics on a background goroutine. It proves both halves:
//
//	(A) recover() does NOT save the process (it dies with the runtime's
//	    unrecovered-panic exit code, not our recover branch's exit 7).
//	(B) WITH kfp_set_log_path's dup2 the traceback lands in the durable file and
//	    NOT on the fd the sandbox throws away; WITHOUT it the traceback exists
//	    only on that discarded fd, and the durable file never gets it.

const (
	subprocMode    = "KFP_DUP2_TEST_MODE" // "dup2" | "nodup2"; unset = normal test run
	subprocLogPath = "KFP_DUP2_TEST_LOG"

	exitRecoverCaught = 7 // child's recover() branch — must never be reached
)

func TestMain(m *testing.M) {
	switch os.Getenv(subprocMode) {
	case "dup2":
		crashChild(true)
	case "nodup2":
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
		// debug.SetTraceback("all") + syscall.Dup2(fd2).
		setLogPath(logPath)
	}

	// Exactly the guard kfp_call/kfp_read use. It is on THIS goroutine.
	func() {
		defer func() {
			if recover() != nil {
				// If we ever land here, recover() caught the panic and the
				// dup2 would be pointless. For a background-goroutine panic we
				// never do — that is the whole point.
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

func TestDup2CapturesFatalTracebackThatRecoverMisses(t *testing.T) {
	// WITH the dup2: kfp_set_log_path redirects fd 2 into this file.
	withFile := filepath.Join(t.TempDir(), "with-dup2.log")
	withCode, withDiscardedFd := runCrashChild(t, "dup2", withFile)

	// WITHOUT the dup2: nothing redirects fd 2, so runtime output stays on it.
	withoutFile := filepath.Join(t.TempDir(), "without-dup2.log")
	withoutCode, withoutDiscardedFd := runCrashChild(t, "nodup2", withoutFile)

	const marker = "fatal boom"

	// (A) recover() saved neither child. Both died at the runtime's hands, not
	// via the recover branch (exit 7) and not cleanly (exit 0).
	for name, code := range map[string]int{"with-dup2": withCode, "without-dup2": withoutCode} {
		if code == exitRecoverCaught {
			t.Fatalf("%s: recover() unexpectedly caught the goroutine panic", name)
		}
		if code == 0 {
			t.Fatalf("%s: child exited cleanly; the panic did not crash it", name)
		}
	}

	// (B1) WITH dup2: the traceback is in the durable file, and NOT on the fd the
	// sandbox discards. The redirect moved the runtime's output somewhere it
	// survives.
	withLog := readFile(t, withFile)
	if !strings.Contains(withLog, marker) || !strings.Contains(withLog, "goroutine") {
		t.Fatalf("with dup2: durable log is missing the runtime traceback:\n%s", withLog)
	}
	if strings.Contains(withDiscardedFd, marker) {
		t.Fatalf("with dup2: traceback leaked to the discarded fd instead of the file:\n%s", withDiscardedFd)
	}

	// (B2) WITHOUT dup2: the traceback exists ONLY on the fd the sandbox throws
	// away. No durable file receives it — this is exactly the diagnostic that is
	// lost in production without the dup2.
	if !strings.Contains(withoutDiscardedFd, marker) {
		t.Fatalf("without dup2: expected the traceback on fd 2, got:\n%s", withoutDiscardedFd)
	}
	if data, err := os.ReadFile(withoutFile); err == nil && strings.Contains(string(data), marker) {
		t.Fatalf("without dup2: durable file unexpectedly captured the traceback:\n%s", data)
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
