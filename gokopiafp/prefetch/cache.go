package prefetch

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/pkg/errors"
	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// Defaults per prompts/018-prefetch-cache.md.
const (
	DefaultWindow              = 64 << 20 // 64 MiB
	DefaultMaxFiles            = 64       // resident sparse files, LRU-evicted over this
	DefaultMaxConcurrentGrowth = 8        // fileproviderd runs 8 fetchContents at once (prompts/128)
	DefaultGrowReaders         = 4        // chunk reads in flight per growth (prompts/128)

	growChunk = 4 << 20 // matches DomainSession.read's Swift-side chunk size
)

// Byte cap (prompts/132). The cache holds at most
//
//	min(MaxBytes, max(2*window, (free + cached) / FreeSpaceDivisor))
//
// bytes, where free is the volume's available space (statfs f_bavail) and
// cached is what the cache already holds. Counting the cache's own bytes
// keeps the cap from shrinking just because the cache filled the disk it
// measures. The 2*window floor keeps one sequential reader's read-ahead
// alive under disk pressure; without it every growth would be dropped and
// fetched again. Free space is read once per growth step: one statfs call
// next to a repository read of up to a window.
const (
	DefaultMaxBytes  = 2 << 30 // 2 GiB
	FreeSpaceDivisor = 10      // 10% of (free + cached)
)

// FreeSpaceFunc reports the bytes available on the volume holding dir.
// Injectable for tests.
type FreeSpaceFunc func(dir string) (int64, error)

// StatfsFree is the default FreeSpaceFunc.
func StatfsFree(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, errors.Wrap(err, "statfs")
	}

	return int64(st.Bavail) * int64(st.Bsize), nil //nolint:gosec
}

// Options configures OpenOptions. Zero fields take the Default* values; a
// nil FreeSpace means StatfsFree.
type Options struct {
	Window              int64
	MaxFiles            int
	MaxConcurrentGrowth int
	GrowReaders         int
	MaxBytes            int64
	FreeSpace           FreeSpaceFunc
	// ReplyChunk and ReplyGrowth are ReplyRange's sizes (prompts/187).
	// Zero means DefaultReplyChunk and DefaultReplyGrowth. Tests shrink them.
	ReplyChunk  int64
	ReplyGrowth int64
}

var (
	bucketPrefetch = []byte("prefetch")
	// bucketHeld: per item, the ranges reported to fileproviderd by partial
	// fetches (prompts/187). Separate from bucketPrefetch, which is the
	// cache's own bytes: dropping those must never forget what
	// fileproviderd holds.
	bucketHeld = []byte("held")
)

// Reader is the minimal repository-read seam this package depends on —
// satisfied by the session's repoBackend / *gokopiafp.Repo — so a growth
// step reads content through the exact same path a direct fetch would.
type Reader interface {
	ReadFile(ctx context.Context, deJSON []byte, offset int64, buf []byte) (int, error)
}

// FileOpener is an optional Reader extension (*gokopiafp.Repo has it). With
// it, a growth opens the file's object once per chunk reader instead of once
// per chunk, and keeps GrowReaders chunk reads in flight (prompts/128).
type FileOpener interface {
	OpenFile(ctx context.Context, deJSON []byte) (io.ReadSeekCloser, error)
}

type persistedEntry struct {
	ObjectID string   `json:"objectID"`
	Regions  []Region `json:"regions"`
}

// heldEntry is what fileproviderd holds of an item's content, as far as we
// know: the merged union of every range reported for it (prompts/187).
// ObjectID names the content it belongs to: a new ObjectID is a new
// content version, which fileproviderd materializes into a new file.
type heldEntry struct {
	ObjectID string   `json:"objectID"`
	Size     int64    `json:"size"`
	Ranges   []Region `json:"ranges"`
}

// partial reports whether fileproviderd holds some but not all of the file.
func (h *heldEntry) partial() bool {
	if h == nil || len(h.Ranges) == 0 {
		return false
	}

	return !(len(h.Ranges) == 1 && h.Ranges[0].Start == 0 && h.Ranges[0].End >= h.Size)
}

// entry is one item's prefetch state. lock serializes every Ensure call for
// this item (fast-path check and any growth it triggers), which keeps the
// implementation simple — different items still proceed fully in parallel —
// at the cost of not letting two concurrent requests for the *same* item
// grow different regions simultaneously. FileProvider requests for one item
// are effectively sequential in practice, so this doesn't cost much.
//
// bytes (the sum of region widths) and busy are guarded by Cache.mu, not
// lock. busy counts Ensure calls between getOrCreate and release. A busy
// entry is never evicted by the caps, so its file can't vanish under a
// growth or under the clone into a caller's destPath.
type entry struct {
	objectID string
	regions  []Region
	lock     sync.Mutex

	bytes int64
	busy  int
	// dropOnRelease: Evict was asked while the entry was busy (prompts/179).
	// The last release drops it, after the download and its clone.
	dropOnRelease bool
}

