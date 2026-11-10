// fpstate measures one KopiaBrowser domain's reconciliation backlog and
// checks its four states against each other (prompts/080 W7, prompts/145).
// Read-only and unsandboxed: it never opens fileproviderd's or the
// extension's own files, only clones of them.
//
// Usage:
//
//	fpstate [flags] <domain-id|display-name>
//	fpstate [flags] -capture build/fpstate/<label>
//
// Inputs per run:
//   - a clone of fileproviderd's database for the domain (fpdb.Locate,
//     cp -c of db-wal then db, PRAGMA quick_check);
//   - a clone (cp -c) of the domain's store.bbolt, opened read-only with a
//     timeout (prompts/122);
//   - a walk of the mount with dataless materialization turned off
//     (gokopiafp/fswalk; no find, no ls, never descends into a dataless
//     directory).
//
// -capture reads a prompts/080 capture directory instead (fpd/db,
// store.ndjson, fs.txt).
//
// Output:
//  1. The backlog headline (080 W7.1): reconciliation rows not at rest, in
//     buckets that don't overlap, our upload backlog, retrying throttle
//     rows, the anchor-expiry signature (144), tombstones.
//  2. The four-way consistency report (W7.2): store / FP_snapshot +
//     reconciliation_table / FS_snapshot (by inode) / the walk. The only
//     detector for a stale content version (080 E14(a)).
//  3. The materialization census (W7.3): the root FS_snapshot row's
//     recursive counts against the walk's.
//
// -headline prints only 1 (no store, no walk). -json prints a Report.
// Exit status: 0 consistent, 1 error, 4 when a consistency check or the
// census found a difference.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpcheck"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
)

// Report is everything one run found (-json).
type Report struct {
	Domain    string        `json:"domain"`
	Mount     string        `json:"mount,omitempty"`
	Database  string        `json:"database"`
	Warnings  []string      `json:"warnings"`
	Backlog   *fpdb.Backlog `json:"backlog"`
	StoreLive int           `json:"storeLive"`
	// StoreDirty is the store's dirty count, the cross-check for
	// Backlog.NotCommitted (-1 when the store wasn't read).
	StoreDirty int     `json:"storeDirty"`
	Checks     []Check `json:"checks,omitempty"`
	// Ignored counts files on disk that fileproviderd never reconciles
	// (.DS_Store), left out of the checks and the census.
	Ignored int       `json:"ignored"`
	Census  *Census   `json:"census,omitempty"`
	Elapsed string    `json:"elapsed"`
	Taken   time.Time `json:"taken"`
}

// Census compares the root FS_snapshot row's recursive counts with the
// walk's (unenumerated directories count as one dataless item each).
type Census struct {
	DBDataless       int64  `json:"dbDataless"`
	DBMaterialized   int64  `json:"dbMaterialized"`
	WalkDataless     int    `json:"walkDataless"`
	WalkMaterialized int    `json:"walkMaterialized"`
	WalkLine         string `json:"walkLine"`
}

// OK is whether the two agree.
func (c *Census) OK() bool {
	return c.DBDataless == int64(c.WalkDataless) && c.DBMaterialized == int64(c.WalkMaterialized)
}

type options struct {
	jsonOut, headline, force, noWalk, noStore bool
	capture, tmp, mount                       string
	walkTimeout                               time.Duration
}

func main() {
	var o options

	flag.BoolVar(&o.jsonOut, "json", false, "print the report as JSON")
	flag.BoolVar(&o.headline, "headline", false, "only the backlog headline (no store, no walk)")
	flag.BoolVar(&o.force, "force", false, "read a database whose revision isn't the decoded one (warns)")
	flag.BoolVar(&o.noWalk, "no-walk", false, "don't walk the mount")
	flag.BoolVar(&o.noStore, "no-store", false, "don't read the store")
	flag.StringVar(&o.capture, "capture", "", "read a prompts/080 capture directory instead of a live domain")
	flag.StringVar(&o.tmp, "tmp", "", "directory for the clones (default: the system temp directory)")
	flag.StringVar(&o.mount, "mount", "", "the domain's mount (default: found by its xattr under ~/Library/CloudStorage)")
	flag.DurationVar(&o.walkTimeout, "walk-timeout", 5*time.Minute, "give up on the walk after this long")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: fpstate [flags] <domain-id|display-name>\n       fpstate [flags] -capture <dir>")
		flag.PrintDefaults()
	}
	flag.Parse()

	if (o.capture == "") == (flag.NArg() != 1) {
		flag.Usage()
		os.Exit(2)
	}

	r, err := run(context.Background(), o, flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fpstate:", err)
		os.Exit(1)
	}

	if o.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r) //nolint:errcheck
	} else {
		printReport(os.Stdout, r)
	}

	if !r.consistent() {
		os.Exit(4)
	}
}

func (r *Report) consistent() bool {
	for _, c := range r.Checks {
		if c.Count > 0 && !c.Info {
			return false
		}
	}

	return r.Census == nil || r.Census.OK()
}

