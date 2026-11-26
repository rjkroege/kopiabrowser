// Package main builds libkopiafp.a, the C archive linked into the Swift
// FileProvider extension (prompts/design.md §3-Q2). The entire C ABI is these four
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
//
// Two auxiliary controls sit outside that core ABI:
//
//	void    kfp_set_package_type_callback(kfp_package_type_cb cb)
//	  Register the Swift lookup that maps a directory extension (no dot,
//	  lower case) to the UTType identifier of the package type it declares
//	  (prompts/182). cb returns a malloc'd string, which Go frees, or NULL
//	  for "not a package". May be called from any goroutine.
//
//	void    kfp_set_log_path(const char* path)
//	  Enable/disable durable logging. A non-empty path points the durable log
//	  (stats events + diagnostics) at that app-group file and captures fatal Go
//	  runtime tracebacks there; an empty path disables logging by routing the
//	  standard logger to io.Discard.
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef void (*kfp_event_cb)(const char* event_json);
typedef char* (*kfp_package_type_cb)(const char* ext);

static void kfp_invoke_event_cb(kfp_event_cb cb, const char* json) {
	if (cb != NULL) {
		cb(json);
	}
}

static char* kfp_invoke_package_type_cb(kfp_package_type_cb cb, const char* ext) {
	return cb != NULL ? cb(ext) : NULL;
}
*/
import "C"

import (
	"io"
	"log"
	"os"
	"runtime/debug"
	"sync/atomic"
	"unsafe"

	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

var (
	mgr = session.NewManager()
	// eventCB holds a C.kfp_event_cb — C memory, never a Go pointer, so
	// storing it as unsafe.Pointer is safe.
	eventCB unsafe.Pointer
)

// tag prefixes this package's diagnostic log lines ("[kfp] …").
const tag = "kfp"

// revision is the git revision this archive was built from, stamped by
// `make release` (-ldflags "-X main.revision=..."). "dev" for ordinary builds.
// Logged when the log file opens so "which binary is live?" is one grep.
var revision = "dev"

//export kfp_set_log_path
func kfp_set_log_path(path *C.char) { setLogPath(C.GoString(path)) }

// setLogPath is the Go-typed body of kfp_set_log_path, split out so tests can
// exercise it directly (import "C" is not allowed in _test.go, so a *C.char
// entry point cannot be called from a test). A non-empty path points the
// standard logger at the durable app-group log file and, via
// debug.SetCrashOutput, sends the Go runtime's fatal tracebacks
// (unrecovered/background-goroutine panics, runtime.throw) there too — a
// sandboxed appex otherwise discards fd 2, losing the only forensic record of
// such a crash. An empty path disables logging by routing the standard logger
// to io.Discard.
func setLogPath(p string) {
	if p == "" {
		log.SetOutput(io.Discard)
		return
	}

	file, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		// Logging is optional; a log we can't open must not take the extension
		// down. Leave output at its default and carry on.
		log.Printf("[kfp] failed to open log file %q: %v", p, err)
		return
	}

	// Direct normal log output (stats events + freeform diagnostics) to the file.
	log.SetOutput(file)
	log.Printf("[%s] go archive revision %s", tag, revision)

	// Also direct unhandled runtime panic output to the same file, unconditionally
	// (a crash is always worth recording). Available in Go 1.23+.
	if err := debug.SetCrashOutput(file, debug.CrashOptions{}); err != nil {
		log.Printf("failed to set crash output: %v", err)
	}
}

//export kfp_call
func kfp_call(requestJSON *C.char) (out *C.char) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[%s] PANIC in kfp_call: %v\n%s", tag, r, debug.Stack())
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
			log.Printf("[%s] PANIC in kfp_read: %v\n%s", tag, r, debug.Stack())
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

//export kfp_set_package_type_callback
func kfp_set_package_type_callback(cb C.kfp_package_type_cb) {
	if cb == nil {
		store.SetPackageTypeResolver(nil)
		return
	}

	store.SetPackageTypeResolver(func(ext string) string {
		cs := C.CString(ext)
		defer C.free(unsafe.Pointer(cs))

		out := C.kfp_invoke_package_type_cb(cb, cs)
		if out == nil {
			return ""
		}
		defer C.free(unsafe.Pointer(out))

		return C.GoString(out)
	})
}

func main() {}
