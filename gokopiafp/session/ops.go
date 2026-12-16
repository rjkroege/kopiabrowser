package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob/filesystem"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// Item is the FFI-facing item shape (maps to NSFileProviderItem in Swift).
type Item struct {
	ID      string    `json:"id"`
	Parent  string    `json:"parent"`
	Name    string    `json:"name"`
	Type    string    `json:"type"` // "f", "d", "s"
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	Dirty   bool      `json:"dirty,omitempty"`
	// Uploading is true for a dirty item while its snapshot push is in flight
	// (P2): Swift maps it to NSFileProviderItem.isUploading (the spinner).
	Uploading bool `json:"uploading,omitempty"`
	// Version backs NSFileProviderItemVersion.contentVersion: the kopia
	// object ID for clean items, "local:<generation>" for dirty ones. A
	// clean file this session uploaded keeps its "local:<generation>" while
	// its Base still holds those bytes (store.Record.ContentVersion).
	Version string `json:"version"`
	// UnderGit is true for a historical (.snapshots/) item whose path passes
	// through a `.git` directory component (prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md
	// tactic 2). Item.swift uses it to force a generic content type instead
	// of resolving one from the filename extension — git-annex's hashed key
	// names preserve the original extension, so without this a git-annex
	// object gets the same rich, specific UTType as a real media file,
	// inviting whatever deeper content analysis Spotlight does for that
	// type. Computed for the historical tree via a cheap path-string check
	// (snapshots.go's underGitPath) and for the live tree via a memoized
	// store ancestor walk (underGitLive, below) — itemFromRecordLive is the
	// live-tree equivalent of the pre-prompts/054 historical tree already setting it.
	UnderGit bool `json:"underGit,omitempty"`
	// SymlinkTarget is the link target for a Type=="s" item — Item.swift's
	// NSFileProviderItem.symlinkTargetPath (prompts/065: without it, macOS
	// refuses fetch-content on a .symbolicLink-typed item with
	// NSFeatureUnsupportedError, never even calling into the extension).
	// Empty for every other type.
	SymlinkTarget string `json:"symlinkTarget,omitempty"`
	// PackageType is the UTType identifier of a Type=="d" item that
	// fileproviderd knows as a package (store.Record.PackageType). Item.swift
	// reports it as the contentType, with file-like capabilities.
	PackageType string `json:"packageType,omitempty"`
	// Mode is the item's permission bits and Xattrs its extended attributes
	// (prompts/112), as kopia stores them: what the snapshot recorded, or the
	// local change not yet snapshotted. Xattr values are base64 in JSON, the
	// same encoding as kopia's DirEntry attrs. Swift maps them to
	// fileSystemFlags and extendedAttributes. Mode 0 means unknown.
	Mode   uint32            `json:"mode,omitempty"`
	Xattrs map[string][]byte `json:"xattrs,omitempty"`
}

// metadataFromDirEntry fills it's Mode and Xattrs from a snapshot entry.
func (it *Item) metadataFromDirEntry(de *snapshot.DirEntry) {
	it.Mode = uint32(de.Permissions) //nolint:gosec

	if de.Attributes != nil {
		it.Xattrs = publicXattrs(de.Attributes.Xattrs)
	}
}

// publicXattrs is x without the private xattrs (isPrivateXattr):
// fileproviderd must never see them. x itself is not changed.
func publicXattrs(x map[string][]byte) map[string][]byte {
	var out map[string][]byte

	for name, v := range x {
		if isPrivateXattr(name) {
			continue
		}

		if out == nil {
			out = make(map[string][]byte, len(x))
		}

		out[name] = v
	}

	return out
}

// withPrivateXattrs is x, from fileproviderd, with item id's stored
// private xattrs put back and any private ones x claims dropped:
// fileproviderd never sees them, so a whole-set replace from it must not
// erase or forge them (store.PackageTypeXattr, prompts/110).
func withPrivateXattrs(x map[string][]byte, id string, st *store.Store) map[string][]byte {
	out := publicXattrs(x)
	if out == nil {
		out = map[string][]byte{}
	}

	if rec, ok := st.Get(id); ok {
		for name, v := range rec.EffectiveXattrs() {
			if isPrivateXattr(name) {
				out[name] = v
			}
		}
	}

	return out
}

// ItemFromRecord is the item the extension reports for rec, without the
// parts that need the repository (UnderGit, a committed symlink's target).
// cmd/fpstate compares it with what fileproviderd recorded (prompts/145).
func ItemFromRecord(rec store.Record) Item { return itemFromRecord(rec) }

func itemFromRecord(rec store.Record) Item {
	it := Item{
		ID:      rec.ID,
		Parent:  rec.ParentID,
		Name:    rec.Name,
		Type:    rec.Type,
		Size:    rec.Size,
		ModTime: rec.ModTime,
		Dirty:   rec.Dirty,
		Version: store.LocalContentVersion(rec.Generation),
		Mode:    rec.EffectiveMode(),
		Xattrs:  publicXattrs(rec.EffectiveXattrs()),
	}

	if !rec.Dirty && rec.Base != nil {
		if de, err := gokopiafp.DecodeDirEntry(rec.Base); err == nil {
			it.Size = de.FileSize
			it.ModTime = de.ModTime.ToTime()
			it.Version = de.ObjectID.String()

			// Bytes this session uploaded keep the version fileproviderd got
			// while they were dirty, so the commit doesn't look like new
			// remote content (prompts/050).
			if v, ok := rec.CommittedContentVersion(); ok {
				it.Version = v
			}
		}
	}

	if t, ok := rec.LocalModTime(); ok {
		// A date set on its own (touch -t, prompts/143).
		it.ModTime = t
	}

	if rec.PackageType != "" {
		// A package's own directory ObjectID only moves when the package
		// itself is re-committed, not when a change inside it is, so the
		// generation MarkPackage bumps is the content version instead.
		it.PackageType = rec.PackageType
		it.Version = fmt.Sprintf("pkg:%d", rec.Generation)
	}

	return it
}

// itemFromRecordLive is itemFromRecord plus UnderGit (prompts/049 tactic 2,
// live-tree case) and a committed symlink's target. Production
// dir.enumerate/item.get call sites use this instead of the bare
// itemFromRecord so Spotlight-visible live-tree items get the same
// generic-content-type treatment already applied to the historical tree.
//
// The error is a symlink target that couldn't be read from the repository
// (errSymlinkTarget): the caller fails its op as retryable (op-failed)
// rather than answer the symlink without its target, the prompts/065
// failure shape (prompts/164 decision 21, 146 D2).
func (s *Session) itemFromRecordLive(ctx context.Context, rec store.Record) (Item, error) {
	it := itemFromRecord(rec)
	it.UnderGit = s.underGitLive(rec.ParentID)

	if it.Type == string(snapshot.EntryTypeSymlink) {
		if rec.Base == nil {
			// Locally created, not yet snapshotted: the target lives on the
			// record itself (store.Record.SymlinkTarget), not in a kopia
			// DirEntry yet.
			it.SymlinkTarget = rec.SymlinkTarget
		} else if !rec.Dirty {
			target, err := s.repo.ReadSymlink(ctx, rec.Base)
			if err != nil {
				return Item{}, s.symlinkTargetErr(rec.ID, rec.Name, err)
			}

			it.SymlinkTarget = target
		}
	}

	return it, nil
}

// errSymlinkTarget marks a symlink whose target couldn't be read.
var errSymlinkTarget = errors.New("symlink target unreadable")

func (s *Session) symlinkTargetErr(id, name string, err error) error {
	log.Printf("[%s] symlink target read failed: id=%q name=%q: %v; answering op-failed", tag, id, name, err)

	return fmt.Errorf("%w: %q (%s): %v", errSymlinkTarget, name, id, err)
}

// liveItemResponse is the {"item": ...} answer for rec, or op-failed when
// its symlink target can't be read (itemFromRecordLive).
func (s *Session) liveItemResponse(ctx context.Context, rec store.Record, uploading bool) []byte {
	it, err := s.itemFromRecordLive(ctx, rec)
	if err != nil {
		return errResponse(CodeOpFailed, "%v", err)
	}

	if uploading {
		it = s.markUploading(it)
	}

	return okResponse(map[string]any{"item": it})
}

// underGitLive reports whether parentID (a live-tree directory item's ID, or
// "root") is, or descends from, a directory literally named ".git" — see
// Session.gitAncestorCache's doc comment for the memoization/staleness
// tradeoff.
func (s *Session) underGitLive(parentID string) bool {
	return s.underGitLiveDepth(parentID, 0)
}

