package main

import (
	"bufio"
	"fmt"
	"io"
	"path"
	"strings"
)

// ExpectedRow is one line of the expected-state table: the path relative to
// the scenario's subtree, what every leg should show for it, and the fields
// that are known to differ (design.md Q5 limits, filed bugs) with why.
type ExpectedRow struct {
	Path   string
	Obs    Obs
	Limits map[string]string
}

// expectedColumns is the table's header, in order. Values: "-" means don't
// compare; type is f, d, l, pkg or absent; owner is the owner's rwx digit;
// mtime/btime are RFC 3339 UTC to the second; gid is numeric; xattrs is a
// comma-separated list of names or "none"; tag is a comma-separated list of
// Finder tag names or "none"; materialized is yes or no. limits is
// "field=reason;field=reason" or "-".
var expectedColumns = []string{"path", "type", "size", "owner", "mtime", "btime", "gid", "xattrs", "tag", "symlink", "materialized", "limits"}

// parseExpected reads the tab-separated table. Blank lines and lines
// starting with # are skipped; the first other line is the header.
func parseExpected(r io.Reader) ([]ExpectedRow, error) {
	sc := bufio.NewScanner(r)

	var (
		rows   []ExpectedRow
		header bool
		seen   = map[string]bool{}
		line   int
	)

	for sc.Scan() {
		line++
		text := sc.Text()

		if strings.TrimSpace(text) == "" || strings.HasPrefix(text, "#") {
			continue
		}

		cols := strings.Split(text, "\t")

		if !header {
			if strings.Join(cols, "\t") != strings.Join(expectedColumns, "\t") {
				return nil, fmt.Errorf("line %d: header %q, want %q", line, cols, expectedColumns)
			}

			header = true

			continue
		}

		if len(cols) != len(expectedColumns) {
			return nil, fmt.Errorf("line %d: %d columns, want %d", line, len(cols), len(expectedColumns))
		}

		p := path.Clean(cols[0])
		if seen[p] {
			return nil, fmt.Errorf("line %d: %s listed twice", line, p)
		}

		seen[p] = true

		row := ExpectedRow{Path: p, Obs: Obs{}, Limits: map[string]string{}}

		for i, name := range expectedColumns[1 : len(expectedColumns)-1] {
			row.Obs[name] = cols[i+1]
		}

		switch t := row.Obs[fType]; t {
		case "absent":
			row.Obs = Obs{fExists: "no"}
		case "f", "d", "l", "pkg":
			row.Obs[fExists] = "yes"
			// At quiescence everything is uploaded and nothing pending.
			row.Obs[fUploaded] = "yes"
			row.Obs[fPending] = "no"
			row.Obs[fError] = "none"
		default:
			return nil, fmt.Errorf("line %d: type %q", line, t)
		}

		if lim := cols[len(cols)-1]; lim != "-" && lim != "" {
			for _, kv := range strings.Split(lim, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
				if !ok || v == "" {
					return nil, fmt.Errorf("line %d: limit %q is not field=reason", line, kv)
				}

				if !knownField(k) {
					return nil, fmt.Errorf("line %d: limit on unknown field %q", line, k)
				}

				row.Limits[k] = v
			}
		}

		rows = append(rows, row)
	}

	if err := sc.Err(); err != nil {
		return nil, err
	}

	if !header {
		return nil, fmt.Errorf("no header line")
	}

	return rows, nil
}

func knownField(f string) bool {
	for _, k := range fieldOrder {
		if k == f {
			return true
		}
	}

	return false
}

// extraXattrNames are the xattr names the table mentions: they are
// compared on every leg even when fileproviderd doesn't sync them (the
// known-lossy controls).
func extraXattrNames(rows []ExpectedRow) map[string]bool {
	names := map[string]bool{}

	for _, r := range rows {
		v := r.Obs[fXattrs]
		if v == "" || v == "-" || v == "none" {
			continue
		}

		for _, n := range strings.Split(v, ",") {
			names[n] = true
		}
	}

	return names
}
