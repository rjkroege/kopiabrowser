// fpaudit checks a scenario's subtree of a mounted KopiaBrowser domain
// against the expected-state table written before the scenario ran
// (prompts/120 sub-prompt Z step 5, prompts/151). Read-only: like fpstate
// it opens only clones of fileproviderd's database and the store, and walks
// the mount with dataless materialization off.
//
// Usage:
//
//	fpaudit -expected <table.tsv> -subtree <path> [-audit audit-<ts>.json]
//	        [-kopia-ls ls.txt [-kopia-links links.tsv]] [-json] [-all] <domain-id|display-name>
//
// It joins, by path under the subtree, eight legs (fpcheck.Index is the
// join for the store and fileproviderd's tables, the one fpstate uses):
//
//	expected  the table (tools/fp120-expected.tsv)
//	store     the store's records, as session.ItemFromRecord reports them
//	audit     the Audit Subtree report: Extension.makeItem of every item
//	enum      the same report: fileproviderd's materialized and pending sets
//	fp        FP_snapshot (the last item the extension reported)
//	fs        FS_snapshot (what fileproviderd last saw on disk)
//	disk      lstat, xattrs and link targets on the mount
//	kopia     kopia ls -l -r of the subtree in the newest snapshot
//
// and prints, per path and field, agree / known-limit (<reason>) / MISMATCH.
// Only non-agreeing rows are printed unless -all. Then fpstate's four-way
// report for the whole domain, and anything pending anywhere in it.
//
// Exit status: 0 no MISMATCH, 1 error, 4 a MISMATCH (or a failed fpstate
// check, or a pending item).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpcheck"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
)

type options struct {
	expected, subtree, audit, kopiaLS, kopiaLinks, mount, tmp string
	jsonOut, verbose                                          bool
	walkTimeout                                               time.Duration
}

// Report is one run (-json).
type Report struct {
	Domain   string          `json:"domain"`
	Mount    string          `json:"mount"`
	Subtree  string          `json:"subtree"`
	Legs     []string        `json:"legs"`
	Warnings []string        `json:"warnings"`
	Rows     []Row           `json:"rows"`
	Summary  Summary         `json:"summary"`
	Checks   []fpcheck.Check `json:"checks"`
	// Pending is every item fileproviderd still has pending, anywhere in
	// the domain (from the audit report). Must be empty at quiescence.
	Pending []EnumItem `json:"pending"`
	Taken   time.Time  `json:"taken"`
}

// registerFlags defines fpaudit's flags on fs. Imported packages register
// flags of their own on flag.CommandLine (one already takes -v, found in
// the 151 dry run), and a clash panics at start: TestFlagsRegister.
func registerFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.expected, "expected", "", "the expected-state table (tab-separated, see tools/fp120-expected.tsv)")
	fs.StringVar(&o.subtree, "subtree", "", "the scenario's directory, relative to the mount")
	fs.StringVar(&o.audit, "audit", "", "an Audit Subtree report ($CONTAINER/logs/audit-<ts>.json)")
	fs.StringVar(&o.kopiaLS, "kopia-ls", "", "output of TZ=UTC kopia ls -l -r <subtree object>")
	fs.StringVar(&o.kopiaLinks, "kopia-links", "", "path<TAB>target per symlink in the kopia listing")
	fs.StringVar(&o.mount, "mount", "", "the domain's mount (default: found by its xattr under ~/Library/CloudStorage)")
	fs.StringVar(&o.tmp, "tmp", "", "directory for the clones")
	fs.BoolVar(&o.jsonOut, "json", false, "print the report as JSON")
	fs.BoolVar(&o.verbose, "all", false, "print agreeing rows too")
	fs.DurationVar(&o.walkTimeout, "walk-timeout", 5*time.Minute, "give up on the walk after this long")
}

func main() {
	var o options

	registerFlags(flag.CommandLine, &o)
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: fpaudit -expected <tsv> -subtree <path> [flags] <domain-id|display-name>")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() != 1 || o.expected == "" || o.subtree == "" {
		flag.Usage()
		os.Exit(2)
	}

	r, err := run(context.Background(), o, flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fpaudit:", err)
		os.Exit(1)
	}

	if o.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r) //nolint:errcheck
	} else {
		printReport(os.Stdout, r, o.verbose)
	}

	if !r.ok() {
		os.Exit(4)
	}
}

