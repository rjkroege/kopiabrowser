// Package store implements the KopiaBrowser metadata/delta store
// (prompts/design.md §5.1). bbolt is the canonical store; memory holds only the
// pending-write overlay (mutations not yet drained) and the modified set
// (IDs of records that change the base snapshot), so footprint is
// O(un-snapshotted delta + un-drained writes) regardless of how many items
// FileProvider has enumerated. Reads consult the overlay, then a bbolt
// point read (mmap — the OS page cache is the LRU). Mutations update the
// overlay, place dirty content in the delta area first, and return; a drain
// goroutine batches outstanding entries into bbolt transactions. Dirty
// content always reaches the delta area *before* the overlay mutation, so
// after a crash the store may lag but never leads — Open runs a reconcile
// pass that re-marks orphaned dirty content.
package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// RootID is the fixed item ID of the domain root.
const RootID = "root"

// metaBaseManifestTime is the meta key holding baseManifest's own StartTime
// (RFC3339Nano), persisted alongside baseManifest everywhere it's set
// (Hydrate, CommitSnapshot, gokopiafp.Rebase). session.rebaseToLatest's
// livelock guard (prompts/043-rebasetolatest-livelock.md) compares against
// this instead of searching for baseManifest's own ID in a freshly-listed
// manifest set, which can legitimately not contain it (sustained upload
// pressure, aggressive thinning of a high-frequency source's non-milestone
// snapshots) even when baseManifest is genuinely still the correct, current
// base.
const metaBaseManifestTime = "baseManifestTime"

// Buckets. items and children are written in the same drain batch so the
// index stays transactionally consistent with the records; modified persists
// the small "changes the base snapshot" set so open never scans items.
var (
	bucketItems      = []byte("items")
	bucketChildren   = []byte("children")
	bucketModified   = []byte("modified")
	bucketMeta       = []byte("meta")
	bucketTombstones = []byte("tombstones")
)

// Record is the stored state of one item. Base placement (BaseParentID plus
// the name inside Base) is where the item sits in the base snapshot;
// ParentID/Name is where it sits now.
type Record struct {
	ID           string          `json:"id"`
	ParentID     string          `json:"parent"`
	Name         string          `json:"name"`
	Type         string          `json:"type"` // snapshot.EntryType
	Base         json.RawMessage `json:"base,omitempty"`
	BaseParentID string          `json:"baseParent,omitempty"`
	Dirty        bool            `json:"dirty,omitempty"`
	Tombstone    bool            `json:"tombstone,omitempty"`
	// TombstoneManifest is the manifest ID of the commit that first captured
	// this deletion (empty while the delete is still pending upload). Once
	// set, the record no longer counts as Modified — it's already reflected
	// in the repository — but stays around, indexed in bucketTombstones, so
	// rebaseDir's lineage descent check can still tell a legitimate downstream
	// recreation of this name apart from a stale second writer's manifest that
	// never saw the delete (prompts/047-single-writer-actor-and-poll-confirmed-tombstone-purge.md).
	TombstoneManifest string    `json:"tombstoneManifest,omitempty"`
	ContentFile       string    `json:"contentFile,omitempty"` // basename in delta dir
	Size              int64     `json:"size,omitempty"`
	Mode              uint32    `json:"mode,omitempty"`
	ModTime           time.Time `json:"modTime,omitempty"`
	Generation        uint64    `json:"gen,omitempty"`

	// ContentVersion is the content version fileproviderd was given for
	// this item's bytes while they were dirty (LocalContentVersion), kept by
	// the CommitSnapshot that uploaded them. ContentVersionObj is the Base
	// "obj" (ObjectID) those bytes became. The pair stands only while Base
	// still has that ObjectID, so any later change to the content, local or
	// from another client, ends it. See CommittedContentVersion and
	// prompts/050: reporting the ObjectID instead made fileproviderd drop
	// its copy of a file it had just handed us, and download it again.
	ContentVersion    string          `json:"contentVersion,omitempty"`
	ContentVersionObj json.RawMessage `json:"contentVersionObj,omitempty"`

	// FirstCommitSkipAt is set the first time commitSnapshotToStore fails to
	// find this record in the just-uploaded tree ("not found among
	// siblings") and cleared the moment it successfully lands there. A
	// persisted field (not an in-memory counter) because prompts/087's
	// ~90s Provider.appex relaunch cadence would otherwise reset any
	// in-memory tracking long before it could reach a meaningful threshold.
	// See prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md.
	FirstCommitSkipAt time.Time `json:"firstCommitSkipAt,omitempty"`

	// SymlinkTarget is a locally-created symlink's link target, held directly
	// on the record since a symlink has no delta-dir content file (its
	// "content" is this string, not a byte stream). Only meaningful while
	// Base is nil (not yet snapshotted) — once committed, the target is read
	// from the kopia DirEntry instead (see session.itemFromRecordLive).
	SymlinkTarget string `json:"symlinkTarget,omitempty"`

	// Xattrs is the item's extended attributes, and Mode (above) its
	// permission bits, as changed locally (prompts/112). For a record without
	// a Base they are simply its metadata. For a base-backed record they
	// override the Base's only while MetaModified is set: a metadata change
	// makes the record Modified without touching its content, and the next
	// CommitSnapshot folds it into the new Base. Use EffectiveMode and
	// EffectiveXattrs rather than reading the fields directly.
	// MetaGeneration counts metadata changes, so CommitSnapshot can tell one
	// made while the snapshot was uploading (like Generation for content).
	Xattrs         map[string][]byte `json:"xattrs,omitempty"`
	MetaModified   bool              `json:"metaModified,omitempty"`
	MetaGeneration uint64            `json:"metaGen,omitempty"`

	// BSDFlags and BirthTime (Unix ns) are read from disk when a package's
	// files are imported (prompts/113): fileproviderd never reports them, so
	// a package is the only place they come from locally. Like Xattrs they
	// matter only while LocalMetadata holds, and the next CommitSnapshot
	// folds them into the new Base. 0 means none: the Base's value stands.
	BSDFlags  uint32 `json:"bsdFlags,omitempty"`
	BirthTime int64  `json:"btime,omitempty"`

	// MetaModTime is a modification time set on its own, without new
	// content (`touch -t`: a modifyItem with .contentModificationDate and no
	// .contents, prompts/143). Like Xattrs it is local metadata: it overrides
	// the Base's or the content's mtime only while LocalMetadata holds, and
	// the next CommitSnapshot folds it into the new Base. A content change
	// carries its own mtime and clears it. Zero means none. Use
	// LocalModTime / EffectiveModTime.
	MetaModTime time.Time `json:"metaModTime,omitempty"`

	// EnumeratedObjectID is the Base ObjectID this directory record's children
	// were last fully materialized at (every base child registered into the
	// children bucket). Empty means never fully listed. Meaningless for files.
	// See prompts/005-dir-enumerate-cache.md: a directory whose current Base ObjectID
	// still matches this value can skip a fresh repo ReadDir on dir.enumerate —
	// kopia is content-addressed, so an unchanged ObjectID guarantees an
	// unchanged child list.
	EnumeratedObjectID string `json:"enumeratedAt,omitempty"`

	// PackageType is the UTType identifier of a directory that fileproviderd
	// handed us as a package (a bundle such as an old-style `.nib`): one
	// document-like item whose children it never sees individually. Empty for
	// ordinary directories. Set by a local create/modify, and on a record
	// faulted in from a snapshot by the entry's PackageTypeXattr or, without
	// one, by the package type its extension declares (prompts/182,
	// packagetype.go). Decided when the record is registered and kept. Echoed
	// back as the item's contentType so the kind stays consistent: answering
	// a package create with `.folder` is an itemKindMismatch
	// (prompts/074, 2026-10-14).
	PackageType string `json:"packageType,omitempty"`

	// ParkedFrom is the name this item held when RenameParking moved it
	// away to a hidden temporary name (ParkedNamePrefix…) in the same
	// directory, because another item was renamed onto that name before
	// this item's own rename arrived (prompts/158, decision 23). Empty when
	// not parked. A parked item is left out of snapshots and of the
	// working-set feed; its own next rename, or UnparkAll at the next
	// commit, ends the parking.
	ParkedFrom string `json:"parkedFrom,omitempty"`
}

// ParkedNamePrefix starts the hidden temporary name of a parked item.
const ParkedNamePrefix = ".kopiabrowser-parked-"

// baseName extracts the name recorded inside the base DirEntry.
func (rec *Record) baseName() string {
	if rec.Base == nil {
		return ""
	}

	var de struct {
		Name string `json:"name"`
	}

	if err := json.Unmarshal(rec.Base, &de); err != nil {
		return ""
	}

	return de.Name
}

// BaseName is the item's name in the base snapshot ("" without a Base).
func (rec *Record) BaseName() string {
	return rec.baseName()
}

// Moved reports whether a live, base-backed record sits somewhere other than
// its base placement: an uncommitted rename or reparent (design.md §5.2).
// A Graft (Base set, BaseParentID empty, prompts/069) has no base placement in
// this store and is not Moved. Rebase pairs a Moved record with the upstream
// entry at its base placement, never by its current name (prompts/155).
func (rec *Record) Moved() bool {
	if rec.Tombstone || rec.Base == nil || rec.BaseParentID == "" {
		return false
	}

	return rec.ParentID != rec.BaseParentID || rec.Name != rec.baseName()
}

// Modified reports whether this record changes anything relative to the base
// snapshot (content, existence, or placement) and therefore still needs
// uploading. A tombstone whose deletion has already been captured by a
// commit (TombstoneManifest set) is excluded here even though it's still
// Tombstone==true: it's already reflected in the repository, and is kept
// around only for rebaseDir's lineage descent check, not for re-upload — this
// is what keeps DirtyCount/BuildOverlay's dirty-ancestor walk from treating a
// permanently-retained tombstone as perpetually dirty. Checked before the
// Base==nil case below: Delete's tombstone reuses an existing base-backed
// record (Base already set), but Rename's masking tombstone at the vacated
// base placement is a freshly synthesized record that never gets a Base at
// all (Store.Rename) — putting the Tombstone check first is what lets EITHER
// kind stop counting as modified once confirmed, not just Delete's.
func (rec *Record) Modified() bool {
	if rec.Tombstone {
		return rec.TombstoneManifest == ""
	}

	if rec.Dirty || rec.Base == nil || rec.MetaModified {
		return true
	}

	return rec.ParentID != rec.BaseParentID || rec.Name != rec.baseName()
}

