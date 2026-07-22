// Package diaglog is the timestamped fd-2 diagnostic logger shared by the FFI
// shim (package main) and the session op layer. Each package owns one Logger
// with its own tag; lines look like "[<tag> 15:04:05.000] …".
//
// The sink is swappable atomically: the FFI layer redirects it to the durable
// app-group log file in kfp_set_log_path (Go's runtime fatal tracebacks already
// land there via the fd-2 dup2); tests point it at a buffer. Storing *io.Writer
// lets any concrete writer type swap in without atomic.Value's same-type rule.
//
// SECURITY: never pass a repository password or connection token to Logf. The
// connect path in particular handles both and must log only non-secret fields
// (config path, source, error classification).
package diaglog

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// Logger writes timestamped, tagged diagnostic lines to a swappable sink. The
// zero value is not usable; construct with New.
type Logger struct {
	tag  string
	sink atomic.Pointer[io.Writer]
}

// New returns a Logger tagged with tag, writing to sink until SetSink replaces
// it.
func New(tag string, sink io.Writer) *Logger {
	l := &Logger{tag: tag}
	l.sink.Store(&sink)
	return l
}

// SetSink atomically redirects subsequent Logf output to w.
func (l *Logger) SetSink(w io.Writer) { l.sink.Store(&w) }

// Sink returns the current sink, for callers that save and restore it.
func (l *Logger) Sink() io.Writer { return *l.sink.Load() }

// Logf writes one timestamped line to the current sink.
func (l *Logger) Logf(format string, args ...any) {
	w := *l.sink.Load()
	fmt.Fprintf(w, "["+l.tag+" %s] "+format+"\n",
		append([]any{time.Now().Format("15:04:05.000")}, args...)...)
}
