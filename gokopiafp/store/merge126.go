package store

// Store operations for the merge rules of prompts/126: what Rebase does
// when another client's snapshot and our local edits meet.

import (
	"os"
	"time"

	"github.com/pkg/errors"
)

// MetadataOnly reports whether a live record's only local change is its
// metadata (mode, xattrs, a date set on its own): base-backed, content
// clean, at its base placement. Such an edit gives way to any change
// another client made to the same item (prompts/126).
func (rec *Record) MetadataOnly() bool {
	return !rec.Tombstone && !rec.Dirty && rec.Base != nil && rec.MetaModified && !rec.Moved() &&
		rec.BaseParentID != ""
}

// Substantive reports whether a live record carries a local change that a
// rebase must keep: new or changed content, a local create, or a move.
// Metadata-only changes and tombstones don't count.
func (rec *Record) Substantive() bool {
	if rec.Tombstone {
		return false
	}

	return rec.Modified() && !rec.MetadataOnly()
}

// SubtreeSubstantive reports whether itemID, or any live record registered
// under it, is Substantive. Cost is O(registered descendants).
func (s *Store) SubtreeSubstantive(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.subtreeSubstantiveLocked(itemID)
}

func (s *Store) subtreeSubstantiveLocked(itemID string) bool {
	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return false
	}

	if rec.Substantive() {
		return true
	}

	for _, childID := range s.childrenOfLocked(itemID) {
		if s.subtreeSubstantiveLocked(childID) {
			return true
		}
	}

	return false
}

// DropLocalMetadata ends a record's local metadata override, so its Base's
// metadata stands again (prompts/126: a metadata-only edit gives way to
// another client's change). A no-op for a record without one.
func (s *Store) DropLocalMetadata(itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok {
		return errors.Errorf("DropLocalMetadata: unknown item %q", itemID)
	}

	if rec.Base == nil || !rec.MetaModified {
		return nil
	}

	rec.MetaModified = false
	rec.MetaModTime = time.Time{}
	rec.Xattrs = nil

	if !rec.Dirty {
		rec.Mode = 0
	}

	s.putRecordLocked(&rec)

	return nil
}

// Detach turns a base-backed directory record into a local one: no Base,
// its current metadata kept as local metadata. The overlay of a directory
// without a Base lists only its registered children, so the directory's
// other base children are dropped from the next commit (prompts/126
// decisions 2 and 3: only the edited items, and the folders on the path to
// them, come back). Tombstones under it mask base entries that no longer
// exist and are dropped. The record keeps its ID and placement.
func (s *Store) Detach(itemID string) error {
	if itemID == RootID {
		return errors.New("Detach: the root can't be detached")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(itemID)
	if !ok || rec.Tombstone {
		return errors.Errorf("Detach: unknown item %q", itemID)
	}

	s.detachLocked(&rec)
	s.putRecordLocked(&rec)

	return nil
}

func (s *Store) detachLocked(rec *Record) {
	if rec.Base != nil {
		rec.Mode = rec.EffectiveMode()
		rec.Xattrs = cloneXattrs(rec.EffectiveXattrs())
		rec.ModTime = rec.EffectiveModTime()
	}

	rec.Base = nil
	rec.BaseParentID = ""
	rec.MetaModified = false
	rec.MetaModTime = time.Time{}
	rec.EnumeratedObjectID = ""
	rec.ContentVersion = ""
	rec.ContentVersionObj = nil

	for name, tombID := range s.tombstonesUnderLocked(rec.ID) {
		s.removeTombstoneLocked(rec.ID, name)
		s.deleteRecordLocked(tombID)
	}
}

// ReviveTombstoneDetached brings back a deleted directory at parentID/name
// whose delete hasn't been committed yet, as a local directory with no
// children: the tombstone ends, the record returns at its base placement
// under its own ID, detached (see Detach). Rebase then registers under it
// only what another client changed there (prompts/126 decision 3). It
// returns the record's ID.
func (s *Store) ReviveTombstoneDetached(parentID, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	itemID, ok := s.tombstoneIDLocked(parentID, name)
	if !ok {
		return "", errors.Errorf("ReviveTombstoneDetached: no tombstone at %q/%q", parentID, name)
	}

	rec, ok := s.getLocked(itemID)
	if !ok {
		return "", errors.Errorf("ReviveTombstoneDetached: unknown item %q", itemID)
	}

	if _, taken := s.childIDLocked(parentID, name); taken {
		return "", errors.Errorf("ReviveTombstoneDetached: %q/%q is occupied", parentID, name)
	}

	s.removeTombstoneLocked(parentID, name)

	rec.Tombstone = false
	rec.TombstoneManifest = ""
	s.detachLocked(&rec)
	s.setChildLocked(parentID, name, itemID)
	s.putRecordLocked(&rec)

	return itemID, nil
}

// CreateLocalDir is CreateDir with a kopia permission word, for a folder
// Rebase recreates on the path to another client's edit.
func (s *Store) CreateLocalDir(parentID, name string, perm uint32, modTime time.Time) (string, error) {
	if perm == 0 {
		perm = 0o755
	}

	return s.CreateDir(parentID, name, os.FileMode(perm), modTime)
}

// MarkTombstoneCapturedForTesting tags tombstone id as captured by
// manifestID, as CommitSnapshot did before prompts/126 stage 3, to stand in
// for a store written by an older build.
func (s *Store) MarkTombstoneCapturedForTesting(id, manifestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.getLocked(id)
	if !ok || !rec.Tombstone {
		return errors.Errorf("%s is not a tombstone", id)
	}

	rec.TombstoneManifest = manifestID
	s.putRecordLocked(&rec)

	return nil
}