// baseMetadata is the part of the Base DirEntry the store reads itself: the
// mode (kopia writes an octal string) and the xattrs (base64 values). Decoded
// here with plain types; the store does not use kopia's (invariant_test.go).
type baseMetadata struct {
	Mode  string `json:"mode"`
	Attrs *struct {
		X map[string][]byte `json:"x"`
	} `json:"attrs"`
}

// LocalContentVersion is the content version of a dirty file at generation
// gen.
func LocalContentVersion(gen uint64) string {
	return fmt.Sprintf("local:%d", gen)
}

// baseObj returns the "obj" (ObjectID) field of a DirEntry, as raw JSON.
func baseObj(dirEntryJSON []byte) json.RawMessage {
	var de struct {
		Obj json.RawMessage `json:"obj"`
	}

	if json.Unmarshal(dirEntryJSON, &de) != nil {
		return nil
	}

	return de.Obj
}

// CommittedContentVersion returns the content version a clean record keeps
// from before its commit (Record.ContentVersion). ok is false when there is
// none, or when Base no longer holds the bytes it was given for; the caller
// then reports the Base's ObjectID.
func (rec *Record) CommittedContentVersion() (string, bool) {
	if rec.Dirty || rec.ContentVersion == "" || rec.ContentVersionObj == nil || rec.Base == nil {
		return "", false
	}

	if obj := baseObj(rec.Base); obj == nil || !bytes.Equal(obj, rec.ContentVersionObj) {
		return "", false
	}

	return rec.ContentVersion, true
}

// decodeBaseMetadata decodes Base's metadata. ok is false for a record without
// a Base, or with an undecodable one, which callers treat as absent.
func (rec *Record) decodeBaseMetadata() (mode uint32, xattrs map[string][]byte, ok bool) {
	if rec.Base == nil {
		return 0, nil, false
	}

	var m baseMetadata
	if err := json.Unmarshal(rec.Base, &m); err != nil {
		return 0, nil, false
	}

	if m.Mode != "" {
		v, err := strconv.ParseUint(m.Mode, 0, 32)
		if err != nil {
			return 0, nil, false
		}

		mode = uint32(v)
	}

	if m.Attrs != nil {
		xattrs = m.Attrs.X
	}

	return mode, xattrs, true
}

// LocalMetadata reports whether Mode and Xattrs, rather than Base, hold the
// item's metadata: a locally created or metadata-modified record.
func (rec *Record) LocalMetadata() bool {
	return rec.Base == nil || rec.MetaModified
}

// EffectiveMode returns the item's permission bits: the local ones for a
// created or metadata-modified record, otherwise the Base's (a content edit
// alone keeps the base mode). 0 means unknown; callers pick a default.
func (rec *Record) EffectiveMode() uint32 {
	if rec.LocalMetadata() && rec.Mode != 0 {
		return rec.Mode
	}

	if mode, _, ok := rec.decodeBaseMetadata(); ok {
		return mode
	}

	return rec.Mode
}

// LocalModTime returns the modification time set on its own (MetaModTime)
// while it overrides the Base's or the content's; ok is false otherwise.
func (rec *Record) LocalModTime() (time.Time, bool) {
	if rec.LocalMetadata() && !rec.MetaModTime.IsZero() {
		return rec.MetaModTime, true
	}

	return time.Time{}, false
}

// EffectiveModTime returns the item's modification time: the one set on its
// own (LocalModTime), else the content's for a dirty or locally created
// record, else the Base's.
func (rec *Record) EffectiveModTime() time.Time {
	if t, ok := rec.LocalModTime(); ok {
		return t
	}

	if !rec.Dirty {
		if t, ok := rec.baseModTime(); ok {
			return t
		}
	}

	return rec.ModTime
}

// baseModTime is the mtime recorded in Base; ok is false without one.
func (rec *Record) baseModTime() (time.Time, bool) {
	if rec.Base == nil {
		return time.Time{}, false
	}

	var de struct {
		MTime *time.Time `json:"mtime"`
	}

	if json.Unmarshal(rec.Base, &de) != nil || de.MTime == nil {
		return time.Time{}, false
	}

	return *de.MTime, true
}

// metaDiffersFromBase reports whether a base-backed record's local metadata
// (Mode, Xattrs, MetaModTime) differs from its Base's.
func (rec *Record) metaDiffersFromBase() bool {
	baseMode, baseXattrs, ok := rec.decodeBaseMetadata()

	return !ok || rec.Mode != baseMode || !xattrsEqual(rec.Xattrs, baseXattrs) || !rec.MetaModTime.IsZero()
}

// EffectiveXattrs returns the item's extended attributes: the local ones for a
// created or metadata-modified record, otherwise the Base's. The result must
// not be modified. gokopiafp.EffectiveAttributes adds the rest of the Base's
// extended metadata (flags, birth time, ACL), which nothing changes locally.
func (rec *Record) EffectiveXattrs() map[string][]byte {
	if rec.LocalMetadata() {
		return rec.Xattrs
	}

	_, xattrs, _ := rec.decodeBaseMetadata()

	return xattrs
}

type pendingRecord struct {
	rec     *Record // nil when deleted
	deleted bool
	seq     uint64
}

type pendingChild struct {
	itemID  string
	removed bool
	seq     uint64
}

type pendingMeta struct {
	seq uint64
}

// ErrAlreadyExists indicates a create/rename target name is already occupied.
// Distinguished from other errors so callers (session/ops.go) can map it to a
// specific, permanent FileProvider error (NSFileProviderError.filenameCollision)
// instead of a generic/transient one — the same request will never succeed by
// simply being retried.
var ErrAlreadyExists = errors.New("already exists")

// ErrHasChildren indicates a non-recursive Delete was rejected because the
// item still has registered children. Distinguished so callers can map it to
// NSFileProviderError.directoryNotEmpty rather than a generic/transient
// failure: recursing or emptying the directory first is required, and
// blindly retrying the identical request will never succeed on its own.
var ErrHasChildren = errors.New("has local children")

// ErrParentNotFound indicates a create/rename target's parentID doesn't
// resolve to any record this store knows about — notably including a caller
// passing a historical (.snapshots/<ts>/…, "snap:…") item ID as a create
// target, which is always permanently invalid since that tree is read-only
// and outside the store entirely. Distinguished so callers can map it to
// NSFileProviderError.noSuchItem instead of the generic/transient default:
// found live 2026-08-16 driving a rapid, unthrottled retry loop (some
// process repeatedly retrying item.create against a stale .snapshots-rooted
// parent ID) that was reported as .serverUnreachable and is suspected of
// contributing to a reconciliation storm, the same shape as the 2026-08-11
// "pi-game-boy" incident (runbook.md §2).
var ErrParentNotFound = errors.New("unknown parent")

// ErrUnknownItem indicates Delete was asked to delete an item the store
// doesn't hold: never allocated, already removed, or already a tombstone.
// Distinguished so item.delete can report success, as
// NSFileProviderReplicatedExtension.h's deleteItem asks ("If the deletion
// targets an item that is unknown from the extension because that item may
// have already been deleted remotely, then the extension should report a
// success"). As the generic op-failed it was .serverUnreachable, retried
// forever (prompts/148, 121 item 1).
var ErrUnknownItem = errors.New("unknown item")

// ErrInvalidMove indicates a Rename that would break invariant I2 (no cycles,
// every item reaches the root): a move under the item itself or one of its
// descendants, under a file or symlink, or under a deleted directory (a
// tombstone). Permanent: the same request never succeeds (prompts/153).
var ErrInvalidMove = errors.New("invalid move")

// ErrDeleteRoot indicates a Delete of the root, which can never succeed
// (prompts/153).
var ErrDeleteRoot = errors.New("cannot delete the root")

// ErrClosed: the store was closed (or is closing) under the caller
// (prompts/152). Not "no such record": the session answers it with a
// transient error, because not-found makes fileproviderd delete the item's
// disk copy. Lookups and the mutations that would report a missing item or
// parent return it once Close has started.
var ErrClosed = errors.New("store closed")

// Store is the metadata/delta store for one domain.
type Store struct {
	db       *bolt.DB
	deltaDir string
	rec      *stats.Recorder

	mu    sync.Mutex
	qcond *sync.Cond

	// pending-write overlay: shadows bbolt until drained, then swept
	pendingRecords    map[string]pendingRecord
	pendingChildren   map[string]pendingChild // key: parentID␀name
	pendingTombstones map[string]pendingChild // key: parentID␀name (base placement) — see bucketTombstones
	pendingMetaKeys   map[string]pendingMeta

	modified map[string]bool   // itemIDs whose record.Modified() is true
	meta     map[string]string // cached whole (a handful of keys)

	idSeq uint64 // item ID allocation counter (persisted as meta "seq")

	seqCounter   uint64 // mutation sequence
	persistedSeq uint64

	drainDisabled bool // test hook: simulate crash before persistence
	closing       bool
	// closed is set when Close starts (prompts/152): every lookup from then
	// on answers ErrClosed, never "no such record".
	closed bool

	wg sync.WaitGroup

	// lockStatsMu guards lockWaits only — a separate, always-uncontended lock
	// so timing the main mu never itself contends on that same mu (prompts/090).
	lockStatsMu sync.Mutex
	lockWaits   []time.Duration
}

// lockWaitFlushThreshold is how many s.mu wait-time samples accumulate on
// Get/ChildrenOf — the hot read paths every item.get/dir.enumerate call goes
// through — before a LockEvent summarizing them is logged and the buffer
// resets (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md,
// closing 006-item-get-dominates-storm-call-volume's long-open "profile
// store.Store.mu contention" task).
const lockWaitFlushThreshold = 2000

// recordLockWait appends one s.mu wait-time sample, flushing a summary once
// lockWaitFlushThreshold have accumulated. Uses its own lock (lockStatsMu),
// never s.mu itself, so measuring contention adds none of its own.
func (s *Store) recordLockWait(d time.Duration) {
	s.lockStatsMu.Lock()
	s.lockWaits = append(s.lockWaits, d)
	n := len(s.lockWaits)
	s.lockStatsMu.Unlock()

	if n >= lockWaitFlushThreshold {
		s.flushLockWaits()
	}
}