func (r *Report) ok() bool {
	if r.Summary.Mismatch > 0 || len(r.Pending) > 0 {
		return false
	}

	for _, c := range r.Checks {
		if c.Count > 0 && !c.Info {
			return false
		}
	}

	return true
}

func run(ctx context.Context, o options, arg string) (*Report, error) {
	r := &Report{Subtree: path.Clean(o.subtree), Warnings: []string{}}

	f, err := os.Open(o.expected)
	if err != nil {
		return nil, err
	}

	exp, err := parseExpected(f)
	f.Close() //nolint:errcheck

	if err != nil {
		return nil, fmt.Errorf("%s: %w", o.expected, err)
	}

	dom, err := fpdb.Resolve(arg)
	if err != nil && o.mount == "" {
		return nil, err
	}

	if o.mount != "" {
		v, err := fpdb.GetXattr(o.mount, fpdb.DomainXattr)
		if err != nil {
			return nil, fmt.Errorf("-mount %s: %w", o.mount, err)
		}

		id, ok := strings.CutPrefix(v, fpdb.ProviderID+"/")
		if !ok {
			return nil, fmt.Errorf("-mount %s belongs to %q", o.mount, v)
		}

		dom = fpdb.Domain{ID: id, Mount: o.mount}
	}

	if dom.Mount == "" {
		return nil, fmt.Errorf("domain %s has no mount", dom.ID)
	}

	r.Domain, r.Mount = dom.ID, dom.Mount

	dbPath, err := fpdb.Locate(dom.ID)
	if err != nil {
		return nil, err
	}

	db, err := fpdb.Clone(ctx, dbPath, o.tmp)
	if err != nil {
		return nil, err
	}
	defer db.Close() //nolint:errcheck

	r.Taken = db.Taken

	if warn, err := db.CheckRevision(ctx, false); err != nil {
		return nil, err
	} else if warn != "" {
		r.Warnings = append(r.Warnings, warn)
	}

	tables, err := db.LoadTables(ctx)
	if err != nil {
		return nil, err
	}

	recs, err := fpcheck.ReadStore(ctx, fpcheck.StorePath(dom.ID), o.tmp)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	walk, _, walkErrs, err := fpcheck.Walk(dom.Mount, o.walkTimeout)
	if err != nil {
		return nil, err
	}

	for _, e := range walkErrs {
		r.Warnings = append(r.Warnings, "walk: "+e.Error())
	}

	walk, _ = fpcheck.SplitIgnored(walk)

	in := fpcheck.Inputs{Records: recs, Tables: tables, Walk: walk, WalkModes: true}
	r.Checks = fpcheck.Consistency(in)

	disk, diskErrs := readDisk(dom.Mount, r.Subtree, walk)
	for _, e := range diskErrs {
		r.Warnings = append(r.Warnings, "disk: "+e.Error())
	}

	src := &Sources{Index: fpcheck.NewIndex(in), Subtree: r.Subtree, Disk: disk}

	if src.Audit, err = optional(o.audit, readAudit); err != nil {
		return nil, err
	}

	if o.kopiaLS != "" {
		if src.Kopia, err = readWith(o.kopiaLS, parseKopiaLS); err != nil {
			return nil, err
		}

		if o.kopiaLinks != "" {
			if src.Links, err = readWith(o.kopiaLinks, parseLinks); err != nil {
				return nil, err
			}
		}
	}

	rows, legs, pending, warns := audit(exp, src)
	r.Rows, r.Legs, r.Pending = rows, legs, pending
	r.Warnings = append(r.Warnings, warns...)
	r.Summary = summarize(rows)

	return r, nil
}

