//go:build release

package gokopiafp

// Release builds register the remaining kopia storage backends — the ones
// backed by heavyweight cloud SDKs (Azure, Google Cloud Storage, Google Drive)
// that we keep out of dev builds to shrink the archive and speed compilation.
// Build with `make libkopiafp KFPTAGS=release` (or add `release` to whatever
// tag set the release pipeline uses). go.sum already carries these modules (see
// `go mod tidy`), so only compilation is gated by the tag, not resolution.
//
// See backends.go for the always-on set and the rationale.

import (
	_ "github.com/kopia/kopia/repo/blob/azure"
	_ "github.com/kopia/kopia/repo/blob/gcs"
	_ "github.com/kopia/kopia/repo/blob/gdrive"
)