// flushLockWaits summarizes and clears the accumulated s.mu wait samples.
func (s *Store) flushLockWaits() {
	s.lockStatsMu.Lock()
	waits := s.lockWaits
	s.lockWaits = nil
	s.lockStatsMu.Unlock()

	if len(waits) == 0 {
		return
	}

	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })

	n := len(waits)
	p99 := waits[int(float64(n-1)*0.99)]

	s.rec.Record(stats.LockEvent{
		Count: n,
		MinUs: waits[0].Microseconds(),
		P50Us: waits[n/2].Microseconds(),
		P99Us: p99.Microseconds(),
		MaxUs: waits[n-1].Microseconds(),
	})
}

// Open opens (creating if necessary) the store in dir; the bbolt database is
// dir/store.bbolt and dirty content lives in dir/delta/. rec may be nil.
func Open(dir string, rec *stats.Recorder) (*Store, error) {
	deltaDir := filepath.Join(dir, "delta")
	if err := os.MkdirAll(deltaDir, 0o700); err != nil {
		return nil, errors.Wrap(err, "creating delta dir")
	}

	db, err := bolt.Open(filepath.Join(dir, "store.bbolt"), 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "opening bbolt")
	}

	s := &Store{
		db:                db,
		deltaDir:          deltaDir,
		rec:               rec,
		pendingRecords:    map[string]pendingRecord{},
		pendingChildren:   map[string]pendingChild{},
		pendingTombstones: map[string]pendingChild{},
		pendingMetaKeys:   map[string]pendingMeta{},
		modified:          map[string]bool{},
		meta:              map[string]string{},
	}
	s.qcond = sync.NewCond(&s.mu)

	if err := s.load(); err != nil {
		db.Close() //nolint:errcheck
		return nil, err
	}

	if err := s.reconcile(); err != nil {
		db.Close() //nolint:errcheck
		return nil, err
	}

	s.wg.Add(1)

	go s.drainLoop()

	return s, nil
}

// load reads the small persistent state (meta, modified set) — never the
// items bucket, whose size is unbounded.
func (s *Store) load() error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketItems, bucketChildren, bucketModified, bucketMeta, bucketTombstones} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return errors.Wrapf(err, "creating bucket %s", b)
			}
		}

		if err := tx.Bucket(bucketMeta).ForEach(func(k, v []byte) error {
			s.meta[string(k)] = string(v)
			return nil
		}); err != nil {
			return err
		}

		return tx.Bucket(bucketModified).ForEach(func(k, _ []byte) error {
			s.modified[string(k)] = true
			return nil
		})
	})
	if err != nil {
		return errors.Wrap(err, "loading store state")
	}

	if v, ok := s.meta["seq"]; ok {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return errors.Wrap(err, "parsing seq")
		}

		s.idSeq = n
	}

	return nil
}

// ---------------------------------------------------------------- reads

// getLocked returns a copy of the record: pending overlay first, then bbolt.
// false covers a closed store and a read error too; callers that answer
// "missing" to the outside use lookupLocked instead (prompts/152).
func (s *Store) getLocked(itemID string) (Record, bool) {
	rec, err := s.lookupLocked(itemID)

	return rec, err == nil
}

// lookupLocked is getLocked with the reason for a miss: ErrUnknownItem
// (wrapped) when there is no such record, ErrClosed once Close has started,
// or the read error.
func (s *Store) lookupLocked(itemID string) (Record, error) {
	if s.closed {
		return Record{}, ErrClosed
	}

	if p, ok := s.pendingRecords[itemID]; ok {
		if p.deleted {
			return Record{}, errors.Wrapf(ErrUnknownItem, "item %q", itemID)
		}

		return *p.rec, nil
	}

	var rec Record

	found := false

	err := s.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketItems).Get([]byte(itemID))
		if v == nil {
			return nil
		}

		if err := json.Unmarshal(v, &rec); err != nil {
			return errors.Wrap(err, "decoding record")
		}

		found = true

		return nil
	})
	if err != nil {
		return Record{}, errors.Wrapf(err, "reading item %q", itemID)
	}

	if !found {
		return Record{}, errors.Wrapf(ErrUnknownItem, "item %q", itemID)
	}

	return rec, nil
}

// requireParentLocked: nil when parentID has a record; ErrParentNotFound only
// when it has none, else ErrClosed or the read error (prompts/152).
func (s *Store) requireParentLocked(parentID string) error {
	_, err := s.lookupLocked(parentID)
	if errors.Is(err, ErrUnknownItem) {
		return errors.Wrapf(ErrParentNotFound, "%q", parentID)
	}

	return err
}

func childKey(parentID, name string) string {
	return parentID + "\x00" + name
}

func (s *Store) childIDLocked(parentID, name string) (string, bool) {
	if p, ok := s.pendingChildren[childKey(parentID, name)]; ok {
		if p.removed {
			return "", false
		}

		return p.itemID, true
	}

	var id string

	err := s.db.View(func(tx *bolt.Tx) error {
		if v := tx.Bucket(bucketChildren).Get([]byte(childKey(parentID, name))); v != nil {
			id = string(v)
		}

		return nil
	})
	if err != nil || id == "" {
		return "", false
	}

	return id, true
}

// tombstoneIDLocked/tombstonesUnderLocked mirror childIDLocked/childrenOfLocked
// exactly, against bucketTombstones/pendingTombstones instead.
func (s *Store) tombstoneIDLocked(parentID, name string) (string, bool) {
	if p, ok := s.pendingTombstones[childKey(parentID, name)]; ok {
		if p.removed {
			return "", false
		}

		return p.itemID, true
	}

	var id string

	err := s.db.View(func(tx *bolt.Tx) error {
		if v := tx.Bucket(bucketTombstones).Get([]byte(childKey(parentID, name))); v != nil {
			id = string(v)
		}

		return nil
	})
	if err != nil || id == "" {
		return "", false
	}

	return id, true
}

func (s *Store) tombstonesUnderLocked(parentID string) map[string]string {
	out := map[string]string{}
	prefix := []byte(parentID + "\x00")

	s.db.View(func(tx *bolt.Tx) error { //nolint:errcheck
		c := tx.Bucket(bucketTombstones).Cursor()

		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			out[string(k[len(prefix):])] = string(v)
		}

		return nil
	})

	for key, p := range s.pendingTombstones {
		pid, name, ok := strings.Cut(key, "\x00")
		if !ok || pid != parentID {
			continue
		}

		if p.removed {
			delete(out, name)
		} else {
			out[name] = p.itemID
		}
	}

	return out
}

// ---------------------------------------------------------------- writes

func (s *Store) putRecordLocked(rec *Record) {
	s.seqCounter++
	s.pendingRecords[rec.ID] = pendingRecord{rec: rec, seq: s.seqCounter}

	if rec.Modified() {
		s.modified[rec.ID] = true
	} else {
		delete(s.modified, rec.ID)
	}

	if rec.Tombstone {
		s.setTombstoneLocked(rec.ParentID, rec.Name, rec.ID)
	}

	s.qcond.Broadcast()
}

func (s *Store) deleteRecordLocked(itemID string) {
	s.seqCounter++
	s.pendingRecords[itemID] = pendingRecord{deleted: true, seq: s.seqCounter}
	delete(s.modified, itemID)
	s.qcond.Broadcast()
}

func (s *Store) setChildLocked(parentID, name, itemID string) {
	s.seqCounter++
	s.pendingChildren[childKey(parentID, name)] = pendingChild{itemID: itemID, seq: s.seqCounter}
	s.qcond.Broadcast()
}

func (s *Store) removeChildLocked(parentID, name string) {
	s.seqCounter++
	s.pendingChildren[childKey(parentID, name)] = pendingChild{removed: true, seq: s.seqCounter}
	s.qcond.Broadcast()
}

// setTombstoneLocked/removeTombstoneLocked maintain bucketTombstones, a
// permanent (parentID␀name at base placement) -> itemID index — mirrors
// setChildLocked/removeChildLocked exactly, but unlike bucketChildren this
// index is not cleared when an item is deleted; it's cleared only by
// ClearTombstone, once rebaseDir's lineage check confirms the name's
// reappearance upstream is a legitimate downstream recreation.
func (s *Store) setTombstoneLocked(parentID, name, itemID string) {
	s.seqCounter++
	s.pendingTombstones[childKey(parentID, name)] = pendingChild{itemID: itemID, seq: s.seqCounter}
	s.qcond.Broadcast()
}

func (s *Store) removeTombstoneLocked(parentID, name string) {
	s.seqCounter++
	s.pendingTombstones[childKey(parentID, name)] = pendingChild{removed: true, seq: s.seqCounter}
	s.qcond.Broadcast()
}

func (s *Store) setMetaLocked(key, value string) {
	s.seqCounter++
	s.meta[key] = value
	s.pendingMetaKeys[key] = pendingMeta{seq: s.seqCounter}
	s.qcond.Broadcast()
}

// ---------------------------------------------------------------- drain

func (s *Store) drainLoop() {
	defer s.wg.Done()

	for {
		s.mu.Lock()

		for (!s.havePendingLocked() || s.drainDisabled) && !s.closing {
			s.qcond.Wait()
		}

		if s.closing && (!s.havePendingLocked() || s.drainDisabled) {
			s.mu.Unlock()
			return
		}

		cutoff := s.seqCounter
		recs, children, tombstones, metas := s.snapshotPendingLocked(cutoff)
		s.mu.Unlock()

		err := s.db.Update(func(tx *bolt.Tx) error {
			items, childIdx, modified, meta, tombstoneIdx :=
				tx.Bucket(bucketItems), tx.Bucket(bucketChildren), tx.Bucket(bucketModified), tx.Bucket(bucketMeta), tx.Bucket(bucketTombstones)

			for id, p := range recs {
				if p.deleted {
					if err := items.Delete([]byte(id)); err != nil {
						return errors.Wrap(err, "deleting record")
					}

					if err := modified.Delete([]byte(id)); err != nil {
						return errors.Wrap(err, "deleting modified mark")
					}

					continue
				}

				data, err := json.Marshal(p.rec)
				if err != nil {
					return errors.Wrap(err, "marshaling record")
				}

				if err := items.Put([]byte(id), data); err != nil {
					return errors.Wrap(err, "putting record")
				}

				if p.rec.Modified() {
					err = modified.Put([]byte(id), []byte{1})
				} else {
					err = modified.Delete([]byte(id))
				}

				if err != nil {
					return errors.Wrap(err, "updating modified mark")
				}
			}

			for key, p := range children {
				var err error

				if p.removed {
					err = childIdx.Delete([]byte(key))
				} else {
					err = childIdx.Put([]byte(key), []byte(p.itemID))
				}

				if err != nil {
					return errors.Wrap(err, "updating children index")
				}
			}

			for key, p := range tombstones {
				var err error

				if p.removed {
					err = tombstoneIdx.Delete([]byte(key))
				} else {
					err = tombstoneIdx.Put([]byte(key), []byte(p.itemID))
				}

				if err != nil {
					return errors.Wrap(err, "updating tombstone index")
				}
			}

			for key, value := range metas {
				if err := meta.Put([]byte(key), []byte(value)); err != nil {
					return errors.Wrap(err, "putting meta")
				}
			}

			return nil
		})

		s.rec.Record(stats.StoreEvent{
			Op:    "drain",
			Batch: len(recs) + len(children) + len(tombstones) + len(metas),
			Err:   errString(err),
		})

		s.mu.Lock()

		if err == nil {
			s.sweepPendingLocked(cutoff)

			if cutoff > s.persistedSeq {
				s.persistedSeq = cutoff
			}
		}

		s.qcond.Broadcast()
		s.mu.Unlock()

		if err != nil {
			// bbolt write failed (disk full, …): back off; overlay keeps state
			time.Sleep(time.Second)
		}
	}
}