// underGitLiveDepth is underGitLive's recursion, bounded (prompts/153):
// Store.Rename refuses cycles, but a store written before it may hold one.
func (s *Session) underGitLiveDepth(parentID string, depth int) bool {
	if parentID == "" || parentID == store.RootID || depth >= store.MaxAncestorDepth {
		return false
	}

	s.muGitCache.Lock()
	if v, ok := s.gitAncestorCache[parentID]; ok {
		s.muGitCache.Unlock()
		return v
	}
	s.muGitCache.Unlock()

	rec, ok := s.st.Get(parentID)
	if !ok {
		return false
	}

	under := rec.Name == ".git" || s.underGitLiveDepth(rec.ParentID, depth+1)

	s.muGitCache.Lock()
	if s.gitAncestorCache == nil {
		s.gitAncestorCache = map[string]bool{}
	}
	s.gitAncestorCache[parentID] = under
	s.muGitCache.Unlock()

	return under
}

// itemFromDirEntry shapes a freshly registered base child. dirEntryJSON is
// the raw encoding of de, needed alongside it to read a symlink's target
// (prompts/065) — not present in de's own metadata fields. It must give the
// same item as itemFromRecordLive on the new record, which item.get and
// later listings return (prompts/120 I1, consistency_test.go).
func (s *Session) itemFromDirEntry(ctx context.Context, id, parentID string, de *snapshot.DirEntry, dirEntryJSON []byte) (Item, error) {
	it := Item{
		ID:       id,
		Parent:   parentID,
		Name:     de.Name,
		Type:     string(de.Type),
		Size:     de.FileSize,
		ModTime:  de.ModTime.ToTime(),
		Version:  de.ObjectID.String(),
		UnderGit: s.underGitLive(parentID),
	}

	it.metadataFromDirEntry(de)

	if de.Type == snapshot.EntryTypeSymlink {
		target, err := s.repo.ReadSymlink(ctx, dirEntryJSON)
		if err != nil {
			return Item{}, s.symlinkTargetErr(id, de.Name, err)
		}

		it.SymlinkTarget = target
	}

	return it, nil
}

// ---------------------------------------------------------------- repo ops

func (m *Manager) opRepoConnect(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		ConfigPath  string `json:"configPath"`
		Password    string `json:"password"`
		StorageType string `json:"storageType"`
		StoragePath string `json:"storagePath"`
		CacheDir    string `json:"cacheDir,omitempty"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding repo.connect args: %v", err)
	}

	if a.StorageType != "filesystem" {
		// Storj and friends connect through kopia config produced elsewhere
		// (prompts/design.md P8 validates Storj end to end).
		return errResponse(CodeUnimplemented, "storageType %q (only filesystem for now)", a.StorageType)
	}

	st, err := filesystem.New(ctx, &filesystem.Options{Path: a.StoragePath}, false)
	if err != nil {
		return errResponse(CodeOpFailed, "opening storage: %v", err)
	}

	opt := &repo.ConnectOptions{}
	opt.CacheDirectory = a.CacheDir

	if err := repo.Connect(ctx, a.ConfigPath, st, a.Password, opt); err != nil {
		return errResponse(CodeOpFailed, "connecting: %v", err)
	}

	return okResponse(map[string]any{})
}

// opRepoValidate opens the repository the app just wrote a config for, warms
// the shared metadata cache by listing the source's latest snapshot, then
// closes it — validating credentials + reachability before a domain is added,
// and giving the app a progress moment (followup P4). It emits `connect.stage`
// events at each milestone so the app can show staged, indeterminate progress;
// the request is cancellable (Call wires ctx cancellation when requestId is
// set) so a wedged network connect is escapable.
func (m *Manager) opRepoValidate(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		repoSource
		Password string `json:"password"`
		Source   string `json:"source"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding repo.validate args: %v", err)
	}

	if !a.present() || a.Password == "" {
		log.Printf("[%s] repo.validate: rejected — missing configPath/config and/or password (%s source=%q)", tag, a.describe(), a.Source)
		return errResponse(CodeInvalidRequest, "repo.validate needs configPath or config, and password")
	}

	// SECURITY: a.Password and the in-memory config are intentionally absent
	// from every log line here.
	log.Printf("[%s] repo.validate: opening %s source=%q", tag, a.describe(), a.Source)
	m.emit("connect.stage", map[string]any{"stage": "opening"})

	r, err := a.open(ctx, a.Password)
	if err != nil {
		code := openErrorCode(err)
		log.Printf("[%s] repo.validate: open failed [%s]: %v", tag, code, err)
		return errResponse(code, "opening repository: %v", err)
	}
	defer r.Close(ctx) //nolint:errcheck

	log.Printf("[%s] repo.validate: repository opened, credentials accepted", tag)

	// Listing the source's latest snapshot forces the index/manifest fetch —
	// this is the actual cache-warming work (slow on Storj/S3) — and confirms
	// the source has something to mount before we add a domain for it.
	if a.Source != "" {
		m.emit("connect.stage", map[string]any{"stage": "loading-index"})

		info, lerr := r.LatestSnapshot(ctx, a.Source)
		if lerr != nil {
			// The single most common "token and path were both good but the
			// connect still failed" cause: the snapshot source (user@host:path)
			// differs from the machine that created the repo. Enumerate the
			// sources that DO exist so the log names the right one to use.
			log.Printf("[%s] repo.validate: no snapshot for source %q: %v", tag, a.Source, lerr)
			if avail := m.availableSources(ctx, r); len(avail) > 0 {
				log.Printf("[%s] repo.validate: sources present in this repository: %s", tag, strings.Join(avail, ", "))
			} else {
				log.Printf("[%s] repo.validate: this repository contains no snapshots at all", tag)
			}
			return errResponse(CodeOpFailed, "no snapshot for source %q: %v", a.Source, lerr)
		}

		log.Printf("[%s] repo.validate: source %q resolved to latest snapshot %s (%s)", tag, a.Source, info.ID, info.StartTime.Format(time.RFC3339))
	}

	log.Printf("[%s] repo.validate: ready", tag)
	m.emit("connect.stage", map[string]any{"stage": "ready"})

	return okResponse(map[string]any{"ok": true})
}

// opRepoSources lists the distinct snapshot sources present anywhere in the
// repository, each with its latest snapshot's start time — the picker's data
// source for discovering sources that don't have a domain yet (prompts/054),
// not just ones already mounted. Needs no open session: like repo.validate,
// it opens its own throwaway repo handle and closes it before returning.
func (m *Manager) opRepoSources(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		repoSource
		Password string `json:"password"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding repo.sources args: %v", err)
	}

	if !a.present() || a.Password == "" {
		return errResponse(CodeInvalidRequest, "repo.sources needs configPath or config, and password")
	}

	r, err := a.open(ctx, a.Password)
	if err != nil {
		return errResponse(openErrorCode(err), "opening repository: %v", err)
	}
	defer r.Close(ctx) //nolint:errcheck

	infos, err := r.ListSnapshotManifests(ctx, "")
	if err != nil {
		return errResponse(CodeOpFailed, "listing sources: %v", err)
	}

	type sourceOut struct {
		Source         string    `json:"source"`
		LatestSnapshot time.Time `json:"latestSnapshot"`
		// RootType is the latest snapshot's root DirEntry type ("f"/"d"/"s"),
		// decoded via gokopiafp.DecodeDirEntry — lets Swift recognize a
		// file-rooted source (prompts/061) without attempting, and failing, a
		// directory enumeration against it first.
		RootType string `json:"rootType"`
	}

	latest := map[string]gokopiafp.ManifestInfo{}
	for _, info := range infos {
		if info.StartTime.After(latest[info.Source].StartTime) {
			latest[info.Source] = info
		}
	}

	out := make([]sourceOut, 0, len(latest))
	for src, info := range latest {
		out = append(out, sourceOut{Source: src, LatestSnapshot: info.StartTime, RootType: rootTypeOf(info.RootEntry)})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })

	return okResponse(map[string]any{"sources": out})
}

// opSourceListDir lists the immediate subdirectories of path within
// source's latest snapshot — the subpath picker's (prompts/091) lazy,
// one-level-at-a-time browsing primitive, used to choose a subpath to
// mount as its own domain *before* that domain exists. Needs no open
// session: like repo.sources, it opens its own throwaway repo handle and
// closes it before returning. Directories only (the picker is choosing a
// mount root); an empty path lists the source's top-level children.
func (m *Manager) opSourceListDir(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		repoSource
		Password string `json:"password"`
		Source   string `json:"source"`
		Path     string `json:"path,omitempty"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding source.listDir args: %v", err)
	}

	if !a.present() || a.Password == "" || a.Source == "" {
		return errResponse(CodeInvalidRequest, "source.listDir needs configPath or config, password and source")
	}

	r, err := a.open(ctx, a.Password)
	if err != nil {
		return errResponse(openErrorCode(err), "opening repository: %v", err)
	}
	defer r.Close(ctx) //nolint:errcheck

	children, err := r.ListDirChildren(ctx, a.Source, a.Path)
	if err != nil {
		return errResponse(CodeOpFailed, "listing %q under %q: %v", a.Path, a.Source, err)
	}

	type dirOut struct {
		Name string `json:"name"`
	}

	out := make([]dirOut, 0, len(children))

	for _, childJSON := range children {
		de, derr := gokopiafp.DecodeDirEntry(childJSON)
		if derr != nil {
			return errResponse(CodeOpFailed, "decoding child: %v", derr)
		}

		out = append(out, dirOut{Name: de.Name})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return okResponse(map[string]any{"entries": out})
}

