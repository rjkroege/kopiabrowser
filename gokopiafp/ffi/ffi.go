// Package main builds libkopiafp.a, the C archive linked into the Swift
// FileProvider extension (design.md §3-Q2). The entire C ABI is these four
// symbols; the ~15 operations ride kfp_call as JSON. The op layer lives in
// gokopiafp/session (plain Go, unit-tested there); this file is only cgo
// plumbing.
//
//	char*   kfp_call(const char* request_json)
//	  All metadata/control ops, multiplexed on the "op" field. Returns a
//	  malloc'd JSON response — release it with kfp_free. Envelope:
//	  {"result":…} or {"error":{"code":…,"message":…}}.
//
//	int64_t kfp_read(uint64_t handle, const char* item_id,
//	                 int64_t offset, uint8_t* buf, int64_t cap)
//	  Fill buf with file content from offset. Returns bytes read (0 = EOF,
//	  short count = EOF within range) or a negative error: -1 internal,
//	  -2 bad handle, -3 unknown item, -4 not a file, -5 I/O.
//
//	void    kfp_free(char* p)
//	  Release strings returned by kfp_call.
//
//	void    kfp_set_event_callback(kfp_event_cb cb)
//	  Register the Go→Swift event callback (may be called from any
//	  goroutine; the callee must be thread-safe). Events are JSON with a
//	  "kind" field, e.g. {"kind":"snapshot.completed",…}.
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef void (*kfp_event_cb)(const char* event_json);

static void kfp_invoke_event_cb(kfp_event_cb cb, const char* json) {
	if (cb != NULL) {
		cb(json);
	}
}
*/
import "C"

import (
	"fmt"
	"os"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

var (
	mgr = session.NewManager()
	// eventCB holds a C.kfp_event_cb — C memory, never a Go pointer, so
	// storing it as unsafe.Pointer is safe.
	eventCB unsafe.Pointer
)

// diag logs to fd 2. Go's runtime writes panics and fatal tracebacks to fd 2;
// a sandboxed appex discards fd 2, so kfp_set_log_path dup2's it onto a durable
// file and points diag there too, keeping our lines beside the runtime's.
var diag = stats.NewLogger("kfp", os.Stderr)

func logf(format string, args ...any) { diag.Logf(format, args...) }

//export kfp_set_log_path
func kfp_set_log_path(path *C.char) { setLogPath(C.GoString(path)) }

// setLogPath is the Go-typed body of kfp_set_log_path, split out so tests can
// exercise the fd-2 redirect directly (import "C" is not allowed in _test.go,
// so a *C.char entry point cannot be called from a test).
func setLogPath(p string) {
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[kfp] cannot open log %q: %v\n", p, err)
		return
	}

	// Redirect fd 2 so the Go runtime's fatal tracebacks (nil map writes,
	// unrecovered panics, runtime.throw) land in this durable file even when
	// the process aborts immediately afterwards. Full tracebacks aid triage.
	if err := syscall.Dup2(int(f.Fd()), int(os.Stderr.Fd())); err != nil {
		fmt.Fprintf(os.Stderr, "[kfp] dup2 stderr failed: %v\n", err)
	}

	debug.SetTraceback("all")
	diag.SetSink(f)
	logf("log path set to %s (pid %d)", p, os.Getpid())
}

//export kfp_call
func kfp_call(requestJSON *C.char) (out *C.char) {
	defer func() {
		if r := recover(); r != nil {
			logf("PANIC in kfp_call: %v\n%s", r, debug.Stack())
			out = C.CString(`{"error":{"code":"panic","message":"internal panic; see extension log"}}`)
		}
	}()

	resp := mgr.Call([]byte(C.GoString(requestJSON)))
	return C.CString(string(resp))
}

//export kfp_read
func kfp_read(handle C.uint64_t, itemID *C.char, offset C.int64_t, buf *C.uint8_t, bufCap C.int64_t) (n C.int64_t) {
	defer func() {
		if r := recover(); r != nil {
			logf("PANIC in kfp_read: %v\n%s", r, debug.Stack())
			n = C.int64_t(session.ReadErrInternal)
		}
	}()

	if buf == nil || bufCap <= 0 {
		return C.int64_t(session.ReadErrInternal)
	}

	goBuf := unsafe.Slice((*byte)(buf), int64(bufCap))

	return C.int64_t(mgr.Read(uint64(handle), C.GoString(itemID), int64(offset), goBuf))
}

//export kfp_free
func kfp_free(p *C.char) {
	C.free(unsafe.Pointer(p))
}

//export kfp_set_event_callback
func kfp_set_event_callback(cb C.kfp_event_cb) {
	atomic.StorePointer(&eventCB, unsafe.Pointer(cb))

	mgr.SetEventSink(func(eventJSON string) {
		fn := C.kfp_event_cb(atomic.LoadPointer(&eventCB))
		if fn == nil {
			return
		}

		cs := C.CString(eventJSON)
		defer C.free(unsafe.Pointer(cs))

		C.kfp_invoke_event_cb(fn, cs)
	})
}

func main() {}