func (s *Store) havePendingLocked() bool {
	return len(s.pendingRecords)+len(s.pendingChildren)+len(s.pendingTombstones)+len(s.pendingMetaKeys) > 0
}

func (s *Store) snapshotPendingLocked(cutoff uint64) (map[string]pendingRecord, map[string]pendingChild, map[string]pendingChild, map[string]string) {
	recs := make(map[string]pendingRecord)
	children := make(map[string]pendingChild)
	tombstones := make(map[string]pendingChild)
	metas := make(map[string]string)

	for id, p := range s.pendingRecords {
		if p.seq <= cutoff {
			if p.rec != nil {
				cp := *p.rec
				p.rec = &cp
			}

			recs[id] = p
		}
	}

	for key, p := range s.pendingChildren {
		if p.seq <= cutoff {
			children[key] = p
		}
	}

	for key, p := range s.pendingTombstones {
		if p.seq <= cutoff {
			tombstones[key] = p
		}
	}

	for key, p := range s.pendingMetaKeys {
		if p.seq <= cutoff {
			metas[key] = s.meta[key]
		}
	}

	return recs, children, tombstones, metas
}

func (s *Store) sweepPendingLocked(cutoff uint64) {
	for id, p := range s.pendingRecords {
		if p.seq <= cutoff {
			delete(s.pendingRecords, id)
		}
	}

	for key, p := range s.pendingChildren {
		if p.seq <= cutoff {
			delete(s.pendingChildren, key)
		}
	}

	for key, p := range s.pendingTombstones {
		if p.seq <= cutoff {
			delete(s.pendingTombstones, key)
		}
	}

	for key, p := range s.pendingMetaKeys {
		if p.seq <= cutoff {
			delete(s.pendingMetaKeys, key)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

// Flush blocks until every mutation made before the call is persisted.
func (s *Store) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	target := s.seqCounter

	for s.persistedSeq < target && !s.drainDisabled {
		s.qcond.Wait()
	}
}

// Close flushes and closes the store. Lookups answer ErrClosed from the
// start of Close; the mutations made before it are still flushed.
func (s *Store) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()

	s.Flush()

	s.mu.Lock()
	s.closing = true
	s.qcond.Broadcast()
	s.mu.Unlock()

	s.wg.Wait()

	return errors.Wrap(s.db.Close(), "closing bbolt")
}

// DisableDrainForTesting simulates a crash window: mutations stay in the
// overlay (and in the delta area) but are never persisted to bbolt.
func (s *Store) DisableDrainForTesting() {
	s.mu.Lock()
	s.drainDisabled = true
	s.qcond.Broadcast()
	s.mu.Unlock()
}

// CloseAbruptlyForTesting closes the database without draining the queue.
func (s *Store) CloseAbruptlyForTesting() error {
	s.mu.Lock()
	s.closed = true
	s.closing = true
	s.drainDisabled = true
	s.qcond.Broadcast()
	s.mu.Unlock()

	s.wg.Wait()

	return errors.Wrap(s.db.Close(), "closing bbolt")
}

// ---------------------------------------------------------------- reconcile

// reconcile scans the delta area for content the KV state doesn't know about
// (crash between content write and queue drain) and re-marks it dirty. Cost
// is O(dirty files), not O(store).
func (s *Store) reconcile() error {
	entries, err := os.ReadDir(s.deltaDir)
	if err != nil {
		return errors.Wrap(err, "scanning delta dir")
	}

	best := map[string]uint64{} // newest generation per item

	for _, e := range entries {
		id, gen, ok := parseContentName(e.Name())
		if !ok {
			continue
		}

		if gen > best[id] {
			best[id] = gen
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for id, gen := range best {
		name := contentName(id, gen)

		// drop superseded generations
		for _, e := range entries {
			if eid, egen, ok := parseContentName(e.Name()); ok && eid == id && egen < gen {
				os.Remove(filepath.Join(s.deltaDir, e.Name())) //nolint:errcheck
			}
		}

		rec, ok := s.getLocked(id)
		if !ok {
			s.rec.Record(stats.ReconcileEvent{Result: "orphan", Content: name})
			continue // no placement information; keep the file for manual recovery
		}

		if rec.Dirty && rec.ContentFile == name {
			continue // consistent
		}

		if !rec.Dirty && gen <= rec.Generation {
			// Leftover delta content from a completed snapshot: CommitSnapshot
			// cleared the record's reference and advanced the base at this
			// generation, but a crash preceded the (now unlocked) unlink. Drop it
			// — do not resurrect an edit that is already captured in a snapshot.
			os.Remove(filepath.Join(s.deltaDir, name)) //nolint:errcheck
			s.rec.Record(stats.ReconcileEvent{Result: "cleanup", Content: name})

			continue
		}

		fi, err := os.Stat(filepath.Join(s.deltaDir, name))
		if err != nil {
			return errors.Wrap(err, "stat during reconcile")
		}

		rec.Dirty = true
		rec.ContentFile = name
		rec.Size = fi.Size()
		rec.ModTime = fi.ModTime().UTC()

		if gen > rec.Generation {
			rec.Generation = gen
		}

		s.putRecordLocked(&rec)
		s.rec.Record(stats.ReconcileEvent{Result: "remarked-dirty", Item: id})
	}

	return nil
}

func contentName(id string, gen uint64) string {
	return fmt.Sprintf("%s.%d", id, gen)
}

func parseContentName(name string) (string, uint64, bool) {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return "", 0, false
	}

	gen, err := strconv.ParseUint(name[i+1:], 10, 64)
	if err != nil {
		return "", 0, false
	}

	return name[:i], gen, true
}

// ---------------------------------------------------------------- mutations

func (s *Store) nextIDLocked() string {
	s.idSeq++
	s.setMetaLocked("seq", strconv.FormatUint(s.idSeq, 10))

	return fmt.Sprintf("i%d", s.idSeq)
}

// Hydrate installs the base snapshot root (placeholder-compatible DirEntry
// JSON). Idempotent; the root item has the fixed ID RootID. manifestTime is
// manifestID's own StartTime — see metaBaseManifestTime.
//
// The root's Type is taken from the DirEntry itself, not hardcoded to
// directory: kopia allows snapshotting a single file (prompts/061), and a
// mismatched rec.Type here is exactly what made Manager.Read wrongly reject
// reading such a root ("read--4: kfp_read failed with -4",
// session.ReadErrNotFile — that check trusts rec.Type, which this used to
// force to "d" unconditionally). An empty/unrecognized Type in the JSON
// (shouldn't happen for a real manifest) falls back to directory, matching
// the old unconditional behavior.
//
// fallbackName names the root when the DirEntry has no name (prompts/105).
// The kopia uploader always names a manifest's root after the source path's
// basename, but the field is optional and other tools (declutter) omit it.
// An empty root name makes FileProvider abort the extension
// (__FILEPROVIDER_BAD_ITEM_MISSING_FILENAME__), so the root never gets one:
// fallbackName, or RootID if that is empty too.
func (s *Store) Hydrate(rootDirEntryJSON []byte, fallbackName, manifestID string, manifestTime time.Time) error {
	var de struct {
		Name string             `json:"name"`
		Type snapshot.EntryType `json:"type"`
	}

	if err := json.Unmarshal(rootDirEntryJSON, &de); err != nil {
		return errors.Wrap(err, "decoding root DirEntry")
	}

	rootType := de.Type
	if rootType == "" {
		rootType = snapshot.EntryTypeDirectory
	}

	if de.Name == "" {
		de.Name = fallbackName
	}

	if de.Name == "" {
		de.Name = RootID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(RootID)
	if !ok {
		rec = Record{ID: RootID, Type: string(rootType)}
	}

	rec.Name = de.Name
	rec.Base = append(json.RawMessage(nil), rootDirEntryJSON...)
	rec.BaseParentID = ""
	rec.ParentID = ""

	s.putRecordLocked(&rec)
	s.setMetaLocked("baseManifest", manifestID)
	s.setMetaLocked(metaBaseManifestTime, manifestTime.UTC().Format(time.RFC3339Nano))

	return nil
}

// SetMeta stores a metadata key (sync anchor, base manifest, …).
func (s *Store) SetMeta(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setMetaLocked(key, value)
}

// SetMetas stores several metadata keys at once. They are queued under one
// lock, so the drain writes them in the same bbolt transaction.
func (s *Store) SetMetas(kv map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, v := range kv {
		s.setMetaLocked(k, v)
	}
}

// GetMeta reads a metadata key.
func (s *Store) GetMeta(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.meta[key]
}

// SetBaseManifestTime persists t as the StartTime of the snapshot manifest
// currently recorded as baseManifest — see metaBaseManifestTime. Called by
// gokopiafp.Rebase after a successful rebase (CommitSnapshot and Hydrate set
// it directly, holding the lock already).
func (s *Store) SetBaseManifestTime(t time.Time) {
	s.SetMeta(metaBaseManifestTime, t.UTC().Format(time.RFC3339Nano))
}

// BaseManifestTime returns baseManifest's own StartTime. ok is false only for
// a store that predates metaBaseManifestTime (baseManifest already set, no
// matching time yet) — the next Hydrate/CommitSnapshot/Rebase populates it.
func (s *Store) BaseManifestTime() (time.Time, bool) {
	raw := s.GetMeta(metaBaseManifestTime)
	if raw == "" {
		return time.Time{}, false
	}

	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}

	return t, true
}

// PackageTypeXattr is the private xattr that carries Record.PackageType in a
// snapshot, on the package's own directory, so a package stays a package
// when its record is faulted in again, e.g. after a remount (prompts/110,
// prompts/112). It is never reported to fileproviderd or written to disk.
const PackageTypeXattr = "org.liqui.kopiabrowser.packageType"

// dirEntryHead is the part of a kopia DirEntry the store reads itself.
type dirEntryHead struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Attrs *struct {
		Xattrs map[string][]byte `json:"x"`
	} `json:"attrs"`
}

func decodeDirEntryHead(dirEntryJSON []byte) (dirEntryHead, error) {
	var de dirEntryHead

	if err := json.Unmarshal(dirEntryJSON, &de); err != nil {
		return de, errors.Wrap(err, "decoding DirEntry")
	}

	if de.Name == "" {
		return de, errors.New("DirEntry has no name")
	}

	return de, nil
}

// packageType is the package mark the snapshot recorded or, for a directory
// without one, the package type its extension declares (prompts/182,
// packagetype.go); "" for an ordinary directory or a non-directory.
func (de dirEntryHead) packageType() string {
	if de.Type != "d" {
		return ""
	}

	if de.Attrs != nil {
		if t := de.Attrs.Xattrs[PackageTypeXattr]; len(t) > 0 {
			return string(t)
		}
	}

	return packageTypeByName(de.Name)
}

// Register ensures a record exists for the base snapshot entry (placeholder
// JSON) under parentID and returns its item ID. Called during enumeration;
// registering an already-known (parent, name) returns the existing ID.
func (s *Store) Register(parentID string, dirEntryJSON []byte) (string, error) {
	de, err := decodeDirEntryHead(dirEntryJSON)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requireParentLocked(parentID); err != nil {
		return "", err
	}

	if id, ok := s.childIDLocked(parentID, de.Name); ok {
		return id, nil
	}

	rec := &Record{
		ID:           s.nextIDLocked(),
		ParentID:     parentID,
		Name:         de.Name,
		Type:         de.Type,
		Base:         append(json.RawMessage(nil), dirEntryJSON...),
		BaseParentID: parentID,
		PackageType:  de.packageType(),
	}

	s.putRecordLocked(rec)
	s.setChildLocked(parentID, de.Name, rec.ID)

	return rec.ID, nil
}

// Graft creates a record for a DirEntry whose content already durably exists
// in the repository (referenced by ObjectID) but whose PLACEMENT at
// (parentID, decoded name) has never appeared in THIS store's own base
// snapshot — the put-back case (session/putback.go opPutBackAccept). It must
// not be confused with Register, which lazily faults in a child that IS
// already part of the current base snapshot at exactly this placement:
// Register unconditionally sets BaseParentID to the placement it's
// registering at, which is correct for a real base child but would make a
// grafted record indistinguishable from "already here all along" —
// Record.Modified() would report false forever, silently excluding it from
// modified/DirtyCount tracking, the next snapshot's upload log, and
// eviction-relevant bookkeeping (prompts/069).
//
// Graft instead produces a record shaped like design.md §5.2's
// "Moved/renamed": Base is set (so the uploader's HasDirEntryOrNil
// short-circuit still reuses the object by reference — no re-hash, no
// re-upload of content, verified by TestSnapshotReusesGraftedSubtreeByObjectID's
// Register+Rename equivalent), but BaseParentID is deliberately left empty —
// never a real store item ID — so ParentID != BaseParentID and Modified()
// reports true until the destination's next real snapshot actually captures
// this placement. Delete() special-cases this empty-BaseParentID sentinel
// (rather than the ordinary "mask the base location" tombstone path) since
// there is no real prior placement in this store to mask.
func (s *Store) Graft(parentID string, dirEntryJSON []byte) (string, error) {
	de, err := decodeDirEntryHead(dirEntryJSON)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requireParentLocked(parentID); err != nil {
		return "", err
	}

	if _, ok := s.childIDLocked(parentID, de.Name); ok {
		return "", errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", de.Name, parentID)
	}

	rec := &Record{
		ID:       s.nextIDLocked(),
		ParentID: parentID,
		Name:     de.Name,
		Type:     de.Type,
		Base:     append(json.RawMessage(nil), dirEntryJSON...),
		// BaseParentID intentionally left empty: see the doc comment above.
		PackageType: de.packageType(),
	}

	s.putRecordLocked(rec)
	s.setChildLocked(parentID, de.Name, rec.ID)

	return rec.ID, nil
}

// CreateFile creates a new local file under parentID with the given content.
// The content is durable in the delta area before the metadata is visible.
func (s *Store) CreateFile(parentID, name string, content io.Reader, mode os.FileMode, modTime time.Time) (string, error) {
	s.mu.Lock()

	if err := s.requireParentLocked(parentID); err != nil {
		s.mu.Unlock()
		return "", err
	}

	if _, ok := s.childIDLocked(parentID, name); ok {
		s.mu.Unlock()
		return "", errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", name, parentID)
	}

	rec := &Record{
		ID:         s.nextIDLocked(),
		ParentID:   parentID,
		Name:       name,
		Type:       string(snapshot.EntryTypeFile),
		Mode:       uint32(mode.Perm()),
		ModTime:    modTime.UTC(),
		Generation: 1,
	}

	s.mu.Unlock()

	contentFile, size, err := s.writeContent(rec.ID, rec.Generation, content)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.childIDLocked(parentID, name); ok {
		os.Remove(filepath.Join(s.deltaDir, contentFile)) //nolint:errcheck
		return "", errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", name, parentID)
	}

	rec.Dirty = true
	rec.ContentFile = contentFile
	rec.Size = size
	s.putRecordLocked(rec)
	s.setChildLocked(parentID, name, rec.ID)

	return rec.ID, nil
}

// CreateSymlink creates a new local symlink under parentID pointing at
// target. Unlike CreateFile, the target string is stored directly on the
// record — no delta-dir content file, since a symlink has no byte content to
// stage (gokopiafp.overlay's dirtySymlink serves it straight from
// rec.SymlinkTarget).
func (s *Store) CreateSymlink(parentID, name, target string, modTime time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requireParentLocked(parentID); err != nil {
		return "", err
	}

	if _, ok := s.childIDLocked(parentID, name); ok {
		return "", errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", name, parentID)
	}

	rec := &Record{
		ID:            s.nextIDLocked(),
		ParentID:      parentID,
		Name:          name,
		Type:          string(snapshot.EntryTypeSymlink),
		ModTime:       modTime.UTC(),
		SymlinkTarget: target,
	}

	s.putRecordLocked(rec)
	s.setChildLocked(parentID, name, rec.ID)

	return rec.ID, nil
}

// CreateDir creates a new local directory under parentID.
func (s *Store) CreateDir(parentID, name string, mode os.FileMode, modTime time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requireParentLocked(parentID); err != nil {
		return "", err
	}

	if _, ok := s.childIDLocked(parentID, name); ok {
		return "", errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", name, parentID)
	}

	rec := &Record{
		ID:       s.nextIDLocked(),
		ParentID: parentID,
		Name:     name,
		Type:     string(snapshot.EntryTypeDirectory),
		Mode:     uint32(mode.Perm()),
		ModTime:  modTime.UTC(),
	}

	s.putRecordLocked(rec)
	s.setChildLocked(parentID, name, rec.ID)

	return rec.ID, nil
}

// MarkPackage flags directory itemID as a package of the given UTType and
// bumps its generation, which is the package's content version: its children
// are invisible to fileproviderd, so a change inside the package is only
// visible as a new version of the package item itself.
func (s *Store) MarkPackage(itemID, contentType string, modTime time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)

	switch {
	case !ok || rec.Tombstone:
		return errors.Errorf("unknown item %q", itemID)
	case rec.Type != string(snapshot.EntryTypeDirectory):
		return errors.Errorf("item %q is not a directory", itemID)
	}

	rec.PackageType = contentType
	rec.Generation++
	rec.ModTime = modTime.UTC()
	s.putRecordLocked(&rec)

	return nil
}

