package session

// Historical snapshot browsing (prompts/design.md Q3): a virtual, strictly read-only
// `.snapshots/<RFC3339-timestamp>/` tree under the domain root. Item IDs are
// *derived* from (manifestID, path) and fully reversible, so they are stable
// forever and need no store row — a historical item can be resolved cold
// (after a restart) from its ID alone. This subtree lives entirely outside
// the delta store, so it can never leak into a snapshot upload.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

const (
	// SnapshotsID is the fixed item ID of the virtual `.snapshots` container.
	SnapshotsID = ".snapshots"
	// SnapshotsName is its filename under the domain root.
	SnapshotsName = ".snapshots"

	snapPrefix = "snap:"

	// neverIndexSentinelName/neverIndexSuffix: a synthetic, always-present,
	// zero-byte `.metadata_never_index` file — the classic macOS convention
	// for asking Spotlight's indexer to skip a directory's contents.
	// Originally scoped to `.snapshots` alone
	// (prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md);
	// generalized (prompts/053) to any directory literally named `.git`,
	// live or historical, after live investigation (2026-08-17) found the
	// dominant Spotlight/reconciliation traffic came from git-annex's
	// hashed object store under `.git/annex/objects/` in the *live* tree,
	// not `.snapshots` — which the original tactic never covered.
	// Experimental: this convention is reported unreliable on recent macOS
	// (see 049's own Context/Task) — deploying it is to check live whether
	// it does anything, not an assumption that it works.
	neverIndexSentinelName = ".metadata_never_index"
	neverIndexSuffix       = "/" + neverIndexSentinelName

	// neverIndexSentinelID is the `.snapshots`-rooted sentinel's ID, kept as
	// a named constant since `.snapshots` itself (unlike a `.git` dir) has no
	// single natural parent-ID variable in scope at every call site.
	neverIndexSentinelID = SnapshotsID + neverIndexSuffix
)

// encodeHistID builds the reversible ID for (manifestID, slash-path).
// An empty path denotes the snapshot root (its `<timestamp>` folder).
func encodeHistID(manifestID, path string) string {
	return snapPrefix + manifestID + ":" + base64.RawURLEncoding.EncodeToString([]byte(path))
}

func decodeHistID(id string) (manifestID, path string, ok bool) {
	if !strings.HasPrefix(id, snapPrefix) {
		return "", "", false
	}

	rest := id[len(snapPrefix):]

	i := strings.IndexByte(rest, ':')
	if i < 0 {
		return "", "", false
	}

	p, err := base64.RawURLEncoding.DecodeString(rest[i+1:])
	if err != nil {
		return "", "", false
	}

	return rest[:i], string(p), true
}

func isHistoricalID(id string) bool {
	if parentID, ok := isNeverIndexSentinelID(id); ok {
		id = parentID
	}

	return id == SnapshotsID || strings.HasPrefix(id, snapPrefix)
}

// histCache memoizes manifest root DirEntries and timestamp folder names for a
// session, so deep walks don't reload the same manifest repeatedly.
type histCache struct {
	mu    sync.Mutex
	roots map[string][]byte // manifestID -> root DirEntry JSON
	names map[string]string // manifestID -> unique <timestamp> folder name
}

func newHistCache() *histCache {
	return &histCache{roots: map[string][]byte{}, names: map[string]string{}}
}

func (s *Session) manifestRoot(ctx context.Context, manifestID string) ([]byte, error) {
	s.hist.mu.Lock()
	if r, ok := s.hist.roots[manifestID]; ok {
		s.hist.mu.Unlock()
		return r, nil
	}
	s.hist.mu.Unlock()

	root, err := s.repo.ManifestRoot(ctx, manifestID)
	if err != nil {
		return nil, err
	}

	s.hist.mu.Lock()
	s.hist.roots[manifestID] = root
	s.hist.mu.Unlock()

	return root, nil
}