func run(ctx context.Context, o options, arg string) (*Report, error) {
	start := time.Now()
	r := &Report{Warnings: []string{}, StoreDirty: -1}

	var (
		dbPath, storePath string
		in                Inputs
	)

	if o.capture != "" {
		dbPath = filepath.Join(o.capture, "fpd", "db")
		r.Domain = captureDomain(o.capture)
		r.Mount = "(capture " + o.capture + ")"
	} else {
		dom, err := resolveDomain(arg, o.mount)
		if err != nil {
			return nil, err
		}

		r.Domain, r.Mount = dom.id, dom.mount
		if dom.mount == "" {
			r.Warnings = append(r.Warnings, "no mount found for this domain; not walking")
		}

		if dbPath, err = fpdb.Locate(dom.id); err != nil {
			return nil, err
		}

		storePath = fpcheck.StorePath(dom.id)
	}

	r.Database = dbPath

	db, err := fpdb.Clone(ctx, dbPath, o.tmp)
	if err != nil {
		return nil, err
	}
	defer db.Close() //nolint:errcheck

	r.Taken = db.Taken

	warn, err := db.CheckRevision(ctx, o.force)
	if err != nil {
		return nil, err
	}

	if warn != "" {
		r.Warnings = append(r.Warnings, warn)
	}

	if r.Backlog, err = db.Backlog(ctx); err != nil {
		return nil, err
	}

	if o.headline {
		r.Elapsed = time.Since(start).Round(time.Millisecond).String()
		return r, nil
	}

	if in.Tables, err = db.LoadTables(ctx); err != nil {
		return nil, err
	}

	if !o.noStore {
		if o.capture != "" {
			in.Records, err = fpcheck.ReadNDJSON(filepath.Join(o.capture, "store.ndjson"))
		} else {
			in.Records, err = fpcheck.ReadStore(ctx, storePath, o.tmp)
		}

		if err != nil {
			r.Warnings = append(r.Warnings, "store not read: "+err.Error())
			in.Records = nil
		} else {
			r.StoreDirty = 0

			for _, rec := range in.Records {
				if rec.Tombstone {
					continue
				}

				r.StoreLive++

				if rec.Dirty {
					r.StoreDirty++
				}
			}
		}
	}

	var walkCensus *fswalk.Census

	if !o.noWalk {
		var (
			c   fswalk.Census
			err error
		)

		switch {
		case o.capture != "":
			var text []byte
			if text, err = os.ReadFile(filepath.Join(o.capture, "fs.txt")); err == nil {
				in.Walk, c, err = fswalk.Parse(string(text))
			}
		case r.Mount != "":
			var errs []error

			in.Walk, c, errs, err = fpcheck.Walk(r.Mount, o.walkTimeout)
			in.WalkModes = true

			for _, e := range errs {
				fmt.Fprintln(os.Stderr, "fpstate: walk:", e)
			}
		default:
			err = errors.New("no mount")
		}

		if err != nil {
			r.Warnings = append(r.Warnings, "not walked: "+err.Error())
			in.Walk = nil
		} else {
			var ignored []fswalk.Entry

			in.Walk, ignored = fpcheck.SplitIgnored(in.Walk)
			r.Ignored = len(ignored)

			if len(ignored) > 0 {
				c = fswalk.CensusOf(in.Walk)
				c.Errors = 0
			}

			walkCensus = &c
		}
	}

	r.Checks = Consistency(in)

	if walkCensus != nil {
		r.Census = &Census{
			DBDataless:       in.Tables.Census.Dataless,
			DBMaterialized:   in.Tables.Census.Materialized(),
			WalkDataless:     walkCensus.Dataless(),
			WalkMaterialized: walkCensus.Materialized(),
			WalkLine:         walkCensus.String(),
		}
	}

	r.Elapsed = time.Since(start).Round(time.Millisecond).String()

	return r, nil
}

type domain struct{ id, mount string }

// resolveDomain finds the domain ID and its mount from a domain ID or a
// display name. Mounts are found by their own xattr
// (com.apple.file-provider-domain-id) under ~/Library/CloudStorage; only
// the top-level folders are read, nothing inside a mount.
func resolveDomain(arg, mount string) (domain, error) {
	if mount != "" {
		v, err := fpdb.GetXattr(mount, fpdb.DomainXattr)
		if err != nil {
			return domain{}, fmt.Errorf("-mount %s: %w", mount, err)
		}

		id, ok := strings.CutPrefix(v, fpdb.ProviderID+"/")
		if !ok {
			return domain{}, fmt.Errorf("-mount %s belongs to %q, not %s", mount, v, fpdb.ProviderID)
		}

		if arg != id && filepath.Base(mount) != "KopiaBrowser-"+arg {
			return domain{}, fmt.Errorf("-mount %s is domain %s, not %q", mount, id, arg)
		}

		return domain{id, mount}, nil
	}

	d, err := fpdb.Resolve(arg)
	if err != nil {
		return domain{}, err
	}

	return domain{d.ID, d.Mount}, nil
}

func captureDomain(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "meta.txt"))
	if err != nil {
		return "(capture)"
	}

	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "domain="); ok {
			return strings.TrimPrefix(v, fpdb.ProviderID+"/")
		}
	}

	return "(capture)"
}
