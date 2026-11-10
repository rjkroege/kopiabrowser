package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AuditReport is the file the "Audit Subtree" custom action writes,
// $CONTAINER/logs/audit-<ts>.json (Extension.swift auditSubtree,
// prompts/151). Items are what the extension tells fileproviderd
// (Extension.makeItem on debug.subtree's items); Materialized and Pending
// are fileproviderd's own sets, read from inside the extension through
// NSFileProviderManager.enumeratorForMaterializedItems /
// enumeratorForPendingItems.
type AuditReport struct {
	Version           int         `json:"version"`
	Taken             string      `json:"taken"`
	Domain            string      `json:"domain"`
	DisplayName       string      `json:"displayName"`
	ReadOnly          bool        `json:"readOnly"`
	RootID            string      `json:"rootID"`
	RootPath          string      `json:"rootPath"`
	Truncated         bool        `json:"truncated"`
	Items             []AuditItem `json:"items"`
	Materialized      []EnumItem  `json:"materialized"`
	MaterializedError string      `json:"materializedError,omitempty"`
	Pending           []EnumItem  `json:"pending"`
	PendingError      string      `json:"pendingError,omitempty"`
}

// AuditItem is one NSFileProviderItem as Extension.makeItem builds it.
type AuditItem struct {
	Path                    string            `json:"path"`
	ID                      string            `json:"id"`
	Parent                  string            `json:"parent"`
	Filename                string            `json:"filename"`
	Type                    string            `json:"type"` // the FFI type: f, d, s
	PackageType             string            `json:"packageType,omitempty"`
	ContentType             string            `json:"contentType"`
	DocumentSize            *int64            `json:"documentSize,omitempty"`
	SymlinkTargetPath       *string           `json:"symlinkTargetPath,omitempty"`
	ContentModificationDate *float64          `json:"contentModificationDate,omitempty"`
	IsUploaded              bool              `json:"isUploaded"`
	IsUploading             bool              `json:"isUploading"`
	ContentVersion          string            `json:"contentVersion"`
	MetadataVersion         string            `json:"metadataVersion"`
	Capabilities            uint64            `json:"capabilities"`
	FileSystemFlags         uint64            `json:"fileSystemFlags"`
	ContentPolicy           int64             `json:"contentPolicy"`
	ExtendedAttributes      map[string][]byte `json:"extendedAttributes"`
	TagData                 []byte            `json:"tagData,omitempty"`
}

// EnumItem is one item of the materialized or pending set: fileproviderd's
// view.
type EnumItem struct {
	ID               string `json:"id"`
	Parent           string `json:"parent"`
	Filename         string `json:"filename"`
	ContentVersion   string `json:"contentVersion"`
	IsUploaded       *bool  `json:"isUploaded,omitempty"`
	IsDownloaded     *bool  `json:"isDownloaded,omitempty"`
	DocumentSize     *int64 `json:"documentSize,omitempty"`
	UploadingError   string `json:"uploadingError,omitempty"`
	DownloadingError string `json:"downloadingError,omitempty"`
}

func readAudit(p string) (*AuditReport, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}

	var r AuditReport
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}

	if r.Version != 1 {
		return nil, fmt.Errorf("%s: report version %d, want 1", p, r.Version)
	}

	return &r, nil
}

// KopiaEntry is one line of `kopia ls -l -r`.
type KopiaEntry struct {
	Path  string
	Kind  byte // '-' file, 'd' directory, 'L' symlink
	Mode  uint32
	Size  int64
	Mtime time.Time
	OID   string
}

// kopiaLine is `kopia ls -l` output: mode, size, date, time, zone, object
// ID, name (a directory's ends in /). The script runs kopia with TZ=UTC.
var kopiaLine = regexp.MustCompile(`^([-dLlpcbS?][-rwxsStT]{9})\s+(\d+)\s+(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d \S+)\s+(\S+)\s+(.+)$`)

// parseKopiaLS reads `kopia ls -l -r <subtree object>`; paths are relative
// to that object. Warnings kopia prints (index blobs, maintenance) are
// skipped.
func parseKopiaLS(r io.Reader) ([]KopiaEntry, error) {
	var out []KopiaEntry

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)

	for sc.Scan() {
		m := kopiaLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}

		size, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return nil, err
		}

		mt, err := time.Parse("2006-01-02 15:04:05 MST", m[3])
		if err != nil {
			return nil, fmt.Errorf("kopia ls time %q: %w", m[3], err)
		}

		if z, _ := mt.Zone(); z != "UTC" {
			return nil, fmt.Errorf("kopia ls time %q: run kopia with TZ=UTC", m[3])
		}

		out = append(out, KopiaEntry{
			Path:  path.Clean(strings.TrimSuffix(m[5], "/")),
			Kind:  m[1][0],
			Mode:  modeBits(m[1][1:]),
			Size:  size,
			Mtime: mt,
			OID:   m[4],
		})
	}

	return out, sc.Err()
}

func modeBits(s string) uint32 {
	var m uint32

	for i, c := range s {
		if c != '-' {
			m |= 1 << (8 - i)
		}
	}

	return m
}

// parseLinks reads "path<TAB>target" lines (the script's kopia show of
// every symlink in the listing).
func parseLinks(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)

	for sc.Scan() {
		if sc.Text() == "" {
			continue
		}

		p, t, ok := strings.Cut(sc.Text(), "\t")
		if !ok {
			return nil, fmt.Errorf("links line %q: no tab", sc.Text())
		}

		out[path.Clean(p)] = t
	}

	return out, sc.Err()
}