// snapshotFolders lists the `.snapshots` children: one folder per manifest,
// named by its start time (UTC RFC3339), de-duplicated with a manifest-ID
// suffix on collision (design Q3). Newest first.
func (s *Session) snapshotFolders(ctx context.Context) ([]Item, error) {
	if err := s.repo.Refresh(ctx); err != nil {
		return nil, err
	}

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		return nil, err
	}

	sort.Slice(infos, func(i, j int) bool { return infos[i].StartTime.After(infos[j].StartTime) })

	used := map[string]bool{}

	s.hist.mu.Lock()
	defer s.hist.mu.Unlock()

	items := make([]Item, 0, len(infos))

	for _, info := range infos {
		name := info.StartTime.UTC().Format("2006-01-02T15-04-05Z")
		if used[name] {
			name = name + "_" + shortID(info.ID)
		}

		used[name] = true
		s.hist.names[info.ID] = name

		items = append(items, Item{
			ID:      encodeHistID(info.ID, ""),
			Parent:  SnapshotsID,
			Name:    name,
			Type:    string(snapshot.EntryTypeDirectory),
			ModTime: info.StartTime,
			Version: info.ID,
		})
	}

	return items, nil
}

// neverIndexSentinelIDFor/neverIndexSentinelItemFor generalize the
// `.metadata_never_index` tactic to any container — see neverIndexSentinelName's
// doc comment for why every `.git` directory gets one, not just `.snapshots`.
func neverIndexSentinelIDFor(parentID string) string {
	return parentID + neverIndexSuffix
}

func neverIndexSentinelItemFor(parentID string) Item {
	return Item{
		ID:      neverIndexSentinelIDFor(parentID),
		Parent:  parentID,
		Name:    neverIndexSentinelName,
		Type:    string(snapshot.EntryTypeFile),
		Version: "neverindex",
	}
}

// isNeverIndexSentinelID reports whether id is a synthetic
// `.metadata_never_index` sentinel, returning its (synthetic) parent's ID.
func isNeverIndexSentinelID(id string) (parentID string, ok bool) {
	if strings.HasSuffix(id, neverIndexSuffix) {
		return strings.TrimSuffix(id, neverIndexSuffix), true
	}

	return "", false
}

// pathBaseIsGit reports whether a historical slash-path's final component is
// literally ".git" — i.e. the directory this path names is itself a `.git`
// directory, not merely somewhere under one (that's underGitPath's job).
func pathBaseIsGit(path string) bool {
	if path == "" {
		return false
	}

	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:] == ".git"
	}

	return path == ".git"
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}

	return id
}

// resolveHist returns the DirEntry JSON for (manifestID, path).
func (s *Session) resolveHist(ctx context.Context, manifestID, path string) ([]byte, error) {
	cur, err := s.manifestRoot(ctx, manifestID)
	if err != nil {
		return nil, err
	}

	if path == "" {
		return cur, nil
	}

	for _, elem := range strings.Split(path, "/") {
		children, err := s.repo.ReadDir(ctx, cur)
		if err != nil {
			return nil, err
		}

		var next []byte

		for _, c := range children {
			de, derr := gokopiafp.DecodeDirEntry(c)
			if derr != nil {
				return nil, derr
			}

			if de.Name == elem {
				next = c
				break
			}
		}

		if next == nil {
			return nil, errors.Errorf("path %q not found in manifest %q", path, manifestID)
		}

		cur = next
	}

	return cur, nil
}

// histItem builds the FFI item for a historical entry.
func (s *Session) histItem(manifestID, path string, de *snapshot.DirEntry) Item {
	joined := de.Name
	if path != "" {
		joined = path + "/" + de.Name
	}

	parent := encodeHistID(manifestID, path)
	if path == "" && de.Name == "" {
		parent = SnapshotsID // the timestamp folder's parent is `.snapshots`
	}

	return Item{
		ID:       encodeHistID(manifestID, joined),
		Parent:   parent,
		Name:     de.Name,
		Type:     string(de.Type),
		Size:     de.FileSize,
		ModTime:  de.ModTime.ToTime(),
		Version:  de.ObjectID.String(),
		UnderGit: underGitPath(path),
	}
}

// underGitPath reports whether a slash-separated path (the ancestor portion,
// not including the leaf's own name) passes through a ".git" component.
func underGitPath(path string) bool {
	for _, elem := range strings.Split(path, "/") {
		if elem == ".git" {
			return true
		}
	}

	return false
}

