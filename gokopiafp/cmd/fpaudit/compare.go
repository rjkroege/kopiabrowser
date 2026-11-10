package main

import (
	"path"
	"sort"
	"strings"
)

// The legs, in column order. expected is the table written before the run;
// the others are the states fpaudit reads.
const (
	legExpected = "expected"
	legStore    = "store" // the store's records (a cp -c clone), as session.ItemFromRecord
	legAudit    = "audit" // the Audit Subtree report: Extension.makeItem for every item
	legEnum     = "enum"  // the same report: fileproviderd's materialized and pending sets
	legFP       = "fp"    // FP_snapshot: the items as the extension last reported them
	legFS       = "fs"    // FS_snapshot: the items as fileproviderd last saw them on disk
	legDisk     = "disk"  // lstat of the mount (fswalk, dataless-safe)
	legKopia    = "kopia" // kopia ls -l -r of the snapshot after the scenario
)

var legOrder = []string{legExpected, legStore, legAudit, legEnum, legFP, legFS, legDisk, legKopia}

// The fields. Each leg reports the ones it can see.
const (
	fExists       = "exists"
	fType         = "type"
	fSize         = "size"
	fOwner        = "owner"
	fMtime        = "mtime"
	fBtime        = "btime"
	fGid          = "gid"
	fXattrs       = "xattrs"
	fTag          = "tag"
	fSymlink      = "symlink"
	fMaterialized = "materialized"
	fVersion      = "version"
	fUploaded     = "uploaded"
	fPending      = "pending"
	fError        = "error"
)

var fieldOrder = []string{fExists, fType, fSize, fOwner, fMtime, fBtime, fGid, fXattrs, fTag, fSymlink,
	fMaterialized, fVersion, fUploaded, fPending, fError}

// fieldsFor are the fields compared for an item of type t (f, d, l, pkg).
// btime and gid are compared only where the expected table names a value
// (they're disk-local otherwise: kopia keeps no birth time for a plain
// file, and the group never syncs; design.md Q5).
var fieldsFor = map[string][]string{
	"f":   {fSize, fOwner, fMtime, fXattrs, fTag, fMaterialized, fVersion, fUploaded, fPending, fError},
	"d":   {fOwner, fXattrs, fTag, fVersion, fUploaded, fPending, fError},
	"pkg": {fMaterialized, fVersion, fUploaded, fPending, fError},
	"l":   {fSymlink, fMtime, fVersion, fUploaded, fPending, fError},
}

// Obs is one leg's view of one path: field → value. A leg that doesn't see
// the item has only exists=no.
type Obs map[string]string

var absent = Obs{fExists: "no"}

// Leg is every path one leg saw, relative to the subtree root.
type Leg map[string]Obs

// Verdicts.
const (
	vAgree    = "agree"
	vKnown    = "known-limit"
	vMismatch = "MISMATCH"
)

// Row is one (path, field) comparison.
type Row struct {
	Path    string            `json:"path"`
	Field   string            `json:"field"`
	Verdict string            `json:"verdict"`
	Reason  string            `json:"reason,omitempty"`
	Values  map[string]string `json:"values"`
}

// builtinLimits are differences fpaudit knows about without the expected
// table naming them, per (type, field).
var builtinLimits = map[string]string{
	"d/" + fVersion: "145 dir-version: FP_snapshot keeps a directory's old version after a commit",
}