// Cache is the directory-of-sparse-files prefetch cache for one domain.
type Cache struct {
	dir       string
	db        *bolt.DB
	window    int64
	maxFiles  int
	maxBytes  int64
	freeSpace FreeSpaceFunc
	growSem   chan struct{}
	readers   int // GrowReaders
	rec       *stats.Recorder

	// noReadAhead: fetch only the bytes asked for, not a window around
	// them (prompts/191: on a cellular, hotspot or Low Data Mode network).
	noReadAhead atomic.Bool

	replyChunk  int64
	replyGrowth int64

	mu       sync.Mutex
	entries  map[string]*entry
	lru      *list.List
	lruElem  map[string]*list.Element
	bytes    int64 // sum of entry.bytes
	reserved int64 // bytes of growths in flight, not yet in bytes
	byteCap  int64 // cap from the latest free-space reading
	// held (prompts/187) outlives entries: an entry's bytes can be dropped
	// while fileproviderd still holds ranges of the file.
	held map[string]*heldEntry
}

// Open opens (creating if necessary) the cache in dir. window/maxFiles/
// maxConcurrentGrowth fall back to the Default* constants when <= 0. The
// byte cap takes its defaults. rec may be nil.
func Open(dir string, window int64, maxFiles, maxConcurrentGrowth int, rec *stats.Recorder) (*Cache, error) {
	return OpenOptions(dir, Options{Window: window, MaxFiles: maxFiles, MaxConcurrentGrowth: maxConcurrentGrowth}, rec)
}

// OpenOptions is Open with the byte cap's knobs exposed (prompts/132).
func OpenOptions(dir string, o Options, rec *stats.Recorder) (*Cache, error) {
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}

	if o.MaxFiles <= 0 {
		o.MaxFiles = DefaultMaxFiles
	}

	if o.MaxConcurrentGrowth <= 0 {
		o.MaxConcurrentGrowth = DefaultMaxConcurrentGrowth
	}
	if o.GrowReaders <= 0 {
		o.GrowReaders = DefaultGrowReaders
	}

	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}

	if o.FreeSpace == nil {
		o.FreeSpace = StatfsFree
	}

	if o.ReplyChunk <= 0 {
		o.ReplyChunk = DefaultReplyChunk
	}

	if o.ReplyGrowth <= 0 {
		o.ReplyGrowth = DefaultReplyGrowth
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.Wrap(err, "creating prefetch dir")
	}

	db, err := bolt.Open(filepath.Join(dir, "prefetch.bbolt"), 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "opening prefetch bbolt")
	}

	c := &Cache{
		dir:         dir,
		db:          db,
		window:      o.Window,
		maxFiles:    o.MaxFiles,
		maxBytes:    o.MaxBytes,
		freeSpace:   o.FreeSpace,
		growSem:     make(chan struct{}, o.MaxConcurrentGrowth),
		readers:     o.GrowReaders,
		rec:         rec,
		replyChunk:  o.ReplyChunk,
		replyGrowth: o.ReplyGrowth,
		held:        map[string]*heldEntry{},
		entries:     map[string]*entry{},
		lru:         list.New(),
		lruElem:     map[string]*list.Element{},
	}

	if err := c.load(); err != nil {
		db.Close() //nolint:errcheck
		return nil, err
	}

	c.reconcile()

	// A cache left by an older build, or by a fuller disk, can already be
	// over the cap: trim it now rather than at the first growth.
	free, ferr := c.freeSpace(c.dir)

	c.mu.Lock()
	c.byteCap = c.byteCapLocked(free, ferr)
	c.trimLocked("")
	c.mu.Unlock()

	return c, nil
}

func (c *Cache) load() error {
	return c.db.Update(func(tx *bolt.Tx) error {
		hb, err := tx.CreateBucketIfNotExists(bucketHeld)
		if err != nil {
			return errors.Wrap(err, "creating held bucket")
		}

		if err := hb.ForEach(func(k, v []byte) error {
			var h heldEntry
			if json.Unmarshal(v, &h) == nil {
				c.held[string(k)] = &h
			}
			// A corrupt row is skipped. Forgetting held ranges risks a
			// rejected reply, but failing Open would lose the whole cache.
			return nil
		}); err != nil {
			return err
		}

		b, err := tx.CreateBucketIfNotExists(bucketPrefetch)
		if err != nil {
			return errors.Wrap(err, "creating prefetch bucket")
		}

		return b.ForEach(func(k, v []byte) error {
			var pe persistedEntry
			if err := json.Unmarshal(v, &pe); err != nil {
				return nil // skip a corrupt row rather than fail Open
			}

			id := string(k)
			e := &entry{objectID: pe.ObjectID, regions: pe.Regions}
			c.entries[id] = e
			c.setBytesLocked(e, regionBytes(e.regions))
			c.lruElem[id] = c.lru.PushBack(id)

			return nil
		})
	})
}

