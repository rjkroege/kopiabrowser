package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"
)

// tagNames decodes Finder tags (the com.apple.metadata:_kMDItemUserTags
// xattr, or an item's tagData): a binary plist holding an array of strings
// "<name>\n<colour>". It returns the names, sorted. Only the bplist00
// subset Finder writes is understood: one array of ASCII or UTF-16 strings.
func tagNames(b []byte) ([]string, error) {
	if len(b) < 8+32 || string(b[:8]) != "bplist00" {
		return nil, errors.New("not a bplist00")
	}

	tr := b[len(b)-32:]
	offSize := int(tr[6])
	refSize := int(tr[7])
	numObjects := be(tr[8:16])
	top := be(tr[16:24])
	tableOff := be(tr[24:32])

	if offSize < 1 || offSize > 8 || refSize < 1 || refSize > 8 || numObjects > uint64(len(b)) ||
		tableOff+numObjects*uint64(offSize) > uint64(len(b)) {
		return nil, errors.New("bad bplist trailer")
	}

	offset := func(i uint64) (int, error) {
		if i >= numObjects {
			return 0, fmt.Errorf("object %d out of range", i)
		}

		o := be(b[tableOff+i*uint64(offSize) : tableOff+(i+1)*uint64(offSize)])
		if o >= uint64(len(b)) {
			return 0, fmt.Errorf("offset %d out of range", o)
		}

		return int(o), nil
	}

	// length reads the count of the object at o: the low nibble, or an int
	// object that follows when it is 0xF. It returns the count and where the
	// payload starts.
	length := func(o int) (int, int, error) {
		n := int(b[o] & 0x0f)
		if n != 0x0f {
			return n, o + 1, nil
		}

		if o+2 > len(b) || b[o+1]&0xf0 != 0x10 {
			return 0, 0, errors.New("bad length")
		}

		w := 1 << (b[o+1] & 0x0f)
		if o+2+w > len(b) {
			return 0, 0, errors.New("bad length")
		}

		return int(be(b[o+2 : o+2+w])), o + 2 + w, nil
	}

	str := func(i uint64) (string, error) {
		o, err := offset(i)
		if err != nil {
			return "", err
		}

		n, p, err := length(o)
		if err != nil {
			return "", err
		}

		switch b[o] >> 4 {
		case 0x5: // ASCII
			if p+n > len(b) {
				return "", errors.New("short string")
			}

			return string(b[p : p+n]), nil
		case 0x6: // UTF-16BE
			if p+2*n > len(b) {
				return "", errors.New("short string")
			}

			u := make([]uint16, n)
			for k := range u {
				u[k] = binary.BigEndian.Uint16(b[p+2*k:])
			}

			return string(utf16.Decode(u)), nil
		}

		return "", fmt.Errorf("object %d is not a string", i)
	}

	o, err := offset(top)
	if err != nil {
		return nil, err
	}

	if b[o]>>4 != 0xa {
		return nil, errors.New("top object is not an array")
	}

	n, p, err := length(o)
	if err != nil {
		return nil, err
	}

	if p+n*refSize > len(b) {
		return nil, errors.New("short array")
	}

	names := []string{}

	for k := 0; k < n; k++ {
		s, err := str(be(b[p+k*refSize : p+(k+1)*refSize]))
		if err != nil {
			return nil, err
		}

		name, _, _ := strings.Cut(s, "\n")
		names = append(names, name)
	}

	sort.Strings(names)

	return names, nil
}

func be(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}

	return v
}

// tagValue is the tag field's value: the sorted names joined with ",", or
// "none".
func tagValue(raw []byte) string {
	if len(raw) == 0 {
		return "none"
	}

	names, err := tagNames(raw)
	if err != nil {
		return "unreadable(" + err.Error() + ")"
	}

	if len(names) == 0 {
		return "none"
	}

	return strings.Join(names, ",")
}
