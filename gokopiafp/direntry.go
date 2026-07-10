package gokopiafp

import (
	"bytes"
	"encoding/json"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"
)

// EncodeDirEntry encodes a DirEntry byte-compatibly with the shallow-restore
// placeholder format (fs/localfs.WriteShallowPlaceholder): json.Encoder
// output including the trailing newline.
func EncodeDirEntry(de *snapshot.DirEntry) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(de); err != nil {
		return nil, errors.Wrap(err, "encoding DirEntry")
	}

	return buf.Bytes(), nil
}

// DecodeDirEntry decodes DirEntry JSON as found in shallow-restore
// placeholder files (fs/localfs `.kopia-entry` contents).
func DecodeDirEntry(data []byte) (*snapshot.DirEntry, error) {
	de := &snapshot.DirEntry{}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(de); err != nil {
		return nil, errors.Wrap(err, "decoding DirEntry")
	}

	return de, nil
}