// reconcile trims bookkeeping for any entry whose sparse file went missing
// or shrank underneath it (crash between a growth write and the region-list
// persist) — same caution as store.Store's delta-content reconcile
// (prompts/design.md §5.1), simplified: this checks the file's size against the
// furthest recorded region rather than verifying actual sparse-extent holes
// (no portable Go stdlib primitive for that), so it catches truncation but
// not a file that was zeroed-but-not-shrunk. Cost is O(resident files),
// bounded by maxFiles.
func (c *Cache) reconcile() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for id, e := range c.entries {
		e.lock.Lock()

		fi, err := os.Stat(c.pathForLocked(id))

		furthest := int64(0)
		for _, r := range e.regions {
			furthest = max64(furthest, r.End)
		}

		if err != nil || fi.Size() < furthest {
			e.regions = nil
			c.setBytesLocked(e, 0)
			c.persistLocked(id, e)
			c.rec.Record(stats.PrefetchEvent{Item: id, Op: "reconcile-reset"})
		}

		e.lock.Unlock()
	}
}

// regionBytes is an entry's resident size. Its regions don't overlap.
func regionBytes(rs []Region) int64 {
	n := int64(0)
	for _, r := range rs {
		n += r.Width()
	}

	return n
}

// byteCapLocked computes the byte cap from a free-space reading (see the
// DefaultMaxBytes comment). A failed reading falls back to maxBytes.
func (c *Cache) byteCapLocked(free int64, ferr error) int64 {
	if ferr != nil {
		return c.maxBytes
	}

	share := (free + c.bytes) / FreeSpaceDivisor
	if floor := 2 * c.window; share < floor {
		share = floor
	}

	if share < c.maxBytes {
		return share
	}

	return c.maxBytes
}

// setBytesLocked records e's new resident size.
func (c *Cache) setBytesLocked(e *entry, n int64) {
	c.bytes += n - e.bytes
	e.bytes = n
}

// trimLocked LRU-evicts whole entries until the cache is under both the
// file-count cap and the byte cap. It skips busy entries and keep. When only
// those are left, the cache stays over the cap until they're released.
func (c *Cache) trimLocked(keep string) {
	for el := c.lru.Front(); el != nil && c.overLocked(); {
		next := el.Next()

		id, _ := el.Value.(string)
		if e := c.entries[id]; id != keep && e.busy == 0 && !c.pinnedLocked(id, e) {
			c.dropLocked(id, "evict")
		}

		el = next
	}
}

// pinnedLocked reports whether e's bytes must stay (prompts/187):
// fileproviderd holds part of the file, so the next partial reply has to
// cover those ranges again with real bytes. Dropping them would make a
// sequential reader of a file bigger than the cap re-download its whole run
// on every step. The caps skip a pinned entry; Evict still drops it.
func (c *Cache) pinnedLocked(id string, e *entry) bool {
	h := c.held[id]

	return h != nil && h.ObjectID == e.objectID && h.partial()
}

func (c *Cache) overLocked() bool {
	return len(c.entries) > c.maxFiles || c.bytes+c.reserved > c.byteCap
}

// dropLocked removes an entry, its sparse file and its bbolt row.
func (c *Cache) dropLocked(id, op string) {
	if el, ok := c.lruElem[id]; ok {
		c.lru.Remove(el)
		delete(c.lruElem, id)
	}

	if e, ok := c.entries[id]; ok {
		c.bytes -= e.bytes
		delete(c.entries, id)
	}

	os.Remove(c.pathForLocked(id)) //nolint:errcheck

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketPrefetch).Delete([]byte(id))
	})

	c.rec.Record(stats.PrefetchEvent{Item: id, Op: op})
}

func (c *Cache) pathForLocked(itemID string) string {
	return filepath.Join(c.dir, itemID)
}

// PathFor returns the sparse cache file path for an item (exists once
// Ensure has been called for it at least once).
func (c *Cache) PathFor(itemID string) string {
	return c.pathForLocked(itemID)
}

// getOrCreate returns the entry for itemID, marked busy; the caller must
// release it. A new item can put the cache over its file-count cap, so the
// least-recently-used idle entry is evicted then.
func (c *Cache) getOrCreate(itemID, objectID string) *entry {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e, ok := c.entries[itemID]; ok {
		c.lru.MoveToBack(c.lruElem[itemID])
		e.busy++
		// A new request after an Evict wants the content again (prompts/179).
		e.dropOnRelease = false

		return e
	}

	e := &entry{objectID: objectID, busy: 1}
	c.entries[itemID] = e
	c.lruElem[itemID] = c.lru.PushBack(itemID)

	c.trimLocked(itemID)

	return e
}