func (s *Store) writeContent(itemID string, gen uint64, content io.Reader) (string, int64, error) {
	name := contentName(itemID, gen)
	path := filepath.Join(s.deltaDir, name)

	if src, ok := content.(*os.File); ok {
		size, cloned, err := cloneContent(src, path)
		if err != nil {
			return "", 0, err
		}

		if cloned {
			return name, size, nil
		}
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, errors.Wrap(err, "creating delta content")
	}

	size, err := io.Copy(f, content)
	if err != nil {
		f.Close() //nolint:errcheck
		return "", 0, errors.Wrap(err, "writing delta content")
	}

	if err := f.Sync(); err != nil {
		f.Close() //nolint:errcheck
		return "", 0, errors.Wrap(err, "syncing delta content")
	}

	if err := f.Close(); err != nil {
		return "", 0, errors.Wrap(err, "closing delta content")
	}

	return name, size, nil
}

// cloneContent makes dst an APFS clone of the regular file src, read from
// its start, so new content costs no copy whatever its size (prompts/181:
// a running VM's disk image was copied whole on every modify). The clone
// gets what a copy would have: mode 0600, no xattrs, and it is synced.
// cloned is false, with no error, when src can't be cloned (not a regular
// file, not at offset 0, another volume, a filesystem without clones); the
// caller then copies.
func cloneContent(src *os.File, dst string) (size int64, cloned bool, err error) {
	fi, err := src.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false, nil //nolint:nilerr // the copy reports a real read error
	}

	if off, serr := src.Seek(0, io.SeekCurrent); serr != nil || off != 0 {
		return 0, false, nil //nolint:nilerr // the copy reads from where src is
	}

	os.Remove(dst) //nolint:errcheck // a generation left by a crash; the copy truncated it

	if err := unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dst, unix.CLONE_NOFOLLOW|unix.CLONE_NOOWNERCOPY); err != nil {
		return 0, false, nil //nolint:nilerr // ENOTSUP, EXDEV and the like: copy instead
	}

	ok := false
	defer func() {
		if !ok {
			os.Remove(dst) //nolint:errcheck
		}
	}()

	stripXattrs(dst)

	f, err := os.OpenFile(dst, os.O_RDWR, 0)
	if err != nil {
		return 0, false, errors.Wrap(err, "opening cloned delta content")
	}
	defer f.Close() //nolint:errcheck

	if err := f.Chmod(0o600); err != nil {
		return 0, false, errors.Wrap(err, "chmod cloned delta content")
	}

	if err := f.Sync(); err != nil {
		return 0, false, errors.Wrap(err, "syncing cloned delta content")
	}

	st, err := f.Stat()
	if err != nil {
		return 0, false, errors.Wrap(err, "stat cloned delta content")
	}

	ok = true

	return st.Size(), true, nil
}