// availableSources returns the distinct snapshot sources (user@host:path) that
// actually exist in the repository, sorted. Used purely for diagnostics when a
// requested source has no snapshot, so the log can point at the real source
// identity (which differs between the machines that wrote and mounted the repo).
func (m *Manager) availableSources(ctx context.Context, r *gokopiafp.Repo) []string {
	infos, err := r.ListSnapshotManifests(ctx, "")
	if err != nil {
		log.Printf("[%s] repo.validate: could not enumerate available sources: %v", tag, err)
		return nil
	}

	seen := map[string]bool{}
	out := make([]string, 0, len(infos))
	for _, info := range infos {
		if !seen[info.Source] {
			seen[info.Source] = true
			out = append(out, info.Source)
		}
	}

	sort.Strings(out)

	return out
}

// ------------------------------------------------------------ snapshot ops

type manifestOut struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	StartTime time.Time `json:"startTime"`
	// RootType is this manifest's root DirEntry type ("f"/"d"/"s") — see
	// sourceOut.RootType above for why (prompts/061).
	RootType string `json:"rootType"`
}

// rootTypeOf decodes a manifest's placeholder-compatible root DirEntry JSON
// (gokopiafp.ManifestInfo.RootEntry) down to just its entry-type letter,
// tolerating a decode failure (empty string) rather than failing the whole
// listing over one bad manifest.
func rootTypeOf(rootEntry []byte) string {
	de, err := gokopiafp.DecodeDirEntry(rootEntry)
	if err != nil {
		return ""
	}

	return string(de.Type)
}

func manifestsOut(infos []gokopiafp.ManifestInfo) []manifestOut {
	out := make([]manifestOut, 0, len(infos))
	for _, m := range infos {
		out = append(out, manifestOut{ID: m.ID, Source: m.Source, StartTime: m.StartTime, RootType: rootTypeOf(m.RootEntry)})
	}

	return out
}

func (s *Session) sourceArg(args json.RawMessage) string {
	var a struct {
		Source string `json:"source"`
	}

	_ = json.Unmarshal(args, &a) //nolint:errcheck

	if a.Source != "" {
		return a.Source
	}

	return s.source
}

func (s *Session) opSnapshotList(ctx context.Context, args json.RawMessage) []byte {
	infos, err := s.repo.ListSnapshotManifests(ctx, s.sourceArg(args))
	if err != nil {
		return errResponse(CodeOpFailed, "listing snapshots: %v", err)
	}

	return okResponse(map[string]any{"manifests": manifestsOut(infos)})
}

func (s *Session) opSnapshotLatest(ctx context.Context, args json.RawMessage) []byte {
	info, err := s.repo.LatestSnapshot(ctx, s.sourceArg(args))
	if err != nil {
		return errResponse(CodeOpFailed, "latest snapshot: %v", err)
	}

	return okResponse(map[string]any{"manifest": manifestOut{
		ID: info.ID, Source: info.Source, StartTime: info.StartTime, RootType: rootTypeOf(info.RootEntry),
	}})
}

func (s *Session) opSnapshotCreate(ctx context.Context, m *Manager, args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	var a struct {
		Trigger string `json:"trigger,omitempty"`
	}

	_ = json.Unmarshal(args, &a) //nolint:errcheck

	if a.Trigger == "" {
		a.Trigger = "manual"
	}

	// Take the actor's single execution slot before touching the repo, so a
	// concurrent debounce-fire (or another manual snapshot.create call) can
	// never race this one's CreateSnapshot — prompts/047's single-writer
	// requirement.
	if err := s.deb.acquire(); err != nil {
		return errResponse(CodeOpFailed, "snapshot.create: %v", err)
	}

	// prompts/191: a manual attempt restarts the retry sequence, and ends
	// the user's stop ("Try again now"); the debouncer follows up its
	// outcome on release.
	outcome := fireOutcome{ran: true}
	defer func() { s.deb.releaseWith(outcome) }()

	s.clearStop("manual commit (" + a.Trigger + ")")

	affected := s.dirtyItemIDs()

	res, err := s.createSnapshotChecked(ctx, a.Trigger, nil)

	switch {
	case errors.Is(err, ErrCommitsBlocked) || errors.Is(err, ErrSubpathGone):
		// Their own events and flags report them (075 E2, 142); the
		// caller gets backing-gone. No retry.
		outcome = fireOutcome{ran: true, failed: true}
		s.publishUploadState()
	case err != nil:
		outcome = s.commitFailed(ctx, a.Trigger, err)
	default:
		s.commitSucceeded()
	}

	if errors.Is(err, ErrCommitsBlocked) || errors.Is(err, ErrSubpathGone) {
		return errResponse(CodeBackingGone, "creating snapshot: %v", err)
	}
	if err != nil {
		return errResponse(CodeOpFailed, "creating snapshot: %v", err)
	}

	// Re-report the now-clean items through the working-set change feed so the
	// badge clears (see workingSetChanges); Swift signals .workingSet on the
	// snapshot.completed event.
	s.markItemsChanged(affected...)

	// Through the session's emit, which adds the handle, so the KopiaWriter
	// knows the domain whose failure flag to clear (prompts/191).
	emit := m.emit
	if s.emit != nil {
		emit = s.emit
	}

	emit("snapshot.completed", map[string]any{
		"manifest":  res.Manifest.ID,
		"source":    res.Manifest.Source,
		"committed": res.Committed,
	})

	return okResponse(map[string]any{
		"manifest": manifestOut{
			ID: res.Manifest.ID, Source: res.Manifest.Source, StartTime: res.Manifest.StartTime,
			RootType: rootTypeOf(res.Manifest.RootEntry),
		},
		"counters": res.Counters,
	})
}

// opSnapshotStop is the app's "Stop trying for now?" (prompts/191): the
// running attempt, if any, ends; nothing commits on its own until a manual
// commit or the network coming back. It doesn't take the actor's slot: the
// attempt it ends holds it.
func (s *Session) opSnapshotStop() []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	s.stopUploads()

	return okResponse(map[string]any{"dirty": s.st.DirtyCount()})
}

// ---------------------------------------------------------------- item ops

type itemIDArgs struct {
	ItemID string `json:"itemID"`
}

func (s *Session) opItemGet(ctx context.Context, args json.RawMessage) []byte {
	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "item.get needs itemID")
	}

	if parentID, ok := isNeverIndexSentinelID(a.ItemID); ok {
		// A live `.git` directory's synthetic `.metadata_never_index` child
		// (prompts/053) — no store record, so intercept before the normal
		// lookup below. Only while that `.git` directory is live
		// (prompts/164 decision 20).
		if errRes := s.neverIndexSentinelParentErr(parentID); errRes != nil {
			return errRes
		}

		return okResponse(map[string]any{"item": neverIndexSentinelItemFor(parentID)})
	}

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	s.rec.Record(stats.OpEvent{Op: "item.get"})

	return s.liveItemResponse(ctx, rec, true)
}