// release ends one Ensure's hold on e and trims the cache to its caps.
//
// served says the caller already has its bytes (a clone in destPath). Then
// an entry that alone is larger than the byte cap is dropped at once:
// served but not retained, instead of flushing every other entry to make
// room for it. Without a clone the caller still has to read the cache file,
// so e stays and the other entries go ("keep only it"); e is then the
// first to go once another item is touched.
func (c *Cache) release(itemID string, e *entry, served bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e.busy--

	if c.entries[itemID] != e {
		return // dropped while we held it (an ObjectID change, or Close)
	}

	if e.dropOnRelease && e.busy == 0 {
		c.dropLocked(itemID, "evict-requested")
		c.trimLocked("")

		return
	}

	keep := itemID

	if served {
		keep = ""

		if e.busy == 0 && e.bytes > c.byteCap && !c.pinnedLocked(itemID, e) {
			c.dropLocked(itemID, "evict-oversized")
		}
	}

	c.trimLocked(keep)
}

// Evict drops an item's cache entry and sparse file outright — used when a
// caller (prompts/076's EvictHierarchy custom action, via opPrefetchEvict)
// knows an item's FileProvider-managed materialized copy is gone or about
// to go. Without this, the prefetch cache's own resident copy of that
// item's content keeps consuming disk (and keeps serving stale reads)
// completely independent of what `evictItem` did at the OS level — found
// live 2026-09-14: a 33GB resident prefetch cache barely shrank after a
// real bulk eviction, because nothing ever called this method until now.
// Safe to call for an item with no resident entry (a no-op — most
// candidates in a large hierarchy sweep were never range-read at all).
func (c *Cache) Evict(itemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e, wasResident := c.entries[itemID]; wasResident {
		// prompts/179: a busy entry is being downloaded (or cloned) right
		// now; unlinking its file made the download fail at its final
		// clone and start over. Drop it when the last holder releases it.
		if e.busy > 0 {
			e.dropOnRelease = true
			c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "evict-deferred"})

			return
		}

		// Distinct from trimLocked's "evict" Op: this is a caller
		// explicitly reclaiming disk, not the cache's own caps kicking in.
		c.dropLocked(itemID, "evict-requested")

		return
	}

	os.Remove(c.pathForLocked(itemID)) //nolint:errcheck

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketPrefetch).Delete([]byte(itemID))
	})
}

func (c *Cache) persistLocked(itemID string, e *entry) {
	data, err := json.Marshal(persistedEntry{ObjectID: e.objectID, Regions: e.regions})
	if err != nil {
		return
	}

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketPrefetch).Put([]byte(itemID), data)
	})
}

// Ensure materializes [offset,offset+length) of itemID's content into its
// sparse cache file — from an existing region if one already covers it,
// otherwise by growing (or creating) a region via r. deJSON is the item's
// current base DirEntry JSON (repo read key); objectID is that DirEntry's
// ObjectID, used to invalidate a stale cache when a rebase advances the
// item underneath it. Returns the sparse file path and the *whole* covering
// region (deliberately generous — see prompts/018-prefetch-cache.md), not just
// the requested slice.
//
// The caller reads the returned path after Ensure returns, so the file can
// be evicted under it. FileProvider callers use EnsureInto instead.
func (c *Cache) Ensure(ctx context.Context, r Reader, deJSON []byte, itemID, objectID string, fileSize, offset, length int64) (string, Region, error) {
	return c.ensure(ctx, r, deJSON, itemID, objectID, fileSize, offset, length, "")
}

// EnsureInto is Ensure, then an APFS clone of the sparse file into destPath
// (which must not exist), made before the entry can be evicted. The caller
// gets bytes the caps can't take away, and the cache can drop the entry
// right after (prompts/132).
func (c *Cache) EnsureInto(ctx context.Context, r Reader, deJSON []byte, itemID, objectID string, fileSize, offset, length int64, destPath string) (Region, error) {
	_, cov, err := c.ensure(ctx, r, deJSON, itemID, objectID, fileSize, offset, length, destPath)
	return cov, err
}

func (c *Cache) ensure(ctx context.Context, r Reader, deJSON []byte, itemID, objectID string, fileSize, offset, length int64, destPath string) (string, Region, error) {
	e := c.getOrCreate(itemID, objectID)

	served := false
	defer func() { c.release(itemID, e, served) }() // runs after e.lock.Unlock

	e.lock.Lock()
	defer e.lock.Unlock()

	c.invalidateStale(itemID, e, objectID)

	end := offset + length

	cov, ok := covering(e.regions, offset, end)
	if ok {
		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "hit", RegionStart: cov.Start, RegionEnd: cov.End})
	} else {
		var err error

		cov, err = c.grow(ctx, r, deJSON, itemID, e, fileSize, offset, end, destPath != "")
		if err != nil {
			return "", Region{}, err
		}
	}

	if destPath != "" {
		if err := cloneFile(c.pathForLocked(itemID), destPath); err != nil {
			return "", Region{}, err
		}

		served = true
	}

	return c.pathForLocked(itemID), cov, nil
}