// provenanceXattr is the kernel's own tag on every file a process creates;
// a copied delta file has it too, so a clone keeps it.
const provenanceXattr = "com.apple.provenance"

// stripXattrs removes, as far as it can, every listable xattr but
// provenanceXattr from p. The clone source is the staged contents
// FileProvider handed over, whose xattrs the record carries separately
// (SetMetadata); snapshots and the op layer take xattrs from the record,
// never from the delta file (overlay.go), so one left behind is harmless.
// It is best-effort: the sandboxed writer may not remove
// com.apple.quarantine (EPERM, seen on the host with a UTM bundle,
// prompts/181), and failing the write over that left a package
// half-imported.
func stripXattrs(p string) {
	sz, err := unix.Llistxattr(p, nil)
	if err != nil || sz == 0 {
		return
	}

	buf := make([]byte, sz)

	sz, err = unix.Llistxattr(p, buf)
	if err != nil {
		return
	}

	for _, n := range strings.Split(string(buf[:sz]), "\x00") {
		if n == "" || n == provenanceXattr {
			continue
		}

		removeXattr(p, n) //nolint:errcheck // best-effort, see above
	}
}

// removeXattr is unix.Lremovexattr; tests replace it to fail like the
// sandboxed writer does.
var removeXattr = unix.Lremovexattr

// UpdateContent replaces the item's content (marks it dirty). The content is
// durable in the delta area before the metadata mutation is applied.
func (s *Store) UpdateContent(itemID string, content io.Reader, modTime time.Time) error {
	s.mu.Lock()

	rec, ok := s.getLocked(itemID)

	switch {
	case !ok || rec.Tombstone:
		s.mu.Unlock()
		return errors.Errorf("unknown item %q", itemID)
	case rec.Type != string(snapshot.EntryTypeFile):
		s.mu.Unlock()
		return errors.Errorf("item %q is not a file", itemID)
	}

	gen := rec.Generation + 1
	oldContent := rec.ContentFile

	s.mu.Unlock()

	// content becomes durable before the metadata mutation is applied
	contentFile, size, err := s.writeContent(itemID, gen, content)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok = s.getLocked(itemID)
	if !ok {
		os.Remove(filepath.Join(s.deltaDir, contentFile)) //nolint:errcheck
		return errors.Errorf("item %q disappeared during update", itemID)
	}

	rec.Generation = gen
	rec.Dirty = true
	rec.ContentFile = contentFile
	rec.Size = size
	rec.ModTime = modTime.UTC()

	if !rec.MetaModTime.IsZero() {
		// The new content carries its own mtime (prompts/143).
		rec.MetaModTime = time.Time{}
		rec.MetaGeneration++

		if rec.Base != nil {
			rec.MetaModified = rec.MetaModified && rec.metaDiffersFromBase()
		}
	}

	s.putRecordLocked(&rec)

	if oldContent != "" && oldContent != contentFile {
		os.Remove(filepath.Join(s.deltaDir, oldContent)) //nolint:errcheck
	}

	return nil
}

// LinkContent hard-links item itemID's current delta content file to dst
// while holding the store lock, and returns the record whose content it
// linked. UpdateContent swaps the record to a newer generation and unlinks
// the old file under the same lock, so the file can't vanish between reading
// the record and linking it (prompts/166). The returned record may be newer
// than one the caller read earlier.
func (s *Store) LinkContent(itemID, dst string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.lookupLocked(itemID)
	if err != nil {
		return Record{}, err
	}

	switch {
	case rec.Tombstone:
		return Record{}, errors.Wrapf(ErrUnknownItem, "%q", itemID)
	case rec.Type != string(snapshot.EntryTypeFile) || rec.ContentFile == "":
		return Record{}, errors.Errorf("item %q has no delta content", itemID)
	}

	if err := os.Link(filepath.Join(s.deltaDir, rec.ContentFile), dst); err != nil {
		return Record{}, errors.Wrap(err, "linking delta content")
	}

	return rec, nil
}

// SetMetadata records a local change to the item's extended attributes
// (xattrs, replacing the whole set, when setXattrs) and/or permission bits
// (mode, when non-zero). Content is untouched, so no delta file is written. A
// base-backed record starts from its Base's metadata, so the part not being
// set keeps the Base's value; when the result equals the Base again the
// record stops being metadata-modified. Reports whether anything changed.
func (s *Store) SetMetadata(itemID string, xattrs map[string][]byte, setXattrs bool, mode uint32) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return false, errors.Errorf("unknown item %q", itemID)
	}

	curMode, curXattrs := rec.EffectiveMode(), rec.EffectiveXattrs()

	newMode, newXattrs := curMode, curXattrs

	if mode != 0 {
		newMode = mode & uint32(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky)
	}

	if setXattrs {
		newXattrs = cloneXattrs(xattrs)
	}

	if newMode == curMode && xattrsEqual(newXattrs, curXattrs) {
		return false, nil
	}

	rec.Mode = newMode
	rec.Xattrs = newXattrs
	rec.MetaGeneration++

	if rec.Base != nil {
		rec.MetaModified = rec.metaDiffersFromBase()
		if !rec.MetaModified {
			rec.Xattrs = nil

			if !rec.Dirty {
				rec.Mode = 0
			}
		}
	}

	s.putRecordLocked(&rec)

	return true, nil
}

// SetModTime records a modification time set on its own, without new
// content (`touch -t`, prompts/143). It is metadata, like SetMetadata: no
// delta file is written and the content version is unchanged, and the next
// commit writes the new date. A base-backed record set back to its Base's
// mtime stops overriding it. Reports whether anything changed.
func (s *Store) SetModTime(itemID string, modTime time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return false, errors.Errorf("unknown item %q", itemID)
	}

	modTime = modTime.UTC()

	if rec.EffectiveModTime().Equal(modTime) {
		return false, nil
	}

	if rec.Base != nil && !rec.MetaModified {
		// Becoming metadata-modified: Mode and Xattrs take over from the
		// Base (EffectiveMode, EffectiveXattrs), so they start as its.
		rec.Mode = rec.EffectiveMode()
		rec.Xattrs = cloneXattrs(rec.EffectiveXattrs())
	}

	rec.MetaModTime = modTime
	rec.MetaGeneration++

	if rec.Base != nil {
		if t, ok := rec.baseModTime(); ok && !rec.Dirty && t.Equal(modTime) {
			rec.MetaModTime = time.Time{}
		}

		rec.MetaModified = rec.metaDiffersFromBase()
		if !rec.MetaModified {
			rec.Xattrs = nil

			if !rec.Dirty {
				rec.Mode = 0
			}
		}
	}

	s.putRecordLocked(&rec)

	return true, nil
}

// SetDiskAttributes records the BSD flags and birth time read from disk for
// a record created locally (no Base), e.g. a file imported from a package
// (prompts/113). A base-backed record is refused: nothing locally changes
// those, and its Base already holds them.
func (s *Store) SetDiskAttributes(itemID string, flags uint32, birthTime int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)

	switch {
	case !ok || rec.Tombstone:
		return errors.Errorf("unknown item %q", itemID)
	case rec.Base != nil:
		return errors.Errorf("item %q is base-backed", itemID)
	case rec.BSDFlags == flags && rec.BirthTime == birthTime:
		return nil
	}

	rec.BSDFlags, rec.BirthTime = flags, birthTime
	rec.MetaGeneration++
	s.putRecordLocked(&rec)

	return nil
}

func cloneXattrs(x map[string][]byte) map[string][]byte {
	if len(x) == 0 {
		return nil
	}

	c := make(map[string][]byte, len(x))
	for k, v := range x {
		c[k] = bytes.Clone(v)
	}

	return c
}

func xattrsEqual(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}

	for k, v := range a {
		w, ok := b[k]
		if !ok || !bytes.Equal(v, w) {
			return false
		}
	}

	return true
}

// Delete removes an item: locally created records disappear; base-backed
// records become tombstones masking the base entry. Without recursive, a
// directory with any registered child is rejected (the caller is expected to
// have deleted children first). With recursive, every registered descendant
// is purged outright first (see purgeChildrenLocked) and itemID itself is
// then deleted exactly as in the childless case — the single tombstone
// planted for a base-backed itemID masks its whole base subtree, including
// any descendants that were never registered in the first place, so
// purgeChildrenLocked never needs to fault those in.
//
// An item the store doesn't hold (or holds only as a tombstone) fails with
// ErrUnknownItem.
func (s *Store) Delete(itemID string, recursive bool) error {
	_, err := s.DeletePurged(itemID, recursive)
	return err
}