// opContentEnsure backs content.ensure (prompts/018-prefetch-cache.md): materialize
// [offset,offset+length) of a clean item's content into the prefetch cache's
// sparse file, growing it (or creating a fresh region) if needed, and return
// the whole covering region — deliberately larger than what was asked when
// more is already resident, so the caller can report a generous NSRange and
// fileproviderd stops re-asking for bytes it already has.
//
// Only clean (non-dirty) file items go through this path: dirty content can
// change under us via UpdateContent, so it is never cached here and keeps
// using the existing delta-area read path (Manager.Read/kfp_read).
//
// destPath (optional, prompts/132): clone the cache file there before
// returning. The FileProvider callers pass a fresh scratch path and hand it
// to the completion handler. Cloning Go-side, while the entry is held, lets
// the byte cap evict the entry right after without racing the caller.
// cachePath is still returned, but with destPath it may already be gone.
//
// alignment (optional, prompts/149): fetchPartialContents' alignment. With
// it, [offset, offset+length) is fileproviderd's minimal range as given,
// and the region returned is the range to report, exactly
// (contentEnsurePartial, prompts/187). Without it (fetchContents), the
// range is used as given and the region returned whole.
func (s *Session) opContentEnsure(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		ItemID    string `json:"itemID"`
		Offset    int64  `json:"offset"`
		Length    int64  `json:"length"`
		Alignment int64  `json:"alignment,omitempty"`
		DestPath  string `json:"destPath"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "content.ensure needs itemID, offset, length")
	}

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	if rec.Type != string(snapshot.EntryTypeFile) {
		return errResponse(CodeInvalidRequest, "item %q is not a file", a.ItemID)
	}

	if rec.Dirty || rec.Base == nil {
		return errResponse(CodeUnimplemented, "content.ensure only covers clean items; read %q via kfp_read", a.ItemID)
	}

	de, err := gokopiafp.DecodeDirEntry(rec.Base)
	if err != nil {
		return errResponse(CodeOpFailed, "decoding base DirEntry for %q: %v", a.ItemID, err)
	}

	if a.Alignment < 0 {
		return errResponse(CodeInvalidRequest, "content.ensure alignment %d", a.Alignment)
	}

	if a.Alignment > 0 {
		return s.contentEnsurePartial(ctx, a.ItemID, rec.Base, de.ObjectID.String(), de.FileSize, a.Offset, a.Length, a.Alignment, a.DestPath)
	}

	var (
		path   string
		region prefetch.Region
	)

	err = s.readRetryingMissingBlob(ctx, "content.ensure", a.ItemID, func() error {
		var rerr error

		if a.DestPath == "" {
			path, region, rerr = s.prefetch.Ensure(ctx, s.repoReader(), rec.Base, a.ItemID, de.ObjectID.String(), de.FileSize, a.Offset, a.Length)
			return rerr
		}

		path = s.prefetch.PathFor(a.ItemID)
		region, rerr = s.prefetch.EnsureInto(ctx, s.repoReader(), rec.Base, a.ItemID, de.ObjectID.String(), de.FileSize, a.Offset, a.Length, a.DestPath)

		return rerr
	})
	if err != nil {
		return contentEnsureError(ctx, a.ItemID, a.DestPath, err)
	}

	// fetchContents: fileproviderd now holds the whole file, and the next
	// partial reply after an evict must cover it (prompts/187).
	if a.Offset == 0 && a.Length >= de.FileSize && a.DestPath != "" {
		s.prefetch.MarkHeld(a.ItemID, de.ObjectID.String(), de.FileSize, prefetch.Region{Start: 0, End: de.FileSize})
	}

	return okResponse(map[string]any{
		"cachePath":   path,
		"regionStart": region.Start,
		"regionEnd":   region.End,
	})
}

// contentEnsurePartial is content.ensure for fetchPartialContents
// (prompts/187): [offset, offset+length) is fileproviderd's minimal range,
// aligned outward here (alignedRequest, prompts/149). The region returned
// is the range to report, exactly: prefetch.ReplyRange picks it from what
// fileproviderd already holds, so that fileproviderd accepts it.
func (s *Session) contentEnsurePartial(ctx context.Context, itemID string, base []byte, objectID string, size, offset, length, alignment int64, destPath string) []byte {
	start, end := alignedRequest(size, offset, length, alignment)

	var (
		path   string
		region prefetch.Region
	)

	err := s.readRetryingMissingBlob(ctx, "content.ensure", itemID, func() error {
		var rerr error

		path, region, rerr = s.prefetch.EnsurePartialInto(ctx, s.repoReader(), base, itemID, objectID, size, start, end, alignment, destPath)

		return rerr
	})
	if err != nil {
		return contentEnsureError(ctx, itemID, destPath, err)
	}

	// prompts/180: the cache keeps zero runs as holes, but a partial
	// fetch must hand back real bytes for the range it reports.
	if destPath != "" {
		if err := prefetch.FillHoles(destPath, region.Start, region.End); err != nil {
			removeDest(destPath)
			return errResponse(CodeOpFailed, "content.ensure %q: %v", itemID, err)
		}
	}

	return okResponse(map[string]any{
		"cachePath":   path,
		"regionStart": region.Start,
		"regionEnd":   region.End,
	})
}

// contentEnsureError answers a failed content.ensure and removes whatever is
// at destPath: when the caller is gone (prompts/190) nobody else will. The
// cache only clones into destPath after a growth succeeds, so this is
// belt and braces.
func contentEnsureError(ctx context.Context, itemID, destPath string, err error) []byte {
	removeDest(destPath)

	if ctx.Err() != nil {
		log.Printf("[%s] content.ensure cancelled: item=%s: %v", tag, itemID, err)
		return errResponse(CodeCanceled, "content.ensure %q: %v", itemID, ctx.Err())
	}

	if errors.Is(err, errOffline) {
		return errResponse(CodeUnreachable, "content.ensure %q: %v", itemID, err)
	}

	if isContentGone(err) {
		log.Printf("[%s] content.ensure: content gone from the repository: item=%s: %v", tag, itemID, err)
		return errResponse(CodeBackingGone, "content.ensure %q: %v", itemID, err)
	}

	return errResponse(CodeOpFailed, "content.ensure %q: %v", itemID, err)
}

// opDirEnumerate returns the merged listing of a directory: store children
// (dirty/created/renamed/registered) plus base snapshot children, which are
// registered on the way out so every child leaves with a stable item ID.
func (s *Session) opDirEnumerate(ctx context.Context, args json.RawMessage) []byte {
	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "dir.enumerate needs itemID")
	}

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	// A document has no children (prompts/150, 120 B step 3). fileproviderd
	// opens enumerators on documents too: "This is also used to subscribe to
	// live updates for a single document" (NSFileProviderReplicatedExtension.h,
	// enumeratorForContainerItemIdentifier). A package is one document to it
	// (design.md §5.2), so it and anything inside it list nothing as well. The
	// header has no error for this case: noSuchItem deletes the item from
	// disk, notAuthenticated/serverUnreachable show an error and back off, and
	// any other error is retried. The old invalid-request became
	// .serverUnreachable in Swift.
	if rec.Type != string(snapshot.EntryTypeDirectory) || rec.PackageType != "" {
		return okResponse(map[string]any{"items": []Item{}})
	}

	if _, inside := s.packageRootOf(a.ItemID); inside {
		return okResponse(map[string]any{"items": []Item{}})
	}

	byName := map[string]Item{}
	known := map[string]bool{}

	// A symlink whose target can't be read fails the whole listing as
	// retryable (prompts/164 decision 21). The rest still registers, so the
	// retry lists from the store.
	var itemErr error

	keep := func(name string, it Item, err error) {
		if err != nil {
			if itemErr == nil {
				itemErr = err
			}

			return
		}

		byName[name] = it
	}

	for _, kid := range s.st.ChildrenOf(a.ItemID) {
		it, ierr := s.itemFromRecordLive(ctx, kid)
		keep(kid.Name, s.markUploading(it), ierr)
		known[kid.Name] = true
	}

	source, err := s.registerBaseChildren(ctx, rec, known, func(id string, de *snapshot.DirEntry, raw []byte) {
		// A package's mark comes back on its record (Store.Register), which
		// also carries the package's content version.
		if kid, ok := s.st.Get(id); ok && kid.PackageType != "" {
			it, ierr := s.itemFromRecordLive(ctx, kid)
			keep(de.Name, it, ierr)

			return
		}

		it, ierr := s.itemFromDirEntry(ctx, id, a.ItemID, de, raw)
		keep(de.Name, it, ierr)
	})
	if source != "" {
		s.rec.Record(stats.OpEvent{Op: "dir.enumerate", Source: source})
	}

	if errors.Is(err, errOffline) {
		return errResponse(CodeUnreachable, "listing %q: %v", a.ItemID, err)
	}

	if err != nil {
		return errResponse(CodeOpFailed, "%v", err)
	}

	if itemErr != nil {
		return errResponse(CodeOpFailed, "listing %q: %v", a.ItemID, itemErr)
	}

	// ChildrenOf can't report a store closed under it (prompts/152): an
	// empty listing then would read as "every child deleted".
	if err := s.st.Err(); err != nil {
		return errResponse(CodeOpFailed, "listing %q: %v", a.ItemID, err)
	}

	items := make([]Item, 0, len(byName))
	for _, it := range byName {
		items = append(items, it)
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })

	// Every live `.git` directory gets a synthetic `.metadata_never_index`
	// child too (prompts/053) — generalizes the `.snapshots`-only tactic
	// from 049 after live investigation found the live tree's own
	// git-annex object store, not `.snapshots`, dominates Spotlight/
	// reconciliation traffic.
	if rec.Name == ".git" {
		items = append(items, neverIndexSentinelItemFor(a.ItemID))
	}

	return okResponse(map[string]any{"items": items})
}

// registerBaseChildren gives every base-snapshot child of directory rec a
// store record unless known (by name, nil = take it from Store.ChildrenOf)
// already has it or it is tombstoned, so ChildrenOf then lists rec
// completely. onNew, if set, sees each child registered. source says where
// the listing came from for dir.enumerate's stats: "cache", "repo", or ""
// when rec has no base snapshot.
func (s *Session) registerBaseChildren(ctx context.Context, rec store.Record, known map[string]bool, onNew func(id string, de *snapshot.DirEntry, raw []byte)) (source string, err error) {
	if rec.Base == nil {
		return "", nil
	}

	baseDE, err := gokopiafp.DecodeDirEntry(rec.Base)
	if err != nil {
		return "", fmt.Errorf("decoding base directory: %w", err)
	}

	objID := baseDE.ObjectID.String()

	// prompts/005-dir-enumerate-cache.md: if this directory's base children were
	// already fully registered the last time it was listed at this exact
	// ObjectID, ChildrenOf already has everything a fresh ReadDir would
	// return — kopia is content-addressed, so an unchanged ObjectID
	// guarantees an unchanged child list. Skipping the repo round trip is
	// what makes a reconciliation replay of an already-known tree cheap
	// instead of re-paying one live kopia read per directory.
	if objID != "" && rec.EnumeratedObjectID == objID {
		return "cache", nil
	}

	// prompts/191: no network, so fail now rather than after kopia's
	// timeouts. What the store already lists was served above.
	if s.offline() {
		return "offline", errOffline
	}

	children, err := s.repo.ReadDir(ctx, rec.Base)
	if err != nil {
		return "repo", fmt.Errorf("reading base directory: %w", err)
	}

	if known == nil {
		known = map[string]bool{}
		for _, kid := range s.st.ChildrenOf(rec.ID) {
			known[kid.Name] = true
		}
	}

	tombstoned := s.st.TombstonesUnder(rec.ID)

	for _, childJSON := range children {
		de, err := gokopiafp.DecodeDirEntry(childJSON)
		if err != nil {
			return "repo", fmt.Errorf("decoding base child: %w", err)
		}

		if known[de.Name] || tombstoned[de.Name] {
			continue
		}

		id, err := s.st.Register(rec.ID, childJSON)
		if err != nil {
			return "repo", fmt.Errorf("registering %q: %w", de.Name, err)
		}

		if onNew != nil {
			onNew(id, de, childJSON)
		}
	}

	if err := s.st.MarkEnumerated(rec.ID, objID); err != nil {
		return "repo", fmt.Errorf("marking %q enumerated: %w", rec.ID, err)
	}

	return "repo", nil
}

// opHierarchyEvictable backs prompts/076's bulk-eviction custom action
// (org.liqui.kopiabrowser.action.EvictHierarchy): recursively walks every
// already-registered descendant of itemID via repeated Store.ChildrenOf —
// cheap and entirely in-process, no FFI/JSON round trip per directory
// level the way re-issuing dir.enumerate per directory would cost — and
// returns a flat list of evictable file candidates for the whole subtree
// in one call.
//
// Unregistered descendants (never enumerated) are skipped entirely, not
// force-enumerated: an item fileproviderd has never heard of can't
// possibly have downloaded content, and ChildrenOf only sees registered
// records anyway. Directories and symlinks are walked (directories, to
// recurse into) but never appear in either result list — only plain files
// and packages declare NSFileProviderContentPolicy.downloadLazily
// (Item.contentPolicy), so only they're individually evictable.
//
// Dirty files are pre-filtered into skippedDirty rather than candidates —
// matching EvictionSafetyTests.swift's isUploaded=false eviction-exclusion
// invariant — so the Swift caller never wastes an evictItem XPC round trip
// on an item the OS would refuse anyway. This is belt-and-suspenders, not
// a replacement for that OS-level check: a bug here would still leave the
// OS's own refusal as the last line of defense against evicting
// un-snapshotted content.
//
// Packages (prompts/115). fileproviderd knows a package (a directory with
// Record.PackageType set, prompts/074) as ONE evictable item and never sees
// what is inside it. So a package root is itself a candidate, or goes in
// skippedDirty if anything under it is dirty, and the walk never descends
// into it: evictItem on a file inside a package succeeds and does nothing.
// Invoked on an item inside a package, the action applies to the package.
func (s *Session) opHierarchyEvictable(args json.RawMessage) []byte {
	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "hierarchy.evictable needs itemID")
	}

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	if pkgID, inside := s.packageRootOf(a.ItemID); inside {
		if rec, errRes = s.lookupLive(pkgID); errRes != nil {
			return errRes
		}
	}

	candidates := []string{}
	skippedDirty := []string{}

	// classify sorts one record into a bucket and reports whether the walk
	// should descend into it.
	classify := func(rec store.Record) (descend bool) {
		var dirty bool

		switch {
		case rec.Type == string(snapshot.EntryTypeDirectory) && rec.PackageType != "":
			dirty = s.st.SubtreeDirty(rec.ID)
		case rec.Type == string(snapshot.EntryTypeDirectory):
			return true
		case rec.Type == string(snapshot.EntryTypeFile):
			dirty = rec.Dirty
		default:
			return false
		}

		if dirty {
			skippedDirty = append(skippedDirty, rec.ID)
		} else {
			candidates = append(candidates, rec.ID)
		}

		return false
	}

	// An ordinary directory itself has no content to evict (Item.contentPolicy
	// keeps .inherited for it) — walk its descendants only, using an explicit
	// worklist rather than recursion so this doesn't depend on real directory
	// trees staying shallow. A file, symlink or package target has no
	// descendants to walk: classify the target itself, matching the custom
	// action's TRUEPREDICATE activation rule degenerating to "evict this one
	// item".
	if classify(rec) {
		work := []string{rec.ID}

		for len(work) > 0 {
			id := work[len(work)-1]
			work = work[:len(work)-1]

			for _, kid := range s.st.ChildrenOf(id) {
				if classify(kid) {
					work = append(work, kid.ID)
				}
			}
		}
	}

	return okResponse(map[string]any{
		"candidates":   candidates,
		"skippedDirty": skippedDirty,
	})
}

// opPrefetchEvict backs prompts/076's EvictHierarchy custom action's
// second half: after the OS confirms a batch of items are evicted
// (evictItem's completion handler reporting success), Extension.swift
// calls this once per root to also drop those items from gokopiafp's own
// prefetch cache (gokopiafp/prefetch, prompts/018) — a separate, and
// often much larger, on-disk cache that evictItem has no knowledge of and
// never frees on its own. Found live 2026-09-14: a bulk eviction barely
// reduced disk usage because nothing had ever wired eviction through to
// this cache before. Idempotent/order-independent — Cache.Evict is a
// no-op for an itemID with no resident entry, which is the common case
// (most candidates in a large sweep were never range-read at all).
func (s *Session) opPrefetchEvict(args json.RawMessage) []byte {
	var a struct {
		ItemIDs []string `json:"itemIDs"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "prefetch.evict needs itemIDs")
	}

	for _, id := range a.ItemIDs {
		s.prefetch.Evict(id)
	}

	return okResponse(map[string]any{})
}