// invalidateStale drops e's bytes when the item's content moved on to
// objectID (a rebase advanced it underneath us): never serve bytes read
// against the old ObjectID. Caller holds e.lock.
func (c *Cache) invalidateStale(itemID string, e *entry, objectID string) {
	if e.objectID == objectID {
		return
	}

	e.objectID = objectID
	e.regions = nil

	c.mu.Lock()
	c.setBytesLocked(e, 0)
	c.mu.Unlock()

	os.Remove(c.pathForLocked(itemID)) //nolint:errcheck
	c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "invalidate"})
}

// EnsurePartialInto backs fetchPartialContents (prompts/187). For the
// aligned request [start, end) it picks the range to report with
// ReplyRange, from what fileproviderd already holds of the item, makes the
// cache cover that range, clones the cache file into destPath (if not
// empty), and records the range as held. It returns the sparse file path
// and the range to report, exactly: reporting anything else can leave the
// file unreadable until a remount.
//
// The whole sequence runs under the item's lock, so two concurrent
// fetches of one item get ranges computed one after the other. The caller
// must hand them to fileproviderd in that order (the Swift side holds a
// per-item lock across the call and its completion handler).
func (c *Cache) EnsurePartialInto(ctx context.Context, r Reader, deJSON []byte, itemID, objectID string, fileSize, start, end, align int64, destPath string) (string, Region, error) {
	e := c.getOrCreate(itemID, objectID)

	served := false
	defer func() { c.release(itemID, e, served) }() // runs after e.lock.Unlock

	e.lock.Lock()
	defer e.lock.Unlock()

	c.invalidateStale(itemID, e, objectID)

	c.mu.Lock()
	h := c.held[itemID]
	var held []Region
	if h != nil && h.ObjectID == objectID && h.Size == fileSize {
		held = append(held, h.Ranges...)
	}
	c.mu.Unlock()

	rep := ReplyRange(held, fileSize, start, end, c.replyChunk, c.replyGrowth, max64(align, 1))

	if _, ok := covering(e.regions, rep.Start, rep.End); !ok {
		if _, err := c.grow(ctx, r, deJSON, itemID, e, fileSize, rep.Start, rep.End, destPath != ""); err != nil {
			return "", Region{}, err
		}
	}

	if destPath != "" {
		if err := cloneFile(c.pathForLocked(itemID), destPath); err != nil {
			return "", Region{}, err
		}

		served = true
	}

	// Recorded before the caller reports it: if the reply never reaches
	// fileproviderd, held only claims more than fileproviderd has, which
	// makes later replies bigger, never rejected.
	c.markHeld(itemID, objectID, fileSize, held, rep)
	c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "reply", RegionStart: rep.Start, RegionEnd: rep.End})

	return c.pathForLocked(itemID), rep, nil
}

// MarkHeld records that fileproviderd now holds [r.Start, r.End) of the
// item's content objectID: a whole-file fetchContents reports [0, size).
func (c *Cache) MarkHeld(itemID, objectID string, fileSize int64, r Region) {
	c.mu.Lock()
	h := c.held[itemID]
	var held []Region
	if h != nil && h.ObjectID == objectID && h.Size == fileSize {
		held = append(held, h.Ranges...)
	}
	c.mu.Unlock()

	c.markHeld(itemID, objectID, fileSize, held, r)
}

// markHeld stores held ∪ r as the item's held ranges and persists them.
func (c *Cache) markHeld(itemID, objectID string, fileSize int64, held []Region, r Region) {
	h := &heldEntry{ObjectID: objectID, Size: fileSize, Ranges: mergeAdjacent(append(held, r))}

	c.mu.Lock()
	c.held[itemID] = h
	c.mu.Unlock()

	data, err := json.Marshal(h)
	if err != nil {
		return
	}

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketHeld).Put([]byte(itemID), data)
	})
}

// Held returns the ranges recorded as held for itemID's content objectID
// (test/diagnostic helper).
func (c *Cache) Held(itemID, objectID string) []Region {
	c.mu.Lock()
	defer c.mu.Unlock()

	if h := c.held[itemID]; h != nil && h.ObjectID == objectID {
		return append([]Region(nil), h.Ranges...)
	}

	return nil
}

