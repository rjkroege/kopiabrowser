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
	"sync/atomic"
	"unsafe"

	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
)

var (
	mgr = session.NewManager()
	// eventCB holds a C.kfp_event_cb — C memory, never a Go pointer, so
	// storing it as unsafe.Pointer is safe.
	eventCB unsafe.Pointer
)

//export kfp_call
func kfp_call(requestJSON *C.char) *C.char {
	resp := mgr.Call([]byte(C.GoString(requestJSON)))
	return C.CString(string(resp))
}

//export kfp_read
func kfp_read(handle C.uint64_t, itemID *C.char, offset C.int64_t, buf *C.uint8_t, bufCap C.int64_t) C.int64_t {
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