func (s *Session) opRepoPoll(ctx context.Context) []byte {
	res, err := s.poll(ctx)
	if err != nil {
		return errResponse(CodeOpFailed, "polling: %v", err)
	}

	return okResponse(res)
}

// writeOutcome classifies a write op's actual result for
// stats.OpEvent.Outcome (backlogserver's write-volume chart, 2026-09-14
// update): "new" when the store's state genuinely changed, "duplicate" when
// the store already reflected what was asked for (an AlreadyExists
// collision — the dominant failure mode fileproviderd produces while
// re-proposing already-materialized items during a reconciliation replay,
// prompts/088), "error" for anything else. nil err means the caller should
// treat this as "new" directly rather than call writeOutcome (kept a
// function rather than inlined so all three write ops classify identically).
func writeOutcome(err error) string {
	switch {
	case errors.Is(err, store.ErrAlreadyExists):
		return "duplicate"
	default:
		return "error"
	}
}

func (s *Session) opItemCreate(ctx context.Context, args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	var a struct {
		ParentID      string    `json:"parentID"`
		Name          string    `json:"name"`
		Type          string    `json:"type"` // "f", "d", or "s"
		ContentPath   string    `json:"contentPath,omitempty"`
		Mode          uint32    `json:"mode,omitempty"`
		ModTime       time.Time `json:"modTime,omitempty"`
		SymlinkTarget string    `json:"symlinkTarget,omitempty"`
		// PackageType, with a directory ContentPath, creates a package
		// (session/package.go).
		PackageType string `json:"packageType,omitempty"`
		// Xattrs are the new item's extended attributes (prompts/112).
		Xattrs map[string][]byte `json:"xattrs,omitempty"`
		// UserMode is the owner's rwx bits (0o700), all FileProvider can
		// express (fileSystemFlags). Used when Mode is absent: the group and
		// other bits follow the usual 022 umask (prompts/111).
		UserMode *uint32 `json:"userMode,omitempty"`
		// MayAlreadyExist is createItem's .mayAlreadyExist option: a reimport
		// of an item fileproviderd found on disk that may be one we already
		// have (164 decision 6). Size is the template's documentSize, used to
		// match a file sent without contents (dataless on disk).
		MayAlreadyExist bool   `json:"mayAlreadyExist,omitempty"`
		Size            *int64 `json:"size,omitempty"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.ParentID == "" || a.Name == "" {
		return errResponse(CodeInvalidRequest, "item.create needs parentID, name, type")
	}

	// Recorded via defer so every return path below (including the
	// switch's own early returns) is counted exactly once, with whatever
	// outcome was known at the time it returned — unlike the read ops
	// (item.get/dir.enumerate), a failed write is itself meaningful
	// call-volume: a sustained AlreadyExists storm during a reconciliation
	// replay (prompts/088) is exactly the kind of write pressure the
	// backlogserver dashboard's call-volume chart exists to surface.
	// Defaults to "error"; the success path below overwrites it to "new",
	// and a store-call failure overwrites it via writeOutcome.
	outcome := "error"
	defer func() { s.rec.Record(stats.OpEvent{Op: "item.create", Outcome: outcome}) }()

	if a.MayAlreadyExist {
		if rec, ok := s.reimportMatch(ctx, a.ParentID, a.Name, a.Type, a.ContentPath, a.SymlinkTarget, a.Size, a.ModTime); ok {
			// createItem: "The best user experience is to match the requested
			// item to one on the server". Answering the existing record (its
			// ID and version) makes fileproviderd adopt it: no upload, no
			// duplicate. Nothing is stored. A directory's children are then
			// reimported one by one.
			log.Printf("[%s] item.create reimport matched: parent=%q name=%q type=%q id=%q", tag, a.ParentID, a.Name, a.Type, rec.ID)

			it, err := s.itemFromRecordLive(ctx, rec)
			if err != nil {
				// An unreadable symlink target (decision 21): retryable.
				return errResponse(CodeOpFailed, "%v", err)
			}

			outcome = "duplicate"

			return okResponse(map[string]any{"item": it, "reimport": "matched"})
		}

		if a.Type == string(snapshot.EntryTypeFile) && a.ContentPath == "" {
			// createItem: "In case the NSFileProviderCreateItemMayAlreadyExist
			// option is passed, the content may be nil if the item is found by
			// the system without any associated content. In that case, you
			// should return a nil item if you are not able to match the
			// created item with an existing item from the provider." Opening
			// "" answered op-failed (.serverUnreachable): retried forever
			// (prompts/154).
			log.Printf("[%s] item.create reimport without contents unmatched: parent=%q name=%q; answering no item", tag, a.ParentID, a.Name)

			outcome = "duplicate"

			return okResponse(map[string]any{"item": nil, "reimport": "none"})
		}

		log.Printf("[%s] item.create reimport unmatched: parent=%q name=%q type=%q; creating", tag, a.ParentID, a.Name, a.Type)
	}

	if a.ModTime.IsZero() {
		a.ModTime = time.Now()
	}

	if a.Mode == 0 && a.UserMode != nil {
		a.Mode = modeForUserBits(*a.UserMode)
	}

	switch a.Type {
	case string(snapshot.EntryTypeDirectory), string(snapshot.EntryTypeFile):
	case string(snapshot.EntryTypeSymlink):
		if a.SymlinkTarget == "" {
			return errResponse(CodeInvalidRequest, "item.create type %q needs symlinkTarget", a.Type)
		}
	default:
		return errResponse(CodeInvalidRequest, "item.create type must be %q, %q, or %q",
			snapshot.EntryTypeFile, snapshot.EntryTypeDirectory, snapshot.EntryTypeSymlink)
	}

	var (
		id  string
		err error
	)

	if a.Type == string(snapshot.EntryTypeDirectory) && a.ContentPath != "" {
		// A directory with contents is a package: fileproviderd hands over
		// a whole bundle at once (prompts/074, 2026-10-14).
		id, err = s.createPackage(a.ParentID, a.Name, a.PackageType, a.ContentPath, os.FileMode(a.Mode), a.ModTime)
	} else {
		id, err = s.createEntry(a.ParentID, a.Name, a.Type, a.ContentPath, a.SymlinkTarget, os.FileMode(a.Mode), a.ModTime)
	}

	if err != nil {
		log.Printf("[%s] item.create failed: parent=%q name=%q type=%q: %v", tag, a.ParentID, a.Name, a.Type, err)

		outcome = writeOutcome(err)

		if errors.Is(err, store.ErrAlreadyExists) {
			return errResponse(CodeAlreadyExists, "creating item: %v", err)
		}

		if errors.Is(err, store.ErrParentNotFound) {
			// Permanent, not transient: a parentID that doesn't resolve (e.g. a
			// stale .snapshots-rooted ID passed as a create target — that tree is
			// read-only and outside the store entirely) will never start
			// resolving by retrying. Reported as op-failed/.serverUnreachable
			// this drove an unthrottled retry loop live (2026-08-16), suspected
			// of contributing to a reconciliation storm — the same shape as the
			// 2026-08-11 "pi-game-boy" incident (runbook.md §2).
			return errResponse(CodeNotFound, "creating item: %v", err)
		}

		if errors.Is(err, syscall.EISDIR) {
			// Permanent, same shape as ErrParentNotFound above: seen live
			// (2026-08-17) retrying every ~20-30s for 13+ minutes straight,
			// never succeeding, for names the user reports only ever deleting.
			// fileproviderd's own wharf/propagate staging handed us a
			// content path that resolves (through a symlink, for a
			// git-annex-backed source) to a directory rather than file
			// content — a structural mismatch in the path the OS gave us,
			// not something our own retry will change. Reporting this as
			// op-failed/.serverUnreachable fed the same unthrottled-retry
			// storm shape as the ErrParentNotFound case.
			return errResponse(CodeNotFound, "creating item: %v", err)
		}

		return errResponse(CodeOpFailed, "creating item: %v", err)
	}

	if pub := publicXattrs(a.Xattrs); len(pub) > 0 {
		// Merge over what the create stored: for a package, the bundle
		// root's own xattrs and store.PackageTypeXattr (package.go).
		x := map[string][]byte{}
		if rec, ok := s.st.Get(id); ok {
			for name, v := range rec.EffectiveXattrs() {
				x[name] = v
			}
		}

		for name, v := range pub {
			x[name] = v
		}

		if _, merr := s.st.SetMetadata(id, x, true, 0); merr != nil {
			// The item exists; only its xattrs are missing, and fileproviderd
			// resends them with the next modify. Don't fail the create.
			log.Printf("[%s] item.create xattrs failed: id=%q: %v", tag, id, merr)
		}
	}

	log.Printf("[%s] item.create: id=%q parent=%q name=%q type=%q xattrs=%d", tag, id, a.ParentID, a.Name, a.Type, len(a.Xattrs))

	if a.ContentPath != "" {
		s.noteWrite(id) // a file or package with contents (hold.go)
	}

	outcome = "new"

	s.deb.schedule()

	rec, _ := s.st.Get(id)

	if a.MayAlreadyExist {
		// A Release build discards this log, so the answer says it for Swift
		// to log (prompts/154).
		it, err := s.itemFromRecordLive(ctx, rec)
		if err != nil {
			return errResponse(CodeOpFailed, "%v", err)
		}

		return okResponse(map[string]any{"item": it, "reimport": "created"})
	}

	return s.liveItemResponse(ctx, rec, false)
}

// reimportMatch finds the record a reimported item (.mayAlreadyExist)
// already is, cheapest checks first, as the option's header asks (164
// decision 6): the same parent, name and type; then, for a file, the same
// size and mtime (to the second) as a clean record. A directory matches on
// name and type alone. size is the template's (for a file sent without
// contents); with contents the content file's size counts. A symlink
// matches a clean record with the same target (prompts/154 live check: one
// that never matched was answered already-exists on every retry). Packages
// never match: no content hashing, and nothing cheap tells their contents
// apart. A record the parent's listing never registered isn't
// found either: fileproviderd only holds items we listed.
func (s *Session) reimportMatch(ctx context.Context, parentID, name, typ, contentPath, symlinkTarget string, size *int64, modTime time.Time) (store.Record, bool) {
	id, ok := s.st.ChildID(parentID, name)
	if !ok {
		return store.Record{}, false
	}

	rec, ok := s.st.Get(id)
	if !ok || rec.Tombstone || rec.Type != typ || rec.PackageType != "" {
		return store.Record{}, false
	}

	switch typ {
	case string(snapshot.EntryTypeDirectory):
		if contentPath != "" {
			return store.Record{}, false // a package
		}

		return rec, true

	case string(snapshot.EntryTypeFile):
		if rec.Modified() || modTime.IsZero() {
			return store.Record{}, false
		}

		var want int64

		switch {
		case contentPath != "":
			fi, err := os.Stat(contentPath)
			if err != nil || !fi.Mode().IsRegular() {
				return store.Record{}, false
			}

			want = fi.Size()
		case size != nil:
			want = *size
		default:
			return store.Record{}, false
		}

		// "The same mtime to the second" (164 decision 6): less than a
		// second apart. Truncating each side to its own second missed
		// 12:00:00.966 against 12:00:01.216.
		it := itemFromRecord(rec)

		apart := it.ModTime.Sub(modTime)
		if apart < 0 {
			apart = -apart
		}

		if it.Size != want || apart >= time.Second {
			return store.Record{}, false
		}

		return rec, true

	case string(snapshot.EntryTypeSymlink):
		if rec.Modified() || symlinkTarget == "" {
			return store.Record{}, false
		}

		// A target that can't be read doesn't match; the create then
		// collides and fileproviderd retries it later.
		it, err := s.itemFromRecordLive(ctx, rec)
		if err != nil || it.SymlinkTarget != symlinkTarget {
			return store.Record{}, false
		}

		return rec, true
	}

	return store.Record{}, false
}

// createEntry adds one file, directory or symlink named name under
// parentID: the store side of item.create, shared with a package import
// (package.go). A zero mode takes the type's default; contentPath is the
// local file holding a file's bytes.
func (s *Session) createEntry(parentID, name, typ, contentPath, symlinkTarget string, mode os.FileMode, modTime time.Time) (string, error) {
	switch typ {
	case string(snapshot.EntryTypeDirectory):
		if mode == 0 {
			mode = 0o755
		}

		return s.st.CreateDir(parentID, name, mode, modTime)

	case string(snapshot.EntryTypeFile):
		if mode == 0 {
			mode = 0o644
		}

		f, err := os.Open(contentPath)
		if err != nil {
			return "", fmt.Errorf("opening content %q: %w", contentPath, err)
		}
		defer f.Close() //nolint:errcheck

		return s.st.CreateFile(parentID, name, f, mode, modTime)

	case string(snapshot.EntryTypeSymlink):
		return s.st.CreateSymlink(parentID, name, symlinkTarget, modTime)
	}

	return "", fmt.Errorf("unknown entry type %q", typ)
}

func (s *Session) opItemModify(ctx context.Context, args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	var a struct {
		ItemID      string    `json:"itemID"`
		ContentPath string    `json:"contentPath,omitempty"`
		NewName     string    `json:"newName,omitempty"`
		NewParentID string    `json:"newParentID,omitempty"`
		ModTime     time.Time `json:"modTime,omitempty"`
		PackageType string    `json:"packageType,omitempty"`
		// Xattrs, when present (even empty), replaces the item's whole set of
		// extended attributes; Mode, when non-zero, its permission bits
		// (prompts/112). Absent means unchanged.
		Xattrs *map[string][]byte `json:"xattrs,omitempty"`
		Mode   uint32             `json:"mode,omitempty"`
		// UserMode, when present, replaces only the owner's rwx bits and
		// keeps the stored group/other bits: FileProvider's fileSystemFlags
		// carry nothing else (prompts/111).
		UserMode *uint32 `json:"userMode,omitempty"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "item.modify needs itemID")
	}

	// See opItemCreate's identical note (defer + writeOutcome): recorded
	// exactly once per dispatch attempt regardless of which path below
	// returns, with the outcome known at that point.
	outcome := "error"
	defer func() { s.rec.Record(stats.OpEvent{Op: "item.modify", Outcome: outcome}) }()

	if parentID, ok := isNeverIndexSentinelID(a.ItemID); ok {
		// See opItemGet's identical check (prompts/053/085): a live `.git`
		// directory's synthetic `.metadata_never_index` child has no store
		// record and nothing real to persist — a benign no-op success,
		// echoing the same synthesized item back, rather than a spurious
		// not-found error every time something (Spotlight metadata sync,
		// most likely) touches its attributes. Not a genuine write, and not
		// an AlreadyExists collision either, but "the store already
		// reflects what was asked for" is exactly "duplicate"'s meaning.
		// A sentinel whose `.git` is gone is not-found, as in item.get.
		if errRes := s.neverIndexSentinelParentErr(parentID); errRes != nil {
			return errRes
		}

		outcome = "duplicate"
		return okResponse(map[string]any{"item": neverIndexSentinelItemFor(parentID)})
	}

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	if a.NewName != "" || a.NewParentID != "" {
		newParent := a.NewParentID
		if newParent == "" {
			newParent = rec.ParentID
		}

		newName := a.NewName
		if newName == "" {
			newName = rec.Name
		}

		oldParent, oldName := rec.ParentID, rec.Name

		log.Printf("[%s] item.modify rename: id=%q type=%q from=(%q,%q) to=(%q,%q) enumeratedAt=%q",
			tag, a.ItemID, rec.Type, oldParent, oldName, newParent, newName, rec.EnumeratedObjectID)

		// A name still held by another item is resolved, not refused: that
		// item is parked under a hidden temporary name until its own rename
		// arrives (store.RenameParking; prompts/158, decision 23).
		parkedID, err := s.st.RenameParking(a.ItemID, newParent, newName)
		if err != nil {
			log.Printf("[%s] item.modify rename failed: id=%q from=(%q,%q) to=(%q,%q): %v",
				tag, a.ItemID, oldParent, oldName, newParent, newName, err)

			outcome = writeOutcome(err)

			if errors.Is(err, store.ErrAlreadyExists) {
				return errResponse(CodeAlreadyExists, "renaming: %v", err)
			}

			if errors.Is(err, store.ErrParentNotFound) {
				// See opItemCreate's identical check: permanent, not transient.
				return errResponse(CodeNotFound, "renaming: %v", err)
			}

			if errors.Is(err, store.ErrInvalidMove) {
				// A cycle, or a file or deleted directory as the new parent
				// (prompts/153): never succeeds, so permanent.
				return errResponse(CodeRefused, "renaming: %v", err)
			}

			return errResponse(CodeOpFailed, "renaming: %v", err)
		}

		if parkedID != "" {
			parked, _ := s.st.Get(parkedID)
			log.Printf("[%s] item.modify rename: parked id=%q from=(%q,%q) as %q until its own rename arrives",
				tag, parkedID, newParent, newName, parked.Name)
		}

		tombstoned := s.st.TombstonesUnder(oldParent)[oldName]
		log.Printf("[%s] item.modify rename ok: id=%q now=(%q,%q) tombstonedOldPlacement=%v",
			tag, a.ItemID, newParent, newName, tombstoned)
	}

	if a.ContentPath != "" && rec.Type == string(snapshot.EntryTypeDirectory) && isDirPath(a.ContentPath) {
		// New contents for a package (session/package.go).
		if a.ModTime.IsZero() {
			a.ModTime = time.Now()
		}

		if err := s.replacePackageContents(ctx, a.ItemID, a.PackageType, a.ContentPath, a.ModTime); err != nil {
			log.Printf("[%s] item.modify package failed: id=%q path=%q: %v", tag, a.ItemID, a.ContentPath, err)
			return errResponse(CodeOpFailed, "replacing package contents: %v", err)
		}

		log.Printf("[%s] item.modify package ok: id=%q", tag, a.ItemID)
		s.noteWrite(a.ItemID)
	} else if a.ContentPath != "" {
		if a.ModTime.IsZero() {
			a.ModTime = time.Now()
		}

		f, err := os.Open(a.ContentPath)
		if err != nil {
			return errResponse(CodeOpFailed, "opening content %q: %v", a.ContentPath, err)
		}

		uerr := s.st.UpdateContent(a.ItemID, f, a.ModTime)

		f.Close() //nolint:errcheck

		if uerr != nil {
			log.Printf("[%s] item.modify content failed: id=%q path=%q: %v", tag, a.ItemID, a.ContentPath, uerr)

			outcome = writeOutcome(uerr)

			if errors.Is(uerr, syscall.EISDIR) {
				// See the matching opItemCreate check above: a content path
				// that resolves to a directory is a permanent, structural
				// mismatch, not a transient failure — don't feed a retry storm.
				return errResponse(CodeNotFound, "updating content: %v", uerr)
			}

			return errResponse(CodeOpFailed, "updating content: %v", uerr)
		}

		log.Printf("[%s] item.modify content ok: id=%q", tag, a.ItemID)
		s.noteWrite(a.ItemID)
	} else if !a.ModTime.IsZero() && rec.Type == string(snapshot.EntryTypeDirectory) && rec.PackageType == "" {
		// A folder's date alone is not a change (prompts/126 decision 4):
		// a folder's mtime doesn't matter, and storing it made a commit
		// that, from a stale base, rolled another client's snapshot back
		// (2026-12-06). Answered with the folder's date as it is;
		// fileproviderd writes that back to disk.
		log.Printf("[%s] item.modify modTime ignored for folder: id=%q modTime=%s", tag, a.ItemID, a.ModTime.UTC().Format(time.RFC3339Nano))
	} else if !a.ModTime.IsZero() {
		// A date alone (`touch -t`: .contentModificationDate without
		// .contents, fields=192) is stored on its own; answered as stored
		// before, fileproviderd wrote the old date back to disk (prompts/143,
		// 164 decision 5).
		changed, terr := s.st.SetModTime(a.ItemID, a.ModTime)
		if terr != nil {
			log.Printf("[%s] item.modify modTime failed: id=%q: %v", tag, a.ItemID, terr)

			outcome = writeOutcome(terr)

			return errResponse(CodeOpFailed, "updating modification time: %v", terr)
		}

		log.Printf("[%s] item.modify modTime ok: id=%q modTime=%s changed=%v", tag, a.ItemID, a.ModTime.UTC().Format(time.RFC3339Nano), changed)
	}

	if a.Mode == 0 && a.UserMode != nil {
		a.Mode = narrowedMode(*a.UserMode)
	}

	if a.Xattrs != nil || a.Mode != 0 {
		var xattrs map[string][]byte
		if a.Xattrs != nil {
			xattrs = withPrivateXattrs(*a.Xattrs, a.ItemID, s.st)
		}

		changed, merr := s.st.SetMetadata(a.ItemID, xattrs, a.Xattrs != nil, a.Mode)
		if merr != nil {
			log.Printf("[%s] item.modify metadata failed: id=%q: %v", tag, a.ItemID, merr)

			outcome = writeOutcome(merr)

			return errResponse(CodeOpFailed, "updating metadata: %v", merr)
		}

		log.Printf("[%s] item.modify metadata ok: id=%q xattrs=%v mode=%#o changed=%v",
			tag, a.ItemID, xattrNames(xattrs), a.Mode, changed)
	}

	outcome = "new"

	s.deb.schedule()

	rec, _ = s.st.Get(a.ItemID)

	return s.liveItemResponse(ctx, rec, false)
}

