package main

import (
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fpcheck"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
)

// Sources is everything one audit reads. Index (fpdb tables plus the store
// records) is fpcheck's join, the one fpstate uses; Records may be nil.
// Disk paths are relative to the mount, Kopia and Links to the subtree.
type Sources struct {
	Index   *fpcheck.Index
	Subtree string // relative to the domain root; "." for the whole domain
	Disk    []DiskEntry
	Audit   *AuditReport
	Kopia   []KopiaEntry
	Links   map[string]string
	// Keep says which xattr names are compared: the ones fileproviderd
	// syncs, plus the ones the expected table names.
	Keep func(string) bool
}

// rel is p (relative to the domain root) relative to the subtree, or false
// when it's outside.
func (s *Sources) rel(p string) (string, bool) {
	if strings.Contains(p, "<") {
		return "", false // an unknown ancestor: not placed
	}

	if s.Subtree == "." {
		return p, true
	}

	if p == s.Subtree {
		return ".", true
	}

	if r, ok := strings.CutPrefix(p, s.Subtree+"/"); ok {
		return r, true
	}

	return "", false
}

func fmtTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }

func fmtUnix(sec float64) string {
	whole, frac := math.Modf(sec)
	return fmtTime(time.Unix(int64(whole), int64(frac*1e9)))
}

func owner(mode uint32) string { return strconv.Itoa(int(mode>>6) & 7) }

func yesNo(b bool) string {
	if b {
		return "yes"
	}

	return "no"
}

// itemTypeOf maps the extension's item type to the table's.
func itemTypeOf(t, pkg string) string {
	switch {
	case t == "d" && pkg != "":
		return "pkg"
	case t == "s":
		return "l"
	}

	return t
}

// storeLeg is the store's view: what the extension would report for every
// live record (session.ItemFromRecord, as fpstate compares it).
func storeLeg(s *Sources) Leg {
	leg := Leg{}

	for id, rec := range s.Index.Records() {
		if rec.Tombstone {
			continue
		}

		p, ok := s.rel(s.Index.StorePath(id))
		if !ok {
			continue
		}

		it := session.ItemFromRecord(rec)
		o := Obs{
			fExists:   "yes",
			fType:     itemTypeOf(it.Type, it.PackageType),
			fMtime:    fmtTime(it.ModTime),
			fXattrs:   xattrNames(it.Xattrs, s.Keep),
			fTag:      tagValue(it.Xattrs[userTagsXattr]),
			fVersion:  it.Version,
			fUploaded: yesNo(!it.Dirty),
			fBtime:    "none",
		}

		if it.Type == "f" {
			o[fSize] = strconv.FormatInt(it.Size, 10)
		}

		if it.Mode != 0 {
			o[fOwner] = owner(it.Mode)
		}

		if rec.SymlinkTarget != "" {
			o[fSymlink] = rec.SymlinkTarget
		}

		if rec.BirthTime != 0 {
			o[fBtime] = fmtTime(time.Unix(0, rec.BirthTime))
		}

		if rec.Base != nil {
			if de, err := gokopiafp.DecodeDirEntry(rec.Base); err == nil {
				o[fGid] = strconv.FormatUint(uint64(de.GroupID), 10)

				if de.Attributes != nil && de.Attributes.BirthTime != 0 && rec.BirthTime == 0 {
					o[fBtime] = fmtTime(de.Attributes.BirthTime.ToTime())
				}
			}
		}

		leg[p] = o
	}

	return leg
}

// fpLeg is FP_snapshot: the last item the extension reported, as
// fileproviderd stored it (the structural version parsed field by field).
func fpLeg(s *Sources) Leg {
	leg := Leg{}

	for id, f := range s.Index.FPByID {
		if id == fpdb.TrashID {
			continue
		}

		p, ok := s.rel(s.Index.FPPath(id))
		if !ok {
			continue
		}

		o := Obs{fExists: "yes", fVersion: f.ContentVersion, fUploaded: yesNo(f.Uploaded != 0)}

		if sv, err := fpcheck.ParseStructural(f.StructuralVersion); err == nil {
			o[fMtime] = fmtUnix(sv.Mtime)

			if sv.Mode != 0 {
				o[fOwner] = owner(sv.Mode)
			}

			if rec, ok := s.Index.Live(fpcheck.ToStoreID(id)); ok && rec.Type == "f" {
				o[fSize] = strconv.FormatInt(sv.Size, 10)
			}
		}

		leg[p] = o
	}

	return leg
}

// fsLeg is FS_snapshot: what fileproviderd last saw on disk.
func fsLeg(s *Sources) Leg {
	leg := Leg{}

	for _, f := range s.Index.FSByID {
		if f.FileID == 0 && f.ID != 0 {
			continue
		}

		p, ok := s.rel(s.Index.FSPath(f))
		if !ok {
			continue
		}

		o := Obs{fExists: "yes", fMaterialized: yesNo(f.Dataless == 0)}
		if f.Permissions != 0 {
			o[fOwner] = owner(uint32(f.Permissions)) //nolint:gosec
		}

		leg[p] = o
	}

	return leg
}