// enumerateHistorical lists the children of a historical container item.
func (s *Session) enumerateHistorical(ctx context.Context, itemID string) ([]Item, error) {
	if itemID == SnapshotsID {
		folders, err := s.snapshotFolders(ctx)
		if err != nil {
			return nil, err
		}

		return append(folders, neverIndexSentinelItemFor(SnapshotsID)), nil
	}

	manifestID, path, ok := decodeHistID(itemID)
	if !ok {
		return nil, errors.Errorf("not a historical item: %q", itemID)
	}

	dirJSON, err := s.resolveHist(ctx, manifestID, path)
	if err != nil {
		return nil, err
	}

	children, err := s.repo.ReadDir(ctx, dirJSON)
	if err != nil {
		return nil, err
	}

	items := make([]Item, 0, len(children))

	for _, c := range children {
		de, derr := gokopiafp.DecodeDirEntry(c)
		if derr != nil {
			return nil, derr
		}

		items = append(items, s.histItem(manifestID, path, de))
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })

	if pathBaseIsGit(path) {
		items = append(items, neverIndexSentinelItemFor(itemID))
	}

	return items, nil
}

// historicalItem returns the FFI item for a historical container/leaf ID.
func (s *Session) historicalItem(ctx context.Context, itemID string) (Item, error) {
	if parentID, ok := isNeverIndexSentinelID(itemID); ok {
		return neverIndexSentinelItemFor(parentID), nil
	}

	if itemID == SnapshotsID {
		return Item{
			ID:      SnapshotsID,
			Parent:  "root",
			Name:    SnapshotsName,
			Type:    string(snapshot.EntryTypeDirectory),
			Version: "snapshots",
		}, nil
	}

	manifestID, path, ok := decodeHistID(itemID)
	if !ok {
		return Item{}, errors.Errorf("not a historical item: %q", itemID)
	}

	de, err := s.resolveHistEntry(ctx, manifestID, path)
	if err != nil {
		return Item{}, err
	}

	if path == "" {
		// the timestamp folder itself
		s.hist.mu.Lock()
		name := s.hist.names[manifestID]
		s.hist.mu.Unlock()

		if name == "" {
			if _, ferr := s.snapshotFolders(ctx); ferr == nil {
				s.hist.mu.Lock()
				name = s.hist.names[manifestID]
				s.hist.mu.Unlock()
			}
		}

		return Item{
			ID:      itemID,
			Parent:  SnapshotsID,
			Name:    name,
			Type:    string(snapshot.EntryTypeDirectory),
			ModTime: de.ModTime.ToTime(),
			Version: manifestID,
		}, nil
	}

	parentPath := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		parentPath = path[:i]
	}

	return s.histItem(manifestID, parentPath, de), nil
}

// resolveHistEntry is resolveHist but returns the decoded DirEntry.
func (s *Session) resolveHistEntry(ctx context.Context, manifestID, path string) (*snapshot.DirEntry, error) {
	deJSON, err := s.resolveHist(ctx, manifestID, path)
	if err != nil {
		return nil, err
	}

	if path == "" {
		// synthesize a directory entry for the manifest root
		de, derr := gokopiafp.DecodeDirEntry(deJSON)
		if derr != nil {
			return nil, derr
		}

		de.Type = snapshot.EntryTypeDirectory

		return de, nil
	}

	return gokopiafp.DecodeDirEntry(deJSON)
}

// readHistorical fills buf from a historical file's content.
func (s *Session) readHistorical(ctx context.Context, itemID string, offset int64, buf []byte) int64 {
	if _, ok := isNeverIndexSentinelID(itemID); ok {
		return 0 // always empty
	}

	manifestID, path, ok := decodeHistID(itemID)
	if !ok {
		return ReadErrNotFound
	}

	deJSON, err := s.resolveHist(ctx, manifestID, path)
	if err != nil {
		return ReadErrNotFound
	}

	de, err := gokopiafp.DecodeDirEntry(deJSON)
	if err != nil {
		return ReadErrInternal
	}

	if de.Type != snapshot.EntryTypeFile {
		return ReadErrNotFile
	}

	n, err := s.repo.ReadFile(ctx, deJSON, offset, buf)
	if err != nil {
		return ReadErrIO
	}

	return int64(n)
}

// pollSnapshots re-lists the source's manifests, diffs against the last-known
// set persisted in the store, and reports what changed (design Q4). The
// caller (Swift) signals the enumerators when Changed is true.
type PollResult struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Count   int      `json:"count"`
	Changed bool     `json:"changed"`
}