// modeForUserBits is the mode of a new item whose owner bits are user (from
// FileProvider's fileSystemFlags): group and other get what the owner has,
// minus write, as under the usual 022 umask, so rw- gives 0644 and rwx 0755.
func modeForUserBits(user uint32) uint32 {
	user &= 0o700
	r, x := user&0o400 != 0, user&0o100 != 0

	mode := user
	if r {
		mode |= 0o044
	}

	if x {
		mode |= 0o011
	}

	return mode
}

// narrowedMode is the mode to store for a chmod (prompts/117). fileproviderd
// reports only the owner's bits, so group, other and the special bits are
// zeroed, whatever they were: `chmod 755` stores 0700 and `chmod 644` stores
// 0600. This never leaves a file more open than the user asked for. A chmod
// to no owner bits at all is 0, which means "unchanged", so can't be stored.
func narrowedMode(user uint32) uint32 {
	return user & 0o700
}

// xattrNames lists the names in x, sorted, for logging (values may be large
// or binary).
func xattrNames(x map[string][]byte) []string {
	names := make([]string, 0, len(x))
	for k := range x {
		names = append(names, k)
	}

	sort.Strings(names)

	return names
}

// staleDeleteBase reports whether a delete of rec at baseVersion must be
// rejected as out of date (164 decision 8): rec is a plain file, not edited
// locally, whose content version is no longer the one fileproviderd deletes,
// which only a rebase onto another client's snapshot changes. A locally
// edited file is not checked (fileproviderd made that edit; modify keeps
// last-writer-wins, design Q8), nor are directories and packages. An empty
// baseVersion is unknown and passes.
func staleDeleteBase(rec store.Record, baseVersion string) bool {
	if baseVersion == "" || rec.Tombstone || rec.Dirty || rec.Base == nil ||
		rec.Type != string(snapshot.EntryTypeFile) || rec.PackageType != "" {
		return false
	}

	return itemFromRecord(rec).Version != baseVersion
}