// diskLeg is lstat of the mount.
func diskLeg(s *Sources) Leg {
	leg := Leg{}

	for _, d := range s.Disk {
		p, ok := s.rel(d.Rel)
		if !ok {
			continue
		}

		t := string(d.Kind)
		o := Obs{
			fExists:  "yes",
			fType:    t,
			fMtime:   fmtTime(d.Mtime),
			fBtime:   fmtTime(d.Btime),
			fGid:     strconv.FormatUint(uint64(d.Gid), 10),
			fXattrs:  xattrNames(d.Xattrs, s.Keep),
			fTag:     tagValue(d.Xattrs[userTagsXattr]),
			fOwner:   owner(d.Mode),
			fSymlink: d.Link,
		}

		if d.Kind == 'f' {
			o[fSize] = strconv.FormatInt(d.Size, 10)
		}

		if d.Kind != 'l' {
			o[fMaterialized] = yesNo(!d.Dataless)
		} else {
			delete(o, fOwner)
		}

		if d.Kind == 'd' {
			// A package is a directory on disk; the table and the
			// extension call it pkg.
			if rec, ok := s.storeRecordAt(p); ok && rec == "pkg" {
				o[fType] = "pkg"
			}
		}

		leg[p] = o
	}

	return leg
}

// storeRecordAt is the store's type at p (relative to the subtree).
func (s *Sources) storeRecordAt(p string) (string, bool) {
	for id, rec := range s.Index.Records() {
		if rec.Tombstone || rec.PackageType == "" {
			continue
		}

		if q, ok := s.rel(s.Index.StorePath(id)); ok && q == p {
			return "pkg", true
		}
	}

	return "", false
}

// auditLegs are the Audit Subtree report's two views: the items the
// extension builds (audit) and fileproviderd's materialized and pending
// sets (enum).
func auditLegs(s *Sources) (audit, enum Leg) {
	a := s.Audit
	audit, enum = Leg{}, Leg{}

	mat := map[string]EnumItem{}
	for _, e := range a.Materialized {
		mat[e.ID] = e
	}

	pend := map[string]EnumItem{}
	for _, e := range a.Pending {
		pend[e.ID] = e
	}

	for _, it := range a.Items {
		p, ok := s.rel(path.Join(a.RootPath, it.Path))
		if !ok {
			continue
		}

		t := itemTypeOf(it.Type, it.PackageType)
		o := Obs{
			fExists:   "yes",
			fType:     t,
			fVersion:  it.ContentVersion,
			fUploaded: yesNo(it.IsUploaded),
			fXattrs:   xattrNames(it.ExtendedAttributes, s.Keep),
			fTag:      tagValue(it.TagData),
		}

		if it.DocumentSize != nil && t == "f" {
			o[fSize] = strconv.FormatInt(*it.DocumentSize, 10)
		}

		if it.ContentModificationDate != nil {
			o[fMtime] = fmtUnix(*it.ContentModificationDate)
		}

		if it.SymlinkTargetPath != nil {
			o[fSymlink] = *it.SymlinkTargetPath
		}

		if t == "f" || t == "d" {
			o[fOwner] = ownerFromFlags(it.FileSystemFlags)
		}

		audit[p] = o

		e := Obs{}

		// fileproviderd's set items carry no item version, and isUploaded is
		// false for every one of them, clean or not (guest, macOS 27.2,
		// prompts/151 dry run): only membership is compared.
		if a.MaterializedError == "" && (t == "f" || t == "pkg") {
			m, in := mat[it.ID]
			e[fMaterialized] = yesNo(in)

			if in && m.ContentVersion != "" {
				e[fVersion] = m.ContentVersion
			}
		}

		if a.PendingError == "" {
			pi, in := pend[it.ID]
			e[fPending] = yesNo(in)

			errs := []string{}
			for _, x := range []EnumItem{pi, mat[it.ID]} {
				for _, m := range []string{x.UploadingError, x.DownloadingError} {
					if m != "" {
						errs = append(errs, m)
					}
				}
			}

			if len(errs) == 0 {
				e[fError] = "none"
			} else {
				e[fError] = strings.Join(errs, "; ")
			}
		}

		enum[p] = e
	}

	return audit, enum
}

// ownerFromFlags inverts Item.fileSystemFlags (NSFileProviderFileSystemFlags:
// userExecutable 1, userReadable 2, userWritable 4) to the owner's digit.
func ownerFromFlags(f uint64) string {
	var d int
	if f&2 != 0 {
		d |= 4
	}

	if f&4 != 0 {
		d |= 2
	}

	if f&1 != 0 {
		d |= 1
	}

	return strconv.Itoa(d)
}

// kopiaLeg is the snapshot after the scenario, from kopia ls -l -r of the
// subtree's directory object.
func kopiaLeg(s *Sources, storeTypes Leg) Leg {
	leg := Leg{".": {fExists: "yes", fType: "d"}}

	for _, k := range s.Kopia {
		o := Obs{fExists: "yes", fOwner: owner(k.Mode)}

		switch k.Kind {
		case '-':
			o[fType] = "f"
			o[fSize] = strconv.FormatInt(k.Size, 10)
			o[fMtime] = fmtTime(k.Mtime)
		case 'd':
			o[fType] = "d"
			if storeTypes[k.Path][fType] == "pkg" {
				o[fType] = "pkg"
			}
		case 'L', 'l':
			o[fType] = "l"
			o[fMtime] = fmtTime(k.Mtime)
			delete(o, fOwner)

			if t, ok := s.Links[k.Path]; ok {
				o[fSymlink] = t
			}
		default:
			o[fType] = string(k.Kind)
		}

		leg[k.Path] = o
	}

	return leg
}
