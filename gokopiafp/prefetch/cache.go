package prefetch

import (
	"container/list"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pkg/errors"
	bolt "go.etcd.io/bbolt"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// Defaults per prompts/018-prefetch-cache.md.
const (
	DefaultWindow              = 64 << 20 // 64 MiB
	DefaultMaxFiles            = 64       // resident sparse files, LRU-evicted over this
	DefaultMaxConcurrentGrowth = 4

	growChunk = 4 << 20 // matches DomainSession.read's Swift-side chunk size
)

var bucketPrefetch = []byte("prefetch")

// Reader is the minimal repository-read seam this package depends on —
// satisfied by the session's repoBackend / *gokopiafp.Repo — so a growth
// step reads content through the exact same path a direct fetch would.
type Reader interface {
	ReadFile(ctx context.Context, deJSON []byte, offset int64, buf []byte) (int, error)
}

type persistedEntry struct {
	ObjectID string   `json:"objectID"`
	Regions  []Region `json:"regions"`
}

// entry is one item's prefetch state. lock serializes every Ensure call for
// this item (fast-path check and any growth it triggers), which keeps the
// implementation simple — different items still proceed fully in parallel —
// at the cost of not letting two concurrent requests for the *same* item
// grow different regions simultaneously. FileProvider requests for one item
// are effectively sequential in practice, so this doesn't cost much.
type entry struct {
	objectID string
	regions  []Region
	lock     sync.Mutex
}

// Cache is the directory-of-sparse-files prefetch cache for one domain.
type Cache struct {
	dir      string
	db       *bolt.DB
	window   int64
	maxFiles int
	growSem  chan struct{}
	rec      *stats.Recorder

	mu      sync.Mutex
	entries map[string]*entry
	lru     *list.List
	lruElem map[string]*list.Element
}

// Open opens (creating if necessary) the cache in dir. window/maxFiles/
// maxConcurrentGrowth fall back to the Default* constants when <= 0. rec may
// be nil.
func Open(dir string, window int64, maxFiles, maxConcurrentGrowth int, rec *stats.Recorder) (*Cache, error) {
	if window <= 0 {
		window = DefaultWindow
	}

	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}

	if maxConcurrentGrowth <= 0 {
		maxConcurrentGrowth = DefaultMaxConcurrentGrowth
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.Wrap(err, "creating prefetch dir")
	}

	db, err := bolt.Open(filepath.Join(dir, "prefetch.bbolt"), 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "opening prefetch bbolt")
	}

	c := &Cache{
		dir:      dir,
		db:       db,
		window:   window,
		maxFiles: maxFiles,
		growSem:  make(chan struct{}, maxConcurrentGrowth),
		rec:      rec,
		entries:  map[string]*entry{},
		lru:      list.New(),
		lruElem:  map[string]*list.Element{},
	}

	if err := c.load(); err != nil {
		db.Close() //nolint:errcheck
		return nil, err
	}

	c.reconcile()

	return c, nil
}

func (c *Cache) load() error {
	return c.db.Update(func(tx *bolt.Tx) error {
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
			c.entries[id] = &entry{objectID: pe.ObjectID, regions: pe.Regions}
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
			c.persistLocked(id, e)
			c.rec.Record(stats.PrefetchEvent{Item: id, Op: "reconcile-reset"})
		}

		e.lock.Unlock()
	}
}

func (c *Cache) pathForLocked(itemID string) string {
	return filepath.Join(c.dir, itemID)
}

// PathFor returns the sparse cache file path for an item (exists once
// Ensure has been called for it at least once).
func (c *Cache) PathFor(itemID string) string {
	return c.pathForLocked(itemID)
}

// getOrCreate returns the entry for itemID, evicting the least-recently-used
// resident entry first if the cache is at its file-count cap and this is a
// new item.
func (c *Cache) getOrCreate(itemID, objectID string) *entry {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e, ok := c.entries[itemID]; ok {
		c.lru.MoveToBack(c.lruElem[itemID])
		return e
	}

	if len(c.entries) >= c.maxFiles {
		c.evictOldestLocked()
	}

	e := &entry{objectID: objectID}
	c.entries[itemID] = e
	c.lruElem[itemID] = c.lru.PushBack(itemID)

	return e
}

