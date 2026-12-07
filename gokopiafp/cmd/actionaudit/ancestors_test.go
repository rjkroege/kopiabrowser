package main

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// A rebase reports media/ as updated when media/photo-01.jpg goes; the
// diff lists only the leaf (seen live on the guest, prompts/126).
func TestRebaseCountAllowsChangedAncestors(t *testing.T) {
	diff := []gokopiafp.DiffEntry{
		{Path: "theirs-126.txt", Kind: "added"},
		{Path: "media/photo-01.jpg", Kind: "removed"},
		{Path: "a/b/c.txt", Kind: "modified"},
	}

	got := changedAncestors(diff)
	if len(got) != 3 || !got["media"] || !got["a"] || !got["a/b"] {
		t.Errorf("changedAncestors = %v; want media, a, a/b", got)
	}
}