func (s *Session) poll(ctx context.Context) (PollResult, error) {
	// Serialized against uploads and rebase through the same actor slot as
	// opSnapshotCreate (prompts/047): a poll landing mid-upload would
	// otherwise race the very commit that's about to change what "current"
	// means for it.
	if err := s.deb.acquire(); err != nil {
		return PollResult{}, err
	}
	defer s.deb.release()

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		return PollResult{}, err
	}

	current := map[string]bool{}
	ids := make([]string, 0, len(infos))

	for _, info := range infos {
		current[info.ID] = true
		ids = append(ids, info.ID)
	}

	sort.Strings(ids)

	prev := map[string]bool{}
	if raw := s.st.GetMeta(metaManifestSet); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			if id != "" {
				prev[id] = true
			}
		}
	}

	var res PollResult

	for id := range current {
		if !prev[id] {
			res.Added = append(res.Added, id)
		}
	}

	for id := range prev {
		if !current[id] {
			res.Removed = append(res.Removed, id)
		}
	}

	sort.Strings(res.Added)
	sort.Strings(res.Removed)

	res.Count = len(current)
	res.Changed = len(res.Added)+len(res.Removed) > 0

	// Emit arrays, never JSON null: a nil slice marshals to null, which a
	// non-optional Swift [String] cannot decode ("data couldn't be read because
	// it is missing"), breaking the poll peek.
	if res.Added == nil {
		res.Added = []string{}
	}

	if res.Removed == nil {
		res.Removed = []string{}
	}

	s.st.SetMeta(metaManifestSet, strings.Join(ids, ","))

	// invalidate cached manifest roots/names so a rename or new manifest is
	// reflected on the next enumeration
	if res.Changed {
		s.hist.mu.Lock()
		s.hist.roots = map[string][]byte{}
		s.hist.names = map[string]string{}
		s.hist.mu.Unlock()
	}

	// infos is StartTime-sorted oldest-first (ListSnapshotManifests), unlike
	// ids above which is lexically sorted by manifest id for set-diffing —
	// take the true chronological latest from infos, not ids.
	latest := ""
	if len(infos) > 0 {
		latest = infos[len(infos)-1].ID
	}

	s.rec.Record(stats.PollEvent{
		Count: res.Count, Added: len(res.Added), Removed: len(res.Removed),
		Ms: 0, Time: time.Now().UTC(),
		Base: s.st.GetMeta("baseManifest"), Latest: latest,
	})

	return res, nil
}

const metaManifestSet = "manifestSet"

// currentManifestIDs returns the source's manifest IDs, sorted. It refreshes
// the repository first so snapshots created or thinned by other clients since
// the handle was opened become visible (design Q4).
func (s *Session) currentManifestIDs(ctx context.Context) ([]string, error) {
	if err := s.repo.Refresh(ctx); err != nil {
		return nil, err
	}

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(infos))
	for _, info := range infos {
		ids = append(ids, info.ID)
	}

	sort.Strings(ids)

	return ids, nil
}

