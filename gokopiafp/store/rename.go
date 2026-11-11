package store

import (
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"
)

// Rename moves an item to (newParentID, newName). For base-backed items the
// old location is masked with a tombstone. A name held by another item fails
// with ErrAlreadyExists (RenameParking resolves that instead), and a move
// that would break invariant I2 with ErrInvalidMove (prompts/153). Renaming
// a parked item ends its parking.
func (s *Store) Rename(itemID, newParentID, newName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.checkMoveLocked(itemID, newParentID)
	if err != nil {
		return err
	}

	if id, exists := s.childIDLocked(newParentID, newName); exists && id != itemID {
		return errors.Wrapf(ErrAlreadyExists, "%q already exists under %q", newName, newParentID)
	}

	s.renameLocked(rec, newParentID, newName, "")

	return nil
}

// RenameParking is Rename for modifyItem, which resolves a collision instead
// of refusing it (prompts/158, decision 23). When newName is held by another
// live item, that item is first moved to a hidden temporary name in the same
// directory and marked parked (Record.ParkedFrom), and its ID is returned.
//
// modifyItem's header allows this: the extension "can chose to either
// resolve the collision by moving one of the items away, or reject the
// modification with the NSFileProviderErrorFilenameCollision error code".
// fileproviderd coalesces a swap through a temporary name (`mv A tmp; mv B
// A; mv tmp B`) into "rename B to A's name" while A still holds it. Given the
// rejection, it never renamed either item and retried the same rename
// forever (guest macOS 27.2, prompts/158). The parked item gets its real name
// when its own rename arrives; one whose rename never comes is released by
// UnparkAll at the next commit.
func (s *Store) RenameParking(itemID, newParentID, newName string) (parkedID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.checkMoveLocked(itemID, newParentID)
	if err != nil {
		return "", err
	}

	if id, exists := s.childIDLocked(newParentID, newName); exists && id != itemID {
		occupant, ok := s.getLocked(id)
		if !ok || occupant.Tombstone {
			return "", errors.Errorf("the child index names %q for %q under %q, which has no live record", id, newName, newParentID)
		}

		s.renameLocked(occupant, newParentID, s.parkedNameLocked(newParentID, occupant), newName)
		parkedID = id
	}

	s.renameLocked(rec, newParentID, newName, "")

	return parkedID, nil
}

// MaxAncestorDepth bounds every ancestor walk, so a cycle in a store written
// before prompts/153 ends the walk instead of hanging it.
const MaxAncestorDepth = 1 << 16

// checkMoveLocked returns itemID's record if it may move under newParentID:
// the item is live and not the root, and the new parent is a live directory
// that is neither the item itself nor one of its descendants (invariant I2,
// prompts/153). NSFileProviderReplicatedExtension.h, modifyItem,
// "Structural consistency and Cycle handling": "the provider must validate
// that the call of modifyItem is not creating a cycle". A rebase can't make
// one (kopia has no moves: an external rename is a remove plus an add with a
// new ID), so a cycle can only come from the request itself: refuse it.
func (s *Store) checkMoveLocked(itemID, newParentID string) (Record, error) {
	rec, err := s.lookupLocked(itemID)
	if err != nil && !errors.Is(err, ErrUnknownItem) {
		return Record{}, err // closed or unreadable, not missing (prompts/152)
	}

	if err != nil || rec.Tombstone {
		return Record{}, errors.Errorf("unknown item %q", itemID)
	}

	if itemID == RootID {
		return Record{}, errors.Wrap(ErrInvalidMove, "cannot move the root")
	}

	parent, err := s.lookupLocked(newParentID)
	if err != nil && !errors.Is(err, ErrUnknownItem) {
		return Record{}, err // closed or unreadable, not missing (prompts/152)
	}

	if err != nil {
		return Record{}, errors.Wrapf(ErrParentNotFound, "%q", newParentID)
	}

	if parent.Tombstone {
		return Record{}, errors.Wrapf(ErrInvalidMove, "new parent %q is deleted", newParentID)
	}

	if parent.Type != string(snapshot.EntryTypeDirectory) {
		return Record{}, errors.Wrapf(ErrInvalidMove, "new parent %q is not a directory (type %q)", newParentID, parent.Type)
	}

	id := newParentID

	for depth := 0; id != "" && id != RootID; depth++ {
		if id == itemID {
			return Record{}, errors.Wrapf(ErrInvalidMove, "moving %q under %q would make a cycle", itemID, newParentID)
		}

		if depth >= MaxAncestorDepth {
			return Record{}, errors.Wrapf(ErrInvalidMove, "the ancestors of %q don't reach the root", newParentID)
		}

		p, ok := s.getLocked(id)
		if !ok {
			break
		}

		id = p.ParentID
	}

	return rec, nil
}

// renameLocked moves rec to (newParentID, newName), masking its base
// placement with a tombstone if it still sits there. parkedFrom becomes the
// record's ParkedFrom: "" for an ordinary rename, which ends any parking.
func (s *Store) renameLocked(rec Record, newParentID, newName, parkedFrom string) {
	// mask the base location if this record is still sitting on it
	if rec.Base != nil && rec.ParentID == rec.BaseParentID && rec.Name == rec.baseName() {
		ts := &Record{
			ID:        s.nextIDLocked(),
			ParentID:  rec.ParentID,
			Name:      rec.Name,
			Type:      rec.Type,
			Tombstone: true,
		}
		s.putRecordLocked(ts)
	}

	s.removeChildLocked(rec.ParentID, rec.Name)
	rec.ParentID = newParentID
	rec.Name = newName
	rec.ParkedFrom = parkedFrom
	s.putRecordLocked(&rec)
	s.setChildLocked(newParentID, newName, rec.ID)
}

// maxNameBytes is the longest file name APFS allows.
const maxNameBytes = 255

// parkedNameLocked is a free hidden name under parentID for parking rec:
// ParkedNamePrefix, the item ID and its current name, cut to maxNameBytes.
func (s *Store) parkedNameLocked(parentID string, rec Record) string {
	base := ParkedNamePrefix + rec.ID + "-" + rec.Name

	for n := 0; ; n++ {
		suffix := ""
		if n > 0 {
			suffix = fmt.Sprintf("-%d", n)
		}

		name := truncateName(base, maxNameBytes-len(suffix)) + suffix

		if _, taken := s.childIDLocked(parentID, name); !taken {
			return name
		}
	}
}

// truncateName cuts name to at most max bytes, on a UTF-8 boundary.
func truncateName(name string, max int) string {
	if len(name) <= max {
		return name
	}

	cut := max
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}

	return name[:cut]
}

// ParkedRecords returns the parked items (Record.ParkedFrom set), by ID. A
// parked record has left its name, so it is modified: the cost is O(delta).
func (s *Store) ParkedRecords() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.parkedLocked()
}

func (s *Store) parkedLocked() []Record {
	var out []Record

	for id := range s.modified {
		if rec, ok := s.getLocked(id); ok && !rec.Tombstone && rec.ParkedFrom != "" {
			out = append(out, rec)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out
}

// UnparkAll ends every parking and returns the released records as they
// were: under their temporary names, with ParkedFrom naming the name each
// one left. The session calls it at the start of a commit (decision 23): an
// item still parked then is one whose own rename never came (it may have
// been deleted on disk). It becomes an ordinary item under its temporary
// name, goes into that commit, and is reported to fileproviderd, rather
// than being lost.
func (s *Store) UnparkAll() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()

	parked := s.parkedLocked()

	for _, rec := range parked {
		released := rec
		released.ParkedFrom = ""
		s.putRecordLocked(&released)
	}

	return parked
}