// grow fetches whatever [offset,end) needs, records the new regions and
// size, and returns the covering region. Caller holds e.lock. cloning says
// the caller will clone the result (EnsureInto).
//
// A request that reaches past both ends of a nearby region takes two steps
// (growthTarget extends one direction per step).
func (c *Cache) grow(ctx context.Context, r Reader, deJSON []byte, itemID string, e *entry, fileSize, offset, end int64, cloning bool) (Region, error) {
	// select picks at random among ready cases; a cancelled call must not
	// take a slot.
	if err := ctx.Err(); err != nil {
		return Region{}, err //nolint:wrapcheck
	}

	select {
	case c.growSem <- struct{}{}:
		defer func() { <-c.growSem }()
	case <-ctx.Done():
		return Region{}, ctx.Err()
	}

	for step := 0; step < 2; step++ {
		if err := c.growStep(ctx, r, deJSON, itemID, e, fileSize, offset, end, cloning); err != nil {
			return Region{}, err
		}

		if cov, ok := covering(e.regions, offset, end); ok {
			return cov, nil
		}
	}

	return Region{}, errors.New("prefetch: grown region unexpectedly does not cover request")
}

// growStep is one growthTarget step of grow: fetch, then record the region.
func (c *Cache) growStep(ctx context.Context, r Reader, deJSON []byte, itemID string, e *entry, fileSize, offset, end int64, cloning bool) error {
	window := c.window
	if c.noReadAhead.Load() {
		window = 0
	}

	target, idx, fetchFrom, fetchTo := growthTarget(e.regions, window, fileSize, offset, end)

	// Reserve the growth first and make room for it, so the disk peak stays
	// near the cap instead of overshooting by every in-flight growth (one
	// fetchContents can grow a whole file in one step). An entry that will be
	// cloned and is too big to keep gets dropped after the clone, so it
	// doesn't push the other entries out.
	need := max64(0, fetchTo-fetchFrom)

	c.mu.Lock()
	c.reserved += need

	if !cloning || e.bytes+need <= c.byteCap {
		c.trimLocked(itemID)
	}
	c.mu.Unlock()

	start := time.Now()

	if err := c.growTo(ctx, r, deJSON, itemID, fetchFrom, fetchTo); err != nil {
		c.mu.Lock()
		c.reserved -= need
		c.mu.Unlock()

		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "grow", Err: err.Error()})

		return err
	}

	if idx >= 0 {
		e.regions[idx] = target
	} else {
		e.regions = append(e.regions, target)
	}

	e.regions = mergeAdjacent(e.regions)
	c.persistLocked(itemID, e)

	// Size and free space changed: refresh the byte cap. release trims.
	free, ferr := c.freeSpace(c.dir)

	c.mu.Lock()
	c.reserved -= need
	c.setBytesLocked(e, regionBytes(e.regions))
	c.byteCap = c.byteCapLocked(free, ferr)
	c.mu.Unlock()

	op := "extend"
	if idx < 0 {
		op = "new"
	}

	c.rec.Record(stats.PrefetchEvent{
		Item: itemID, Op: op,
		RegionStart: target.Start, RegionEnd: target.End,
		FetchedBytes: fetchTo - fetchFrom,
		Ms:           time.Since(start).Milliseconds(),
	})

	return nil
}

// cloneFile makes dst an APFS clone of src, falling back to a byte copy
// when the volume can't clone (same as Foundation's copyItem, which the
// Swift side used before prompts/132).
func cloneFile(src, dst string) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
	if err == nil {
		return nil
	}

	if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EXDEV) {
		return errors.Wrap(err, "cloning prefetch cache file")
	}

	return copyKeepingHoles(src, dst)
}

// Whence values for lseek on macOS (sys/unistd.h).
const (
	seekHole = 3
	seekData = 4
)

// copyKeepingHoles copies src to a new dst, writing only src's data
// extents, so its holes stay holes (prompts/180). A volume without
// SEEK_DATA gets a plain copy.
func copyKeepingHoles(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return errors.Wrap(err, "opening prefetch cache file")
	}
	defer in.Close() //nolint:errcheck

	st, err := in.Stat()
	if err != nil {
		return errors.Wrap(err, "stat prefetch cache file")
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.Wrap(err, "creating clone destination")
	}

	if err := copyDataExtents(in, out, st.Size()); err != nil {
		out.Close() //nolint:errcheck
		return errors.Wrap(err, "copying prefetch cache file")
	}

	if err := out.Truncate(st.Size()); err != nil {
		out.Close() //nolint:errcheck
		return errors.Wrap(err, "sizing clone destination")
	}

	return errors.Wrap(out.Close(), "closing clone destination")
}

func copyDataExtents(in, out *os.File, size int64) error {
	fd := int(in.Fd())

	for off := int64(0); off < size; {
		data, err := unix.Seek(fd, off, seekData)
		if errors.Is(err, unix.ENXIO) {
			return nil // only a hole is left
		}
		if err != nil {
			if off == 0 && (errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP)) {
				_, err = io.Copy(out, in) // no SEEK_DATA here
				return err
			}
			return err
		}

		hole, err := unix.Seek(fd, data, seekHole)
		if err != nil {
			return err
		}

		if _, err := io.Copy(io.NewOffsetWriter(out, data), io.NewSectionReader(in, data, hole-data)); err != nil {
			return err
		}

		off = hole
	}

	return nil
}

