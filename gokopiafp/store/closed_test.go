package store

// prompts/152: a lookup on a closed store must not look like "no such
// record". The session maps ErrUnknownItem (and ErrParentNotFound) to
// not-found, which fileproviderd reads as "the item is gone" and deletes
// its disk copy (NSFileProviderReplicatedExtension.h, itemForIdentifier).

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLookupDistinguishesAbsentFromClosed(t *testing.T) {
	s := hydrated(t, t.TempDir())

	id, err := s.CreateFile(RootID, "a.txt", strings.NewReader("a"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if _, err := s.Lookup(id); err != nil {
		t.Fatalf("Lookup of a live record = %v; want nil", err)
	}

	if _, err := s.Lookup("i-never-allocated"); !errors.Is(err, ErrUnknownItem) {
		t.Errorf("Lookup of an unknown ID = %v; want ErrUnknownItem", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := s.Lookup(id); !errors.Is(err, ErrClosed) {
		t.Errorf("Lookup after Close = %v; want ErrClosed", err)
	}

	if err := s.Err(); !errors.Is(err, ErrClosed) {
		t.Errorf("Err after Close = %v; want ErrClosed", err)
	}

	// The mutations whose "missing" answers the session maps to not-found
	// (item.create, item.modify rename) or to success (item.delete) must
	// say "closed" instead.
	checks := map[string]error{}

	_, checks["CreateFile"] = s.CreateFile(RootID, "b.txt", strings.NewReader("b"), 0o644, time.Now())
	_, checks["CreateDir"] = s.CreateDir(RootID, "d", 0o755, time.Now())
	_, checks["CreateSymlink"] = s.CreateSymlink(RootID, "l", "a.txt", time.Now())
	_, checks["Register"] = s.Register(RootID, []byte(`{"name":"r","type":"f","obj":"kr"}`))
	checks["Rename"] = s.Rename(id, RootID, "renamed.txt")
	checks["Delete"] = s.Delete(id, false)

	for name, err := range checks {
		switch {
		case err == nil:
			t.Errorf("%s on a closed store succeeded; want ErrClosed", name)
		case errors.Is(err, ErrUnknownItem) || errors.Is(err, ErrParentNotFound):
			t.Errorf("%s on a closed store = %v; reads as \"gone\", want ErrClosed", name, err)
		case !errors.Is(err, ErrClosed):
			t.Errorf("%s on a closed store = %v; want ErrClosed", name, err)
		}
	}
}