func (s *Session) opItemDelete(args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	var a struct {
		ItemID    string `json:"itemID"`
		Recursive bool   `json:"recursive,omitempty"`
		// BaseVersion is the content version fileproviderd last knew for the
		// item (deleteItem's baseVersion.contentVersion). Empty: unknown, so
		// not checked.
		BaseVersion string `json:"baseVersion,omitempty"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "item.delete needs itemID")
	}

	// See opItemCreate's identical note (defer + writeOutcome).
	outcome := "error"
	defer func() { s.rec.Record(stats.OpEvent{Op: "item.delete", Outcome: outcome}) }()

	if _, ok := isNeverIndexSentinelID(a.ItemID); ok {
		// See opItemGet/opItemModify's identical check (prompts/053/085): the
		// sentinel has no store record. Store.Delete would now answer
		// ErrUnknownItem, also a success below (prompts/148), but this check
		// keeps the sentinel from ever reaching the store. Nothing to actually
		// delete — it's synthesized fresh on every item.get/dir.enumerate —
		// so report success. Not a genuine write; "duplicate" per
		// opItemModify's identical sentinel case.
		outcome = "duplicate"
		return okResponse(map[string]any{})
	}

	rec, known := s.st.Get(a.ItemID)

	// fileproviderd deletes a package as a single item, without asking for
	// a recursive delete of children it never knew about.
	if known && rec.PackageType != "" {
		a.Recursive = true
	}

	if known && staleDeleteBase(rec, a.BaseVersion) {
		// deleteItem, "Error cases": fail "because the baseVersion is out of
		// date [...] with the NSFileProviderErrorDeletionRejected error code
		// which will cause the system to re-create the deleted item on disk
		// based on the latest metadata available from the extension". A
		// rebase brought another client's edit after the version
		// fileproviderd deletes; deleting would drop that edit from the
		// latest snapshot unseen (164 decision 8). refused →
		// .deletionRejected with the item.
		current := itemFromRecord(rec).Version
		log.Printf("[%s] item.delete refused: id=%q name=%q baseVersion=%q is out of date (current %q)",
			tag, a.ItemID, rec.Name, a.BaseVersion, current)

		return errResponse(CodeRefused, "deleting %q: baseVersion %q is out of date (current %q)", rec.Name, a.BaseVersion, current)
	}

	purged, err := s.st.DeletePurged(a.ItemID, a.Recursive)
	if err != nil {
		if errors.Is(err, store.ErrUnknownItem) {
			// NSFileProviderReplicatedExtension.h, deleteItem: "If the
			// deletion targets an item that is unknown from the extension
			// because that item may have already been deleted remotely, then
			// the extension should report a success." As op-failed this was
			// .serverUnreachable in Swift: retried forever, the 2026-08-11
			// storm shape (prompts/148, 121 item 1). "duplicate": the store
			// already reflects what was asked, like the sentinel case above.
			log.Printf("[%s] item.delete: id=%q already gone; reporting success", tag, a.ItemID)

			outcome = "duplicate"

			return okResponse(map[string]any{})
		}

		log.Printf("[%s] item.delete failed: id=%q recursive=%v: %v", tag, a.ItemID, a.Recursive, err)

		if errors.Is(err, store.ErrHasChildren) {
			return errResponse(CodeNotEmpty, "deleting: %v", err)
		}

		if errors.Is(err, store.ErrDeleteRoot) {
			// Never succeeds (prompts/153): .deletionRejected in Swift.
			return errResponse(CodeRefused, "deleting: %v", err)
		}

		return errResponse(CodeOpFailed, "deleting: %v", err)
	}

	// deleteItem: "If the deletion is recursive the provider should take
	// care of reporting the deletion of all the deleted items through the
	// working set." The purged descendants (none inside a package) go out as
	// didDeleteItems on the next feed (prompts/148, 121 item 10).
	s.markItemsRemoved(purged...)

	log.Printf("[%s] item.delete ok: id=%q recursive=%v purged=%d", tag, a.ItemID, a.Recursive, len(purged))

	outcome = "new"

	s.deb.schedule()

	return okResponse(map[string]any{})
}