// growTo reads [from,to) through r and writes it directly into the item's
// sparse cache file at the matching offsets — no intermediate scratch file,
// the sparse file *is* the destination for every repository read this
// mechanism performs. A read that reaches the object's end before `to` is an
// error (prompts/164 decision 14): growthTarget clamps `to` to the
// DirEntry's FileSize, so an object shorter than that is corrupt, and the
// region must not be recorded as holding real bytes.
//
// The file is created even when [from,to) is empty: Ensure returns its path
// and the caller clones it, so it must exist. A 0-byte item grows to the
// region [0,0) and reads nothing (prompts/136).
//
// ctx is the call's (prompts/190): reads use it, and each chunk checks it
// first, so a cancelled call stops within a chunk even when its reads are
// served from a cache that never looks at ctx. The region isn't recorded,
// so the bytes already written are just unreferenced space in the sparse
// file, as after any failed read.
func (c *Cache) growTo(ctx context.Context, r Reader, deJSON []byte, itemID string, from, to int64) error {
	f, err := os.OpenFile(c.pathForLocked(itemID), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return errors.Wrap(err, "opening prefetch cache file")
	}
	defer f.Close() //nolint:errcheck

	if to <= from {
		return nil
	}

	// Chunks of growChunk are handed out in file order to up to c.readers
	// readers. With a FileOpener each reader opens the object once; without
	// one (test fakes) a single reader calls ReadFile per chunk.
	chunks := (to - from + growChunk - 1) / growChunk
	opener, hasOpener := r.(FileOpener)
	readers := 1
	if hasOpener {
		readers = int(min(int64(c.readers), chunks))
	}

	var (
		holesMu sync.Mutex
		holes   []Region     // all-zero blocks not written (prompts/180)
		next    atomic.Int64 // next chunk index
		failed  atomic.Bool
		errOnce sync.Once
		first   error
		wg      sync.WaitGroup
	)
	fail := func(err error) {
		errOnce.Do(func() { first = err })
		failed.Store(true)
	}

	for range readers {
		wg.Go(func() {
			readAt := func(off int64, buf []byte) (int, error) { return r.ReadFile(ctx, deJSON, off, buf) }
			if hasOpener {
				rd, err := opener.OpenFile(ctx, deJSON)
				if err != nil {
					fail(errors.Wrap(err, "reading from repository"))
					return
				}
				defer rd.Close() //nolint:errcheck
				readAt = func(off int64, buf []byte) (int, error) { return readAtFrom(rd, off, buf) }
			}

			buf := make([]byte, growChunk)
			for !failed.Load() {
				i := next.Add(1) - 1
				if i >= chunks {
					return
				}
				pos := from + i*growChunk
				want := min(to-pos, growChunk)

				if err := ctx.Err(); err != nil {
					fail(err)
					return
				}
				if growChunkHook != nil {
					growChunkHook()
				}

				n, err := readAt(pos, buf[:want])
				if err != nil {
					fail(errors.Wrap(err, "reading from repository"))
					return
				}
				if int64(n) < want {
					// The object ends before the DirEntry's FileSize said it
					// would (repository corruption). Recording [from,to)
					// anyway would serve zeros past the object's end as
					// content.
					fail(errors.Errorf("short repository read: object ends at %d, wanted bytes up to %d", pos+int64(n), to))
					return
				}
				zeros, err := writeSkippingZeros(f, buf[:n], pos)
				if err != nil {
					fail(errors.Wrap(err, "writing prefetch cache file"))
					return
				}
				if len(zeros) > 0 {
					holesMu.Lock()
					holes = append(holes, zeros...)
					holesMu.Unlock()
				}
			}
		})
	}
	wg.Wait()

	if first != nil {
		return first
	}

	return finishHoles(f, to, holes)
}

// growChunkHook, if non-nil, runs before each chunk read of a growth (tests:
// a slow repository behind a session).
var growChunkHook func()

// SetGrowChunkHookForTest sets growChunkHook and returns a function that
// clears it. Tests only.
func SetGrowChunkHookForTest(hook func()) func() {
	growChunkHook = hook

	return func() { growChunkHook = nil }
}

// holeBlock is the granularity of the zero check (prompts/180): an aligned
// block of this size that reads as all zeros isn't written. A multiple of
// APFS's 4 KiB block, so a hole punched over it frees whole blocks.
const holeBlock = 64 << 10

var zeroBlock [holeBlock]byte

