package gokopiafp

// Register the kopia storage backends the tool supports. Each backend package
// self-registers in its init() via blob.AddSupportedStorage, but only if the
// package is linked in — otherwise a config whose `storage.type` is not
// imported here fails to open with "storage type '<type>' not registered".
// This package is in the FFI build graph (session → gokopiafp → ffi), so these
// blank imports pull the backends into libkopiafp.a.
//
// This matters for token/config import (design P8): the storage type comes from
// whatever backend the user's repo uses — not just the filesystem backend the
// create/connect path uses.
//
// This file is the DEFAULT (dev) set: the design requirement (Storj) plus the
// common object stores and remotes, all of which compile cheaply. The
// heavyweight cloud-SDK backends (azure, gcs, gdrive) live in
// backends_release.go behind the `release` build tag so dev builds stay lean;
// release builds (`make libkopiafp KFPTAGS=release`) compile every backend.

import (
	_ "github.com/kopia/kopia/repo/blob/b2"
	_ "github.com/kopia/kopia/repo/blob/cdnread"
	_ "github.com/kopia/kopia/repo/blob/filesystem"
	_ "github.com/kopia/kopia/repo/blob/rclone"
	_ "github.com/kopia/kopia/repo/blob/s3"
	_ "github.com/kopia/kopia/repo/blob/sftp"
	_ "github.com/kopia/kopia/repo/blob/storj"
	_ "github.com/kopia/kopia/repo/blob/webdav"
)
