package gokopiafp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kopia/kopia/repo/blob"
)

// Regression test for the "storage type not registered" class of bug: a
// backend package can exist in the vendored kopia tree without being
// blank-imported here, in which case blob.ConnectionInfo's JSON decoding
// (the exact path repo.Connect/repo.Open use on a kopia config file) fails
// with "storage type '<type>' not registered" even though the repository
// itself is perfectly valid. cdnread hit this: kopia/repo/blob/cdnread
// existed after the 057 subtree freshen but was never added to this
// package's blank-import list.
//
// This decodes a minimal config shaped like a real one (see runbook.md
// §1's kopia/config) without importing the cdnread package directly, so the
// test can only pass if backends.go's own import is what registers it.
func TestStorageBackendsRegistered(t *testing.T) {
	for _, storageType := range []string{
		"filesystem", "s3", "b2", "storj", "sftp", "webdav", "rclone", "cdnread",
	} {
		raw := []byte(`{"type":"` + storageType + `","config":{}}`)

		var info blob.ConnectionInfo
		err := json.Unmarshal(raw, &info)
		if err != nil && strings.Contains(err.Error(), "not registered") {
			t.Errorf("storage type %q not registered: %v", storageType, err)
		}
	}
}