// compare joins the legs by path and judges every field. legs[legExpected]
// must be set; rows of the expected table carry their own limits.
func compare(exp []ExpectedRow, legs map[string]Leg) []Row {
	byPath := map[string]ExpectedRow{}
	for _, e := range exp {
		byPath[e.Path] = e
	}

	// Paths inside a package aren't items to fileproviderd (prompts/074).
	var pkgs []string

	for p, o := range legs[legStore] {
		if o[fType] == "pkg" {
			pkgs = append(pkgs, p)
		}
	}

	for _, e := range exp {
		if e.Obs[fType] == "pkg" {
			pkgs = append(pkgs, e.Path)
		}
	}

	insidePkg := func(p string) bool {
		for _, k := range pkgs {
			if strings.HasPrefix(p, k+"/") {
				return true
			}
		}

		return false
	}

	paths := map[string]bool{}

	for _, l := range legs {
		for p := range l {
			if !insidePkg(p) && !ignoredPath(p) {
				paths[p] = true
			}
		}
	}

	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}

	sort.Strings(sorted)

	var rows []Row

	for _, p := range sorted {
		e, listed := byPath[p]
		if !listed {
			e = ExpectedRow{Path: p, Obs: Obs{fExists: "no"}, Limits: map[string]string{}}
		}

		obs := map[string]Obs{}

		for _, name := range legOrder {
			l, ok := legs[name]
			if !ok {
				continue
			}

			if name == legExpected {
				obs[name] = e.Obs
				continue
			}

			if o, ok := l[p]; ok {
				obs[name] = o
			} else {
				obs[name] = absent
			}
		}

		rows = append(rows, judge(p, fExists, obs, e, listed))

		t := itemType(obs)
		fields := append([]string{fType}, fieldsFor[t]...)

		for _, f := range []string{fBtime, fGid} {
			if v := e.Obs[f]; v != "" && v != "-" {
				fields = append(fields, f)
			}
		}

		for _, f := range fields {
			r := judge(p, f, obs, e, listed)
			if len(r.Values) < 2 {
				continue // nothing to compare
			}

			if r.Verdict == vMismatch {
				if why, ok := builtinLimits[t+"/"+f]; ok && e.Limits[f] == "" {
					r.Verdict, r.Reason = vKnown, why
				}
			}

			rows = append(rows, r)
		}
	}

	return rows
}

// itemType is the item's type from the expected table, else the first leg
// that has one.
func itemType(obs map[string]Obs) string {
	for _, name := range legOrder {
		if t := obs[name][fType]; t != "" && t != "-" {
			return t
		}
	}

	return ""
}

func judge(p, field string, obs map[string]Obs, e ExpectedRow, listed bool) Row {
	r := Row{Path: p, Field: field, Values: map[string]string{}}

	for name, o := range obs {
		if field != fExists && o[fExists] == "no" {
			continue
		}

		v, ok := o[field]
		if !ok || v == "-" {
			continue
		}

		r.Values[name] = v
	}

	distinct := map[string]bool{}
	for _, v := range r.Values {
		distinct[normalize(field, v)] = true
	}

	switch {
	case len(distinct) <= 1:
		r.Verdict = vAgree
	case e.Limits[field] != "":
		r.Verdict, r.Reason = vKnown, e.Limits[field]
	default:
		r.Verdict = vMismatch
		if !listed && field == fExists {
			r.Reason = "not in the expected table"
		}
	}

	return r
}

// normalize maps equivalent spellings of a value together.
func normalize(field, v string) string {
	switch field {
	case fMtime, fBtime:
		// Whole seconds: kopia ls prints seconds, FP_snapshot milliseconds.
		if i := strings.IndexByte(v, '.'); i >= 0 {
			return v[:i]
		}
	}

	return v
}

// ignoredPath: files fileproviderd never reconciles (fpcheck.IgnoredNames).
func ignoredPath(p string) bool {
	return path.Base(p) == ".DS_Store"
}

// Summary counts the verdicts.
type Summary struct {
	Agree    int `json:"agree"`
	Known    int `json:"knownLimit"`
	Mismatch int `json:"mismatch"`
}

func summarize(rows []Row) Summary {
	var s Summary

	for _, r := range rows {
		switch r.Verdict {
		case vAgree:
			s.Agree++
		case vKnown:
			s.Known++
		default:
			s.Mismatch++
		}
	}

	return s
}