// rebaseToLatest advances the mutable top onto the source's latest snapshot when
// another kopia client has moved it ahead of our base, so external additions,
// edits and deletions surface in the live Finder view rather than only under
// .snapshots/ (design Q3). It preserves item IDs and local dirty edits
// (last-writer-wins). Idempotent: a no-op once the base already equals the latest
// manifest, so it is cheap to call on every working-set enumeration.
func (s *Session) rebaseToLatest(ctx context.Context) error {
	// Serialized against uploads and against a concurrent poll/rebase through
	// the same actor slot as opSnapshotCreate (prompts/047): rebaseDir's
	// lineage descent check and store mutations (Register/AdvanceBase/
	// ClearTombstone) must not interleave with a commit that's changing the
	// very state they're reconciling against.
	if err := s.deb.acquire(); err != nil {
		return err
	}
	defer s.deb.release()

	if err := s.repo.Refresh(ctx); err != nil {
		return err
	}

	baseManifest := s.st.GetMeta("baseManifest")

	infos, err := s.repo.ListSnapshotManifests(ctx, s.source)
	if err != nil {
		return err
	}

	if len(infos) == 0 {
		return errors.Errorf("no snapshots for source %q", s.source)
	}

	latest := infos[len(infos)-1]

	if latest.ID == baseManifest {
		return nil
	}

	// Guard against prompts/034-rebase-resurrects-deleted-item-after-upload-commit.md:
	// rebaseToLatest reads "latest" through a logically separate read handle
	// (design Q4 / gokopiafp/kopiafp.go Refresh) that can still lag an upload
	// our OWN upload handle already committed — CommitSnapshot purges a
	// deleted item's tombstone (its only protection against re-registration)
	// the instant that upload lands, synchronously with advancing
	// baseManifest. Reconciling against a tree that is actually older than
	// our own base would resurrect whatever it just deleted. Only proceed
	// when latest is genuinely newer than the base we already have.
	//
	// Primary check (prompts/043-rebasetolatest-livelock.md): compare
	// latest.StartTime against baseManifestTime, a timestamp persisted
	// alongside baseManifest itself every time it's set (Hydrate,
	// CommitSnapshot, gokopiafp.Rebase) — store.Store.BaseManifestTime. This
	// does not depend on baseManifest's own ID still being present in *this*
	// listing. The original check did (searching infos for baseManifest's
	// ID), and that livelocked permanently on a source whose automated
	// snapshotter commits every few minutes: baseManifest is always the most
	// recent of those, and once it — a non-milestone snapshot — ages out of
	// this source's retained set faster than rebaseToLatest's own poll
	// cadence can catch it, no future poll can ever find it again, so every
	// subsequent call skipped forever (observed live: 43 consecutive skips
	// over 24+ hours, zero successful rebases, while uploads kept landing
	// every few minutes the whole time).
	if baseTime, ok := s.st.BaseManifestTime(); ok {
		if !latest.StartTime.After(baseTime) {
			log.Printf("[rebase] skip: latest manifest %q (start=%s) is not newer than tracked base %q (start=%s)",
				latest.ID, latest.StartTime, baseManifest, baseTime)

			return nil
		}
	} else if baseManifest != "" {
		// Pre-upgrade store: baseManifest was set before baseManifestTime
		// existed. Fall back to the original ID-presence check until the
		// next Hydrate/CommitSnapshot/Rebase populates it — self-heals on
		// this session's very next successful write to baseManifest.
		found := false

		for _, info := range infos {
			if info.ID == baseManifest {
				found = true

				break
			}
		}

		if !found {
			log.Printf("[rebase] skip: base manifest %q not visible via read handle yet (stale read handle, no recorded base time); latest seen=%q",
				baseManifest, latest.ID)

			return nil
		}
	}

	res, err := gokopiafp.Rebase(ctx, s.repo, s.st, latest.RootEntry, latest.ID, latest.StartTime)
	if err != nil {
		return err
	}

	s.markItemsChanged(append(append([]string(nil), res.Updated...), res.Added...)...)
	s.markItemsRemoved(res.Removed...)
	s.markContainersTouched(res.TouchedContainers...)

	for _, id := range res.Conflicts {
		s.emit("conflict.detected", map[string]any{
			"item": id,
			"note": "another client changed a file with pending local edits; kept local (last-writer-wins)",
		})
	}

	// Recorded on every successful Rebase call, not just when something
	// actually changed: Rebase advances baseManifest unconditionally even
	// when the root ObjectID is unchanged (rebase.go), and an external audit
	// (gokopiafp/cmd/actionaudit, prompts/045's addendum) needs every base
	// transition — not only the ones with a nonzero diff — to reconstruct an
	// unbroken (prevManifest, manifest) timeline.
	s.rec.Record(stats.RebaseEvent{
		PrevManifest: baseManifest, Manifest: latest.ID,
		Updated: len(res.Updated), Added: len(res.Added),
		Removed: len(res.Removed), Conflicts: len(res.Conflicts),
	})

	return nil
}

// The working-set sync anchor and change feed are anchored on the *reported
// set*: the manifest IDs the system's materialized `.snapshots` view currently
// reflects, persisted in the store. This is deliberately NOT the live repo —
// currentSyncAnchor must describe what the system has been told, or a deletion
// that happened between the anchor sample and the change enumeration would be
// invisible (both "from" and "current" would already be post-deletion).
const metaReportedSet = "reportedManifestSet"

func setAnchor(ids []string) string {
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:8])
}

func (s *Session) reportedSet() []string {
	raw := s.st.GetMeta(metaReportedSet)
	if raw == "" {
		return nil
	}

	return strings.Split(raw, ",")
}

func (s *Session) setReported(ids []string) {
	s.st.SetMeta(metaReportedSet, strings.Join(ids, ","))
}

