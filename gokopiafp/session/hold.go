package session

// Holding large items that are still being written (prompts/181 part 2).
//
// A running VM's bundle (a package since 182) is reported once a minute
// while the VM writes to it, and the debouncer's 30 s quiet period then
// snapshots it after every report, hashing the whole image each time (host,
// 2026-11-27: 4 snapshots in a 4-minute run of a 2 GB Debian bundle). A
// snapshot of an image taken mid-run is at best crash-consistent anyway.
//
// So a debounce snapshot leaves an item at its last committed version while
// it is large (holdSize or more: a file's size, or the total of a package's
// files) and was written less than holdQuiet ago. Everything else in the
// batch commits as usual; the held item stays modified and goes in the
// first debounce snapshot after it has been quiet for holdQuiet. A manual
// snapshot (Snapshot Now) and the shutdown flush hold nothing, so nothing
// stays only local when the session closes.

import (
	"log"
	"sort"
	"sync"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

const (
	defaultHoldSize  = 200 << 20
	defaultHoldQuiet = 10 * time.Minute
)

// holdsFor reports whether a snapshot with trigger holds anything: the
// debouncer's own fires (a quiet burst, and prompts/191's backoff retry and
// network-back fires), not a manual or shutdown snapshot.
func holdsFor(trigger string) bool {
	return trigger == "debounce" || trigger == triggerRetry || trigger == triggerNetwork
}

type holdState struct {
	mu sync.Mutex
	// lastWrite is when each file or package last got new contents
	// (item.create with contents, item.modify with contents).
	lastWrite map[string]time.Time
	// size and quiet are holdSize and holdQuiet; tests shrink them.
	size  int64
	quiet time.Duration
	now   func() time.Time
	// wake schedules the debouncer again once the earliest hold expires.
	wake *time.Timer
}

func (h *holdState) init() {
	if h.lastWrite == nil {
		h.lastWrite = map[string]time.Time{}
	}

	if h.size == 0 {
		h.size = defaultHoldSize
	}

	if h.quiet == 0 {
		h.quiet = defaultHoldQuiet
	}

	if h.now == nil {
		h.now = time.Now
	}
}

// noteWrite records that item id (a file or a package) got new contents.
func (s *Session) noteWrite(id string) {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()

	s.hold.init()
	s.hold.lastWrite[id] = s.hold.now()
}

// heldItems is what a snapshot with trigger leaves at its committed
// version: the large items written less than holdQuiet ago. It forgets the
// entries that can no longer be held.
func (s *Session) heldItems(trigger string) map[string]bool {
	if !holdsFor(trigger) {
		return nil
	}

	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()

	s.hold.init()

	now := s.hold.now()
	held := map[string]bool{}

	for id, at := range s.hold.lastWrite {
		rec, ok := s.st.Get(id)
		if !ok || rec.Tombstone || now.Sub(at) >= s.hold.quiet {
			delete(s.hold.lastWrite, id)
			continue
		}

		if s.itemSize(rec.ID, rec.Type, rec.Size) >= s.hold.size {
			held[id] = true
		}
	}

	return held
}

// itemSize is a file's size, or the total size of the files a directory's
// store records hold (a package's members are all store records once it has
// been created or replaced).
func (s *Session) itemSize(id, typ string, size int64) int64 {
	if typ != string(snapshot.EntryTypeDirectory) {
		return size
	}

	var total int64

	for _, kid := range s.st.ChildrenOf(id) {
		if !kid.Tombstone {
			total += s.itemSize(kid.ID, kid.Type, kid.Size)
		}
	}

	return total
}

// onlyHeldModified reports whether every modified record is held, so a
// snapshot now would commit nothing new (prompts/088: no chains of identical
// snapshots).
func (s *Session) onlyHeldModified(held map[string]bool) bool {
	excluded := gokopiafp.HeldSubtree(s.st, held)

	return len(excluded) > 0 && len(excluded) == len(s.st.ModifiedRecords())
}

// armHoldWake makes the debouncer run again once the earliest of held's
// holds has expired, so a held item is committed even if nothing else is
// written meanwhile.
func (s *Session) armHoldWake(held map[string]bool) {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()

	var earliest time.Time

	for id := range held {
		if at, ok := s.hold.lastWrite[id]; ok && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}

	if earliest.IsZero() {
		return
	}

	delay := earliest.Add(s.hold.quiet).Sub(s.hold.now()) + time.Second
	if delay < 0 {
		delay = 0
	}

	if s.hold.wake != nil {
		s.hold.wake.Stop()
	}

	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}

	sort.Strings(ids)
	log.Printf("[%s] snapshot: holding %v (written within %v); next try in %v", tag, ids, s.hold.quiet, delay.Round(time.Second))

	s.hold.wake = time.AfterFunc(delay, s.deb.schedule)
}

// hasHolds reports whether a write is still recorded for holding.
func (s *Session) hasHolds() bool {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()

	return len(s.hold.lastWrite) > 0
}

// stopHoldWake cancels a pending wake (session close).
func (s *Session) stopHoldWake() {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()

	if s.hold.wake != nil {
		s.hold.wake.Stop()
		s.hold.wake = nil
	}
}