// writeSkippingZeros writes buf at pos except for the all-zero holeBlock
// blocks aligned to absolute file offsets, and returns those blocks as
// [start,end) pairs (merged). A kopia snapshot has no holes: a sparse
// file's holes come back as zeros, and writing them would allocate a VM
// image in full.
func writeSkippingZeros(f *os.File, buf []byte, pos int64) ([]Region, error) {
	var zeros []Region

	end := pos + int64(len(buf))
	runStart := pos // start of the pending data run

	flush := func(upTo int64) error {
		if upTo > runStart {
			if _, err := f.WriteAt(buf[runStart-pos:upTo-pos], runStart); err != nil {
				return err
			}
		}
		return nil
	}

	for b := (pos + holeBlock - 1) / holeBlock * holeBlock; b+holeBlock <= end; b += holeBlock {
		if !bytes.Equal(buf[b-pos:b-pos+holeBlock], zeroBlock[:]) {
			continue
		}
		if err := flush(b); err != nil {
			return nil, err
		}
		if k := len(zeros); k > 0 && zeros[k-1].End == b {
			zeros[k-1].End = b + holeBlock
		} else {
			zeros = append(zeros, Region{Start: b, End: b + holeBlock})
		}
		runStart = b + holeBlock
	}

	return zeros, flush(end)
}

// finishHoles makes the file at least `to` bytes long and punches the
// skipped zero ranges, so they are holes whatever APFS allocated around
// them (it can allocate a skipped range that ends at EOF).
func finishHoles(f *os.File, to int64, holes []Region) error {
	st, err := f.Stat()
	if err != nil {
		return errors.Wrap(err, "stat prefetch cache file")
	}
	if st.Size() < to {
		if err := f.Truncate(to); err != nil {
			return errors.Wrap(err, "sizing prefetch cache file")
		}
	}

	for _, h := range holes {
		arg := punchHole{offset: h.Start, length: h.End - h.Start}
		if _, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_PUNCHHOLE, uintptr(unsafe.Pointer(&arg))); errno != 0 {
			if errno == unix.ENOTSUP || errno == unix.EINVAL {
				return nil // no hole punching here: the zeros read as zeros anyway
			}
			return errors.Wrapf(errno, "punching a hole at %d", h.Start)
		}
	}

	return nil
}

// FillHoles writes zeros into the holes of path within [start,end)
// (prompts/180). fetchPartialContents reports that range as fetched, and
// fileproviderd treats a hole in the returned file as not yet provided: the
// guest re-requested each 16 KiB block of a zero run about four times. The
// cache file itself keeps its holes; only this request's clone is filled.
func FillHoles(path string, start, end int64) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return errors.Wrap(err, "opening fetched file")
	}
	defer f.Close() //nolint:errcheck

	fd := int(f.Fd())

	for off := start; off < end; {
		hole, err := unix.Seek(fd, off, seekHole)
		if err != nil {
			if errors.Is(err, unix.ENXIO) {
				return nil // off is at or past EOF
			}
			return errors.Wrap(err, "finding a hole")
		}
		if hole >= end {
			return nil
		}

		data, err := unix.Seek(fd, hole, seekData)
		if errors.Is(err, unix.ENXIO) {
			data = end // a hole up to EOF
		} else if err != nil {
			return errors.Wrap(err, "finding data")
		}
		data = min(data, end)

		for p := hole; p < data; {
			n := min(data-p, holeBlock)
			if _, err := f.WriteAt(zeroBlock[:n], p); err != nil {
				return errors.Wrap(err, "filling a hole")
			}
			p += n
		}

		off = data
	}

	return nil
}

// punchHole is fpunchhole_t (sys/fcntl.h).
type punchHole struct {
	flags    uint32
	reserved uint32
	offset   int64
	length   int64
}

// readAtFrom is gokopiafp.ReadAtFrom (this package doesn't import gokopiafp):
// seek, then read buf full; a short count with nil error means end of file.
func readAtFrom(rd io.ReadSeeker, off int64, buf []byte) (int, error) {
	if _, err := rd.Seek(off, io.SeekStart); err != nil {
		return 0, errors.Wrapf(err, "seeking to %d", off)
	}

	n, err := io.ReadFull(rd, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, nil
	}

	return n, err
}

// SetReadAhead turns the window read-ahead on (the default) or off
// (prompts/191). With it off a growth fetches only [offset, end): no extra
// bytes around a request on an expensive network. A whole-file
// fetchContents asks for the whole file either way.
func (c *Cache) SetReadAhead(on bool) {
	c.noReadAhead.Store(!on)
}

// Close closes the underlying bbolt database. Sparse files and their bbolt
// rows are left in place — they're valid across a process restart (the
// graceful reload path); only domain removal (which deletes the whole
// per-domain store directory) clears them.
func (c *Cache) Close() error {
	return errors.Wrap(c.db.Close(), "closing prefetch bbolt")
}

// ResidentCount reports how many items currently have a cache entry
// (test/diagnostic helper).
func (c *Cache) ResidentCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries)
}

// ResidentBytes reports the cache's resident size, the sum of its region
// widths (test/diagnostic helper).
func (c *Cache) ResidentBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.bytes
}

// ByteCap reports the cap from the latest free-space reading
// (test/diagnostic helper).
func (c *Cache) ByteCap() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.byteCap
}
