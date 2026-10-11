package session

import "testing"

func TestRootFallbackName(t *testing.T) {
	for _, tc := range []struct{ source, subpath, want string }{
		{"declutter@synthetic:/all-pdfs", "", "all-pdfs"},
		{"rjkroege@adaskin:/a", "software/bins", "bins"},
		{"rjkroege@adaskin:/Volumes/MediaStore", "", "MediaStore"},
		{"u@h:/", "", ""},
		{"", "", ""},
	} {
		if got := rootFallbackName(tc.source, tc.subpath); got != tc.want {
			t.Errorf("rootFallbackName(%q, %q) = %q, want %q", tc.source, tc.subpath, got, tc.want)
		}
	}
}