// DeletePurged is Delete, also returning the IDs of the descendants a
// recursive delete purged, for the working-set change feed: deleteItem asks
// that "If the deletion is recursive the provider should take care of
// reporting the deletion of all the deleted items through the working set"
// (prompts/148, 121 item 10). itemID itself is not in the list, and neither
// is anything below a package directory, whose descendants fileproviderd
// never sees (design.md §5.2). The list assumes itemID itself is visible:
// a caller deleting inside a package (session/package.go) ignores it.
func (s *Store) DeletePurged(itemID string, recursive bool) ([]string, error) {
	if itemID == RootID {
		return nil, errors.WithStack(ErrDeleteRoot)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.lookupLocked(itemID)
	if err != nil && !errors.Is(err, ErrUnknownItem) {
		// Closed or unreadable: item.delete must not answer "already gone"
		// (prompts/152).
		return nil, err
	}

	if err != nil || rec.Tombstone {
		return nil, errors.Wrapf(ErrUnknownItem, "item %q", itemID)
	}

	var purged []string

	if kids := s.childrenOfLocked(itemID); len(kids) > 0 {
		if !recursive {
			return nil, errors.Wrapf(ErrHasChildren, "item %q has local children", itemID)
		}

		s.purgeChildrenLocked(itemID, rec.PackageType == "", &purged)
	}

	if rec.ContentFile != "" {
		os.Remove(filepath.Join(s.deltaDir, rec.ContentFile)) //nolint:errcheck
		rec.ContentFile = ""
	}

	s.removeChildLocked(rec.ParentID, rec.Name)

	if rec.Base == nil || rec.BaseParentID == "" {
		// No real prior placement in this store to mask: either a purely local
		// record (Base == nil), or a Graft (Base != nil but BaseParentID left
		// empty — prompts/069) deleted before its own first snapshot. Tombstoning
		// at BaseParentID "" would plant a permanent, un-clearable garbage
		// tombstone under a parent ID that names nothing.
		s.deleteRecordLocked(itemID)
		return purged, nil
	}

	// return to base placement and tombstone it there
	rec.ParentID = rec.BaseParentID
	rec.Name = rec.baseName()
	rec.Dirty = false
	rec.Tombstone = true
	rec.ParkedFrom = ""
	s.putRecordLocked(&rec)

	return purged, nil
}

// purgeChildrenLocked recursively removes every registered descendant of
// parentID outright: content released, records and child-index entries
// deleted, never tombstoned individually. That's safe (not a masking gap)
// because the caller plants one tombstone for parentID itself right after,
// which already masks parentID's entire base subtree — registered or not —
// from future enumeration and snapshots (prompts/design.md §5.2). Cost is
// O(registered descendants), never the live/unregistered base tree: a
// directory that was never enumerated simply has nothing here to purge.
//
// Each purged ID is appended to purged when visible is true. A package
// directory's own descendants are never visible (fileproviderd sees only the
// package), so visibility stops below one.
func (s *Store) purgeChildrenLocked(parentID string, visible bool, purged *[]string) {
	for name, childID := range s.childrenOfLocked(parentID) {
		child, ok := s.getLocked(childID)
		if !ok || child.Tombstone {
			continue
		}

		s.purgeChildrenLocked(childID, visible && child.PackageType == "", purged)

		if visible {
			*purged = append(*purged, childID)
		}

		if child.ContentFile != "" {
			os.Remove(filepath.Join(s.deltaDir, child.ContentFile)) //nolint:errcheck
		}

		s.removeChildLocked(parentID, name)
		s.deleteRecordLocked(childID)
	}
}

// ---------------------------------------------------------------- queries

// Lookup is Get with the reason for a miss: ErrUnknownItem (wrapped) when
// there is no such record, ErrClosed once Close has started, or the read
// error. Only ErrUnknownItem may be answered as not-found (prompts/152).
func (s *Store) Lookup(itemID string) (Record, error) {
	waitStart := time.Now()
	s.mu.Lock()
	s.recordLockWait(time.Since(waitStart))
	defer s.mu.Unlock()

	return s.lookupLocked(itemID)
}

// Err is ErrClosed once Close has started, else nil. A caller that built an
// answer from reads that can't report it (ChildrenOf) checks Err after: the
// flag never clears, so nil then means every earlier read saw an open store.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrClosed
	}

	return nil
}

// Get returns a copy of the record.
func (s *Store) Get(itemID string) (Record, bool) {
	waitStart := time.Now()
	s.mu.Lock()
	s.recordLockWait(time.Since(waitStart))
	defer s.mu.Unlock()

	return s.getLocked(itemID)
}

// ChildID resolves (parentID, name) to an item ID for non-tombstone records.
func (s *Store) ChildID(parentID, name string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.childIDLocked(parentID, name)
}

// childrenOfLocked merges the persisted children index with the pending
// overlay for one parent. Cost is O(children of parent + pending overlay).
func (s *Store) childrenOfLocked(parentID string) map[string]string {
	out := map[string]string{}
	prefix := []byte(parentID + "\x00")

	s.db.View(func(tx *bolt.Tx) error { //nolint:errcheck
		c := tx.Bucket(bucketChildren).Cursor()

		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			out[string(k[len(prefix):])] = string(v)
		}

		return nil
	})

	for key, p := range s.pendingChildren {
		pid, name, ok := strings.Cut(key, "\x00")
		if !ok || pid != parentID {
			continue
		}

		if p.removed {
			delete(out, name)
		} else {
			out[name] = p.itemID
		}
	}

	return out
}

// ChildrenOf returns copies of the live (non-tombstone) records under a
// parent that the store knows about.
func (s *Store) ChildrenOf(parentID string) []Record {
	waitStart := time.Now()
	s.mu.Lock()
	s.recordLockWait(time.Since(waitStart))
	defer s.mu.Unlock()

	ids := s.childrenOfLocked(parentID)
	out := make([]Record, 0, len(ids))

	for _, id := range ids {
		if rec, ok := s.getLocked(id); ok && !rec.Tombstone {
			out = append(out, rec)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

// SubtreeDirty reports whether itemID, or any live record registered under
// it, is Dirty: Created or content-modified, with local bytes that have not
// reached the repository yet. Tombstones are not counted. Cost is
// O(registered descendants).
func (s *Store) SubtreeDirty(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.subtreeDirtyLocked(itemID)
}

func (s *Store) subtreeDirtyLocked(itemID string) bool {
	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return false
	}

	if rec.Dirty {
		return true
	}

	for _, childID := range s.childrenOfLocked(itemID) {
		if s.subtreeDirtyLocked(childID) {
			return true
		}
	}

	return false
}

// SubtreeModified reports whether itemID, or any live record registered
// under it, changes the base snapshot (Record.Modified): Created or
// content-modified, metadata-modified, or moved/renamed. Pending tombstones
// below it are not counted. Rebase must not forget such a subtree when it
// vanishes upstream: that would lose the local edit (prompts/155: a record
// moved into a directory another client deleted). Cost is O(registered
// descendants).
func (s *Store) SubtreeModified(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.subtreeModifiedLocked(itemID)
}

func (s *Store) subtreeModifiedLocked(itemID string) bool {
	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return false
	}

	if rec.Modified() {
		return true
	}

	for _, childID := range s.childrenOfLocked(itemID) {
		if s.subtreeModifiedLocked(childID) {
			return true
		}
	}

	return false
}

// ModifiedRecords returns copies of every record that changes the base
// snapshot. Cost is O(delta), not O(store).
func (s *Store) ModifiedRecords() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]Record, 0, len(s.modified))

	for id := range s.modified {
		if rec, ok := s.getLocked(id); ok {
			out = append(out, rec)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out
}

// ItemIDsAfter returns up to limit item IDs greater than after, in byte
// order, including the pending overlay. Tombstones are included; callers
// filter. A short result (fewer than limit) means the walk is done. Used to
// page through every registered item (prompts/135). Cost is O(limit +
// pending overlay).
func (s *Store) ItemIDsAfter(after string, limit int) []string {
	if limit <= 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	seen := map[string]bool{}
	ids := make([]string, 0, limit)

	s.db.View(func(tx *bolt.Tx) error { //nolint:errcheck
		c := tx.Bucket(bucketItems).Cursor()

		k, _ := c.Seek([]byte(after))
		for ; k != nil && len(ids) < limit; k, _ = c.Next() {
			id := string(k)
			if id == after {
				continue
			}

			if p, ok := s.pendingRecords[id]; ok && p.deleted {
				continue
			}

			seen[id] = true
			ids = append(ids, id)
		}

		return nil
	})

	for id, p := range s.pendingRecords {
		if p.deleted || id <= after || seen[id] {
			continue
		}

		ids = append(ids, id)
	}

	sort.Strings(ids)

	if len(ids) > limit {
		ids = ids[:limit]
	}

	return ids
}

// TombstonesUnder lists tombstoned names under a parent.
func (s *Store) TombstonesUnder(parentID string) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	names := s.tombstonesUnderLocked(parentID)

	out := make(map[string]bool, len(names))
	for name := range names {
		out[name] = true
	}

	return out
}

// TombstoneManifestFor reports the manifest ID that first captured the
// deletion of parentID/name (empty if the delete is still pending, not yet
// captured by any commit) and the tombstoned item's own ID, if that name is
// currently tombstoned there. ok is false if the name isn't tombstoned at
// all. rebaseDir uses this as the input to its lineage descent check.
func (s *Store) TombstoneManifestFor(parentID, name string) (manifestID, itemID string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	itemID, ok = s.tombstoneIDLocked(parentID, name)
	if !ok {
		return "", "", false
	}

	rec, ok := s.getLocked(itemID)
	if !ok {
		return "", "", false
	}

	return rec.TombstoneManifest, itemID, true
}

// ClearTombstone removes the tombstone protecting parentID/name, once
// rebaseDir's lineage descent check has confirmed the name's reappearance
// upstream is a legitimate downstream recreation (not a stale second
// writer). This is the only place a confirmed tombstone is ever actually
// freed — releasing both the tombstone index entry and the underlying
// record, so a freshly-registered item can occupy the name going forward.
func (s *Store) ClearTombstone(parentID, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	itemID, ok := s.tombstoneIDLocked(parentID, name)
	if !ok {
		return nil
	}

	s.removeTombstoneLocked(parentID, name)
	s.deleteRecordLocked(itemID)

	return nil
}

// DirtyCount returns the number of records that modify the base snapshot.
func (s *Store) DirtyCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.modified)
}

// DirtyCountExcludingStuck is like DirtyCount but excludes records whose
// FirstCommitSkipAt is older than threshold — i.e. records that have failed
// to land in the uploaded tree at commit time for longer than any
// legitimate transient create/rename race would take
// (prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md).
// Intended for the session-open recovery check only: a permanently-stuck
// record should not re-arm the debounce timer on every relaunch. Manual and
// shutdown-triggered snapshots still pick stuck records up via the
// unfiltered ModifiedRecords/DirtyCount, so they can still recover if the
// underlying cause resolves on its own.
func (s *Store) DirtyCountExcludingStuck(threshold time.Duration, now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	n := 0

	for id := range s.modified {
		rec, ok := s.getLocked(id)
		if !ok {
			continue
		}

		if !rec.FirstCommitSkipAt.IsZero() && now.Sub(rec.FirstCommitSkipAt) > threshold {
			continue
		}

		n++
	}

	return n
}

