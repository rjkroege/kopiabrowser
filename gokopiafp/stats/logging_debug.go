//go:build debug

package stats

// defaultLogging is on for debug builds (`go build -tags debug`), so developers
// get the durable event/diagnostic log without any extra wiring. The Swift
// debug build also calls kfp_set_logging_enabled(1); either path suffices.
const defaultLogging = true