// audit builds the legs and compares them. It is run's pure part.
func audit(exp []ExpectedRow, src *Sources) (rows []Row, legNames []string, pending []EnumItem, warnings []string) {
	extra := extraXattrNames(exp)
	src.Keep = func(n string) bool { return extra[n] || fileProviderSyncs(n) }

	legs := map[string]Leg{legExpected: {}}

	if src.Index.Records() != nil {
		legs[legStore] = storeLeg(src)
	}

	legs[legFP] = fpLeg(src)
	legs[legFS] = fsLeg(src)

	if src.Disk != nil {
		legs[legDisk] = diskLeg(src)
	}

	if a := src.Audit; a != nil {
		legs[legAudit], legs[legEnum] = auditLegs(src)

		if a.Truncated {
			warnings = append(warnings, "the audit report was truncated")
		}

		if a.MaterializedError != "" {
			warnings = append(warnings, "materialized set not read: "+a.MaterializedError)
		}

		if a.PendingError != "" {
			warnings = append(warnings, "pending set not read: "+a.PendingError)
		}

		pending = a.Pending
	}

	if src.Kopia != nil {
		legs[legKopia] = kopiaLeg(src, legs[legStore])
	}

	for _, n := range legOrder {
		if _, ok := legs[n]; ok {
			legNames = append(legNames, n)
		}
	}

	if pending == nil {
		pending = []EnumItem{}
	}

	return compare(exp, legs), legNames, pending, warnings
}

func optional[T any](p string, read func(string) (T, error)) (T, error) {
	var zero T
	if p == "" {
		return zero, nil
	}

	return read(p)
}

func readWith[T any](p string, parse func(io.Reader) (T, error)) (T, error) {
	f, err := os.Open(p)
	if err != nil {
		var zero T
		return zero, err
	}
	defer f.Close() //nolint:errcheck

	v, err := parse(f)
	if err != nil {
		return v, fmt.Errorf("%s: %w", p, err)
	}

	return v, nil
}

func printReport(w io.Writer, r *Report, verbose bool) {
	fmt.Fprintf(w, "domain  %s\nmount   %s\nsubtree %s\nlegs    %s\n", r.Domain, r.Mount, r.Subtree, strings.Join(r.Legs, " "))
	fmt.Fprintf(w, "db      cloned %s\n", r.Taken.Format(time.RFC3339))

	for _, warn := range r.Warnings {
		fmt.Fprintf(w, "! %s\n", warn)
	}

	fmt.Fprintf(w, "\n%-34s %-12s %-12s %s\n", "path", "field", "verdict", "values")

	for _, row := range r.Rows {
		if row.Verdict == vAgree && !verbose {
			continue
		}

		verdict := row.Verdict
		if row.Reason != "" {
			verdict += " (" + row.Reason + ")"
		}

		fmt.Fprintf(w, "%-34s %-12s %s\n", row.Path, row.Field, verdict)
		fmt.Fprintf(w, "%-34s %-12s   %s\n", "", "", formatValues(row.Values, r.Legs))
	}

	s := r.Summary
	fmt.Fprintf(w, "\nsummary: %d agree, %d known-limit, %d MISMATCH\n", s.Agree, s.Known, s.Mismatch)

	fmt.Fprintln(w, "\nfpstate four-way report, whole domain:")

	for _, c := range r.Checks {
		switch {
		case c.Skipped != "":
			fmt.Fprintf(w, "  %-19s  -  skipped: %s\n", c.Name, c.Skipped)
		case c.Count == 0:
			fmt.Fprintf(w, "  %-19s  0\n", c.Name)
		default:
			info := ""
			if c.Info {
				info = " (info)"
			}

			fmt.Fprintf(w, "  %-19s %2d%s %s\n", c.Name, c.Count, info, c.Desc)

			for _, e := range c.Examples {
				fmt.Fprintf(w, "        %s\n", e)
			}
		}
	}

	fmt.Fprintf(w, "\npending anywhere in the domain: %d\n", len(r.Pending))

	for _, p := range r.Pending {
		fmt.Fprintf(w, "  %s %s up=%q down=%q\n", p.ID, p.Filename, p.UploadingError, p.DownloadingError)
	}
}

func formatValues(v map[string]string, legs []string) string {
	var parts []string

	for _, l := range legs {
		if x, ok := v[l]; ok {
			parts = append(parts, l+"="+x)
		}
	}

	// Legs not in the column list (none today) go last, sorted.
	var rest []string

	for l := range v {
		if !contains(legs, l) {
			rest = append(rest, l)
		}
	}

	sort.Strings(rest)

	for _, l := range rest {
		parts = append(parts, l+"="+v[l])
	}

	return strings.Join(parts, " ")
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}

	return false
}
