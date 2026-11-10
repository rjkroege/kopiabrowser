package fpcheck

import (
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
)

func TestStructuralDiff(t *testing.T) {
	mt := time.Unix(1794231416, 813428297)
	it := session.Item{Name: "a|b.txt", Size: 86, ModTime: mt, Mode: 420}

	if d := StructuralDiff("a|b.txt|86|1794231416.813|420|", it); d != "" {
		t.Errorf("equal versions differ: %s", d)
	}

	it.Xattrs = map[string][]byte{"com.apple.metadata:kMDItemWhereFroms": []byte("x")}

	for _, rec := range []string{
		"a|b.txt|87|1794231416.813|420|",
		"a|b.txt|86|1794231417.813|420|",
		"a|b.txt|86|1794231416.813|384|" + XattrsDigest(it.Xattrs),
		"a|b.txt|86|1794231416.813|420|",
		"short|1",
	} {
		if StructuralDiff(rec, it) == "" {
			t.Errorf("%q: no difference found", rec)
		}
	}
}

func TestParseStructural(t *testing.T) {
	v, err := ParseStructural("a|b.txt|86|1794231416.813|420|abc")
	if err != nil {
		t.Fatal(err)
	}

	if v.Name != "a|b.txt" || v.Size != 86 || v.Mtime != 1794231416.813 || v.Mode != 420 || v.Digest != "abc" {
		t.Errorf("parsed %+v", v)
	}

	for _, bad := range []string{"short|1", "n|x|1|2|", "n|1|x|2|", "n|1|2|x|"} {
		if _, err := ParseStructural(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// TestXattrsDigest pins Item.swift's xattrsDigest: SHA-256 of
// "a\0" "1\0" "b\0" "2\0" (names sorted), first 8 bytes.
func TestXattrsDigest(t *testing.T) {
	if d := XattrsDigest(nil); d != "" {
		t.Errorf("no xattrs: %q", d)
	}

	got := XattrsDigest(map[string][]byte{"b": []byte("2"), "a": []byte("1")})
	if got != "37664b19301f4651" /* printf 'a\0001\000b\0002\000' | shasum -a 256 */ {
		t.Errorf("digest = %s", got)
	}
}
