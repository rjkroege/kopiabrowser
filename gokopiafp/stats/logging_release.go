//go:build !debug

package stats

// defaultLogging is off for release builds: the shipped extension stays quiet
// unless Swift enables it via kfp_set_logging_enabled or an operator sets
// KOPIAFP_LOGGING=1.
const defaultLogging = false