// snapshotsBaseline lists the current `.snapshots` folders and records them as
// the reported set — called from the working-set enumerateItems, after which
// the system's view equals the live repo.
func (s *Session) snapshotsBaseline(ctx context.Context) ([]Item, error) {
	folders, err := s.snapshotFolders(ctx)
	if err != nil {
		return nil, err
	}

	ids, err := s.currentManifestIDs(ctx)
	if err != nil {
		return nil, err
	}

	s.setReported(ids)

	return folders, nil
}

// snapshotAnchorValue returns the anchor of the reported set (initializing it
// from the live repo on first use).
func (s *Session) snapshotAnchorValue(ctx context.Context) (string, error) {
	ids := s.reportedSet()
	if ids == nil {
		var err error
		if ids, err = s.currentManifestIDs(ctx); err != nil {
			return "", err
		}

		s.setReported(ids)
	}

	return setAnchor(ids), nil
}

// SnapshotChanges is the working-set change feed for the `.snapshots` tree:
// which manifest folders appeared, which vanished, and the new sync anchor.
type SnapshotChanges struct {
	Added   []Item   `json:"added"`
	Removed []string `json:"removed"`
	Anchor  string   `json:"anchor"`
	// PrevCount/LiveCount are diagnostic: the reported-set size diffed against
	// and the current manifest count (surfaced in the extension's os_log).
	PrevCount int `json:"prevCount"`
	LiveCount int `json:"liveCount"`
	// TouchedContainers holds IDs of live-tree directories whose listing
	// changed via rebaseToLatest since the last feed (child added, removed, or
	// updated by another kopia client). Swift signalEnumerator's each one so
	// FileProvider re-lists it — the fix for
	// prompts/044-rebase-does-not-signal-live-enumerator.md.
	TouchedContainers []string `json:"touchedContainers"`
}

// snapshotsChanges diffs the live repo against the reported set, reports the
// delta, and advances the reported set (the system applies enumerateChanges
// deltas reliably, so advancing here is correct and avoids re-reporting).
func (s *Session) snapshotsChanges(ctx context.Context) (SnapshotChanges, error) {
	// Fast-forward the mutable top onto the source's latest snapshot so files
	// added by another kopia client appear in the live view, not just under
	// .snapshots/. Non-fatal: a rebase failure must not break the history feed.
	if rerr := s.rebaseToLatest(ctx); rerr != nil {
		log.Printf("[%s] rebase to latest failed: %v", tag, rerr)
	}

	currentIDs, err := s.currentManifestIDs(ctx)
	if err != nil {
		return SnapshotChanges{}, err
	}

	prevIDs := s.reportedSet()

	prev := map[string]bool{}
	for _, id := range prevIDs {
		prev[id] = true
	}

	current := map[string]bool{}
	for _, id := range currentIDs {
		current[id] = true
	}

	out := SnapshotChanges{Anchor: setAnchor(currentIDs), PrevCount: len(prevIDs), LiveCount: len(currentIDs)}

	needFolders := false
	for _, id := range currentIDs {
		if !prev[id] {
			needFolders = true
			break
		}
	}

	if needFolders {
		folders, ferr := s.snapshotFolders(ctx)
		if ferr != nil {
			return SnapshotChanges{}, ferr
		}

		for _, it := range folders {
			if !prev[it.Version] { // folder Version == manifestID
				out.Added = append(out.Added, it)
			}
		}
	}

	for _, id := range prevIDs {
		if !current[id] {
			out.Removed = append(out.Removed, encodeHistID(id, ""))
		}
	}

	// Re-report mutable-top items whose upload state changed since the last feed
	// (dirty→uploading on snapshot.started, →clean on snapshot.completed). Swift
	// maps Added to didUpdate, so Finder re-reads them and the badge/spinner
	// tracks reality. Items deleted meanwhile are simply dropped from the batch;
	// their removal flows through the ordinary change path.
	for _, id := range s.drainItemUpdates() {
		rec, ok := s.st.Get(id)
		if !ok || rec.Tombstone {
			continue
		}

		out.Added = append(out.Added, s.markUploading(s.itemFromRecordLive(rec)))
	}

	// Mutable-top items a rebase forgot (removed by another client) are reported
	// as deletions.
	out.Removed = append(out.Removed, s.drainItemRemovals()...)

	out.TouchedContainers = s.drainContainersTouched()

	s.setReported(currentIDs)

	return out, nil
}