func (c *Cache) evictOldestLocked() {
	front := c.lru.Front()
	if front == nil {
		return
	}

	id, _ := front.Value.(string)
	c.lru.Remove(front)
	delete(c.lruElem, id)
	delete(c.entries, id)

	os.Remove(c.pathForLocked(id)) //nolint:errcheck

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketPrefetch).Delete([]byte(id))
	})

	c.rec.Record(stats.PrefetchEvent{Item: id, Op: "evict"})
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

	if el, ok := c.lruElem[itemID]; ok {
		c.lru.Remove(el)
		delete(c.lruElem, itemID)
	}

	_, wasResident := c.entries[itemID]

	delete(c.entries, itemID)
	os.Remove(c.pathForLocked(itemID)) //nolint:errcheck

	c.db.Update(func(tx *bolt.Tx) error { //nolint:errcheck
		return tx.Bucket(bucketPrefetch).Delete([]byte(itemID))
	})

	if wasResident {
		// Distinct from evictOldestLocked's "evict" Op: this is a caller
		// explicitly reclaiming disk, not the cache's own LRU cap kicking in.
		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "evict-requested"})
	}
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
func (c *Cache) Ensure(ctx context.Context, r Reader, deJSON []byte, itemID, objectID string, fileSize, offset, length int64) (string, Region, error) {
	e := c.getOrCreate(itemID, objectID)

	e.lock.Lock()
	defer e.lock.Unlock()

	if e.objectID != objectID {
		// Rebase advanced this item's content underneath us: never serve
		// bytes read against the old ObjectID.
		e.objectID = objectID
		e.regions = nil
		os.Remove(c.pathForLocked(itemID)) //nolint:errcheck
		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "invalidate"})
	}

	end := offset + length

	if cov, ok := covering(e.regions, offset, end); ok {
		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "hit", RegionStart: cov.Start, RegionEnd: cov.End})
		return c.pathForLocked(itemID), cov, nil
	}

	select {
	case c.growSem <- struct{}{}:
		defer func() { <-c.growSem }()
	case <-ctx.Done():
		return "", Region{}, ctx.Err()
	}

	target, idx, fetchFrom, fetchTo := growthTarget(e.regions, c.window, fileSize, offset, end)

	start := time.Now()

	if err := c.growTo(r, deJSON, itemID, fetchFrom, fetchTo); err != nil {
		c.rec.Record(stats.PrefetchEvent{Item: itemID, Op: "grow", Err: err.Error()})
		return "", Region{}, err
	}

	if idx >= 0 {
		e.regions[idx] = target
	} else {
		e.regions = append(e.regions, target)
	}

	e.regions = mergeAdjacent(e.regions)
	c.persistLocked(itemID, e)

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

	cov, ok := covering(e.regions, offset, end)
	if !ok {
		return "", Region{}, errors.New("prefetch: grown region unexpectedly does not cover request")
	}

	return c.pathForLocked(itemID), cov, nil
}

// growTo reads [from,to) through r and writes it directly into the item's
// sparse cache file at the matching offsets — no intermediate scratch file,
// the sparse file *is* the destination for every repository read this
// mechanism performs. A short/EOF read stops early rather than erroring,
// same convention as DomainSession.read.
//
// The file is created even when [from,to) is empty: Ensure returns its path
// and the caller clones it, so it must exist. A 0-byte item grows to the
// region [0,0) and reads nothing (prompts/136).
func (c *Cache) growTo(r Reader, deJSON []byte, itemID string, from, to int64) error {
	f, err := os.OpenFile(c.pathForLocked(itemID), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return errors.Wrap(err, "opening prefetch cache file")
	}
	defer f.Close() //nolint:errcheck

	if to <= from {
		return nil
	}

	buf := make([]byte, growChunk)
	pos := from

	for pos < to {
		want := to - pos
		if want > int64(len(buf)) {
			want = int64(len(buf))
		}

		n, err := r.ReadFile(context.Background(), deJSON, pos, buf[:want])
		if err != nil {
			return errors.Wrap(err, "reading from repository")
		}

		if n == 0 {
			break // EOF short of expectation
		}

		if _, err := f.WriteAt(buf[:n], pos); err != nil {
			return errors.Wrap(err, "writing prefetch cache file")
		}

		pos += int64(n)
	}

	return nil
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