// MarkCommitSkipped records that itemID failed to land in the just-uploaded
// tree at commit time, setting FirstCommitSkipAt the first time this
// happens for the record (a no-op on a repeat skip — the original timestamp
// is preserved). Returns the record's FirstCommitSkipAt after this call
// (useful for the caller to tell a first-time skip from a repeat, and to
// compute how long the record has been stuck) and whether itemID is a known
// record at all.
func (s *Store) MarkCommitSkipped(itemID string, at time.Time) (firstSkipAt time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok {
		return time.Time{}, false
	}

	if rec.FirstCommitSkipAt.IsZero() {
		rec.FirstCommitSkipAt = at
		s.putRecordLocked(&rec)
	}

	return rec.FirstCommitSkipAt, true
}

// ContentPath returns the absolute path of the dirty content, or "".
func (s *Store) ContentPath(rec *Record) string {
	if rec.ContentFile == "" {
		return ""
	}

	return filepath.Join(s.deltaDir, rec.ContentFile)
}

// DeltaDir returns the delta content directory.
func (s *Store) DeltaDir() string {
	return s.deltaDir
}

// AdvanceBase updates a clean, base-backed record's base DirEntry to a newer
// snapshot's version of the same path (used by Rebase to fast-forward the
// mutable top onto an externally-created snapshot). Placement is unchanged, so
// the record stays unmodified; a clean file's size/mtime/version derive from the
// base at read time, so replacing the base is all that's needed. Callers must
// not advance a dirty record — its local edits win (LWW).
func (s *Store) AdvanceBase(itemID string, baseJSON []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok {
		return errors.Errorf("AdvanceBase: unknown item %q", itemID)
	}

	advanceBaseLocked(&rec, baseJSON)
	rec.BaseParentID = rec.ParentID
	s.putRecordLocked(&rec)

	return nil
}

// advanceBaseLocked replaces rec's Base. A package's content version is
// pkg:<Generation> (its directory ObjectID only moves when it is
// committed), so when a rebase brings a different tree (another ObjectID)
// the generation is bumped, or fileproviderd keeps its old copy of the
// package (prompts/157, 120 I4). Any change inside a package changes the
// package's own ObjectID, so this covers descendants too.
func advanceBaseLocked(rec *Record, baseJSON []byte) {
	if rec.PackageType != "" && !bytes.Equal(baseObj(rec.Base), baseObj(baseJSON)) {
		rec.Generation++
	}

	rec.Base = append(json.RawMessage(nil), baseJSON...)
}

// AdvanceMovedBase is AdvanceBase for a Moved record (prompts/155): it
// replaces the Base with the newer snapshot's entry at the record's base
// placement and keeps BaseParentID, so the record stays at its local
// placement and stays Moved. baseJSON must carry the same name as the old
// Base (it is the upstream entry at that placement).
func (s *Store) AdvanceMovedBase(itemID string, baseJSON []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok {
		return errors.Errorf("AdvanceMovedBase: unknown item %q", itemID)
	}

	advanceBaseLocked(&rec, baseJSON)
	s.putRecordLocked(&rec)

	return nil
}

// MarkEnumerated records that itemID's directory listing was just fully
// materialized (every base child registered) at objectID, so a later
// dir.enumerate can skip a fresh repo ReadDir as long as the record's Base
// ObjectID still matches (prompts/005-dir-enumerate-cache.md). A no-op on an unknown
// itemID: a concurrent Forget racing an in-flight dir.enumerate/Rebase is not
// an error here. Does not affect Modified()/the modified bucket — this field
// is pure read-path bookkeeping, never something the uploader looks at.
func (s *Store) MarkEnumerated(itemID, objectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.lookupLocked(itemID)
	if err != nil {
		if errors.Is(err, ErrUnknownItem) {
			return nil
		}

		// Closed under a dir.enumerate: its listing can't be trusted
		// (prompts/152).
		return err
	}

	rec.EnumeratedObjectID = objectID
	s.putRecordLocked(&rec)

	return nil
}

// Forget removes a record and its child-index entry outright — used by Rebase
// for a clean, base-backed item that vanished from the source (as opposed to
// Delete, which tombstones a *local* deletion). Callers forget a subtree
// bottom-up. Releasing any stray delta content keeps the area tidy.
func (s *Store) Forget(itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok {
		return nil
	}

	if rec.ContentFile != "" {
		os.Remove(filepath.Join(s.deltaDir, rec.ContentFile)) //nolint:errcheck
	}

	s.removeChildLocked(rec.ParentID, rec.Name)
	s.deleteRecordLocked(itemID)

	return nil
}

// CommitSnapshot atomically applies post-snapshot state: every item in
// updates gets a fresh base DirEntry and its placement becomes the new base
// placement; tombstones are dropped; delta content is released; the base
// manifest advances. captured maps each item to the generation this snapshot
// actually uploaded (from the frozen overlay); an item whose current generation
// is newer was edited locally while the upload was in flight, so it is left
// dirty for the next snapshot rather than being marked clean — its newer content
// must not be discarded (design §5.2, perf-improvement #3). capturedMeta does
// the same for local metadata (Record.MetaGeneration, prompts/112). manifestTime is
// manifestID's own StartTime, persisted alongside it — see
// metaBaseManifestTime.
func (s *Store) CommitSnapshot(updates map[string]json.RawMessage, captured, capturedMeta map[string]uint64, manifestID string, manifestTime time.Time) error {
	return s.CommitSnapshotKeeping(updates, captured, capturedMeta, manifestID, manifestTime, nil)
}

// CommitSnapshotKeeping is CommitSnapshot leaving the records in keep
// modified: they weren't in the upload (prompts/181, held at their committed
// version), so a tombstone among them isn't captured by manifestID either.
func (s *Store) CommitSnapshotKeeping(updates map[string]json.RawMessage, captured, capturedMeta map[string]uint64, manifestID string, manifestTime time.Time, keep map[string]bool) error {
	s.mu.Lock()

	var released []string // delta basenames to unlink after the lock is dropped

	for id, baseJSON := range updates {
		rec, ok := s.getLocked(id)
		if !ok {
			s.mu.Unlock()
			return errors.Errorf("CommitSnapshot: unknown item %q", id)
		}

		hadLocalMetadata := rec.LocalMetadata()

		rec.Base = append(json.RawMessage(nil), baseJSON...)
		rec.BaseParentID = rec.ParentID

		// Landing here means the record WAS found among its parent's uploaded
		// siblings this round (prompts/088) — clear any stuck-skip tracking
		// regardless of whether it's kept dirty below for a legitimate newer
		// edit; the specific "not found among siblings" problem is resolved.
		rec.FirstCommitSkipAt = time.Time{}

		// Local metadata (prompts/112) folds into the new Base the same way
		// content does: the uploaded entry carries it, so the override is no
		// longer needed — unless it changed again while the upload ran
		// (capturedMeta holds the MetaGeneration the overlay saw), in which
		// case it stays as an override of the new Base for the next snapshot.
		rec.MetaModified = hadLocalMetadata && rec.MetaGeneration > capturedMeta[id]

		if !rec.MetaModified {
			rec.Xattrs = nil
			rec.BSDFlags, rec.BirthTime = 0, 0
			rec.MetaModTime = time.Time{}
		}

		if rec.Dirty && rec.Generation > captured[id] {
			// Edited locally while this snapshot was uploading: the newer
			// generation was not part of it. Keep it dirty so the next snapshot
			// captures the newer content — do not clear it or release the newer
			// delta file. (The captured generation's delta file was already
			// superseded by that edit; its content lived in the snapshot staging
			// area, which the caller removes.)
			s.putRecordLocked(&rec)

			continue
		}

		if rec.Dirty && rec.Type == string(snapshot.EntryTypeFile) {
			// The uploaded bytes are the ones fileproviderd already holds
			// under this version; keep it (prompts/050).
			rec.ContentVersion = LocalContentVersion(rec.Generation)
			rec.ContentVersionObj = baseObj(baseJSON)
		}

		rec.Dirty = false

		if !rec.MetaModified {
			rec.Mode = 0 // the new Base holds it (see EffectiveMode)
		}

		if rec.ContentFile != "" {
			released = append(released, rec.ContentFile)
			rec.ContentFile = ""
		}

		s.putRecordLocked(&rec)
	}

	// Every tombstone still in s.modified was excluded from this upload's
	// overlay this round (overlay.go's TombstonesUnder masking), so this
	// commit's manifestID is the first (or a later, still-unconfirmed) one to
	// capture its deletion. Record that instead of deleting the record
	// outright: prompts/047's lineage descent check (rebaseDir) needs it kept
	// around, indexed in bucketTombstones, to tell a legitimate downstream
	// recreation of the name apart from a stale second writer's manifest that
	// never saw the delete. Modified() excludes a captured tombstone once
	// TombstoneManifest is set, so this doesn't leave DirtyCount permanently
	// nonzero.
	for _, id := range sortedKeys(s.modified) {
		if keep[id] {
			continue
		}

		rec, ok := s.getLocked(id)
		if !ok {
			continue
		}

		if rec.Tombstone && rec.TombstoneManifest == "" {
			rec.TombstoneManifest = manifestID
			s.putRecordLocked(&rec)
		}
	}

	s.setMetaLocked("baseManifest", manifestID)
	s.setMetaLocked(metaBaseManifestTime, manifestTime.UTC().Format(time.RFC3339Nano))

	s.mu.Unlock()

	// Unlink released delta content only after the records that dereferenced it
	// are updated (KV may lag, never lead — §5.1), and outside the store lock so
	// a large post-snapshot GC never blocks FileProvider-facing store access
	// (design §5.2 lock discipline). A crash between the update and the unlink
	// leaves a leftover delta file whose record is already clean at that
	// generation; the open-time reconcile pass drops it rather than resurrecting
	// the edit.
	for _, name := range released {
		os.Remove(filepath.Join(s.deltaDir, name)) //nolint:errcheck
	}

	return nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

// SetRemoveXattrForTest replaces the xattr remover cloneContent uses and
// returns a function that restores it. For tests in other packages that
// need it to fail like the sandboxed writer does (prompts/181).
func SetRemoveXattrForTest(f func(path, name string) error) (restore func()) {
	orig := removeXattr
	removeXattr = f

	return func() { removeXattr = orig }
}
