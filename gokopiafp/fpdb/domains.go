package fpdb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Domain is one mounted KopiaBrowser domain.
type Domain struct {
	ID    string `json:"id"`    // DomainConfig.id
	Name  string `json:"name"`  // the CloudStorage folder name without "KopiaBrowser-"
	Mount string `json:"mount"` // the CloudStorage folder; "" when not mounted
}

// CloudStorageDir is ~/Library/CloudStorage.
func CloudStorageDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, "Library", "CloudStorage"), nil
}

// Mounted lists KopiaBrowser domains by the xattr on their CloudStorage
// folders. Only the top-level folders are read, nothing inside a mount.
func Mounted() ([]Domain, error) {
	cs, err := CloudStorageDir()
	if err != nil {
		return nil, err
	}

	return MountedIn(cs)
}

// MountedIn is Mounted under an explicit CloudStorage directory.
func MountedIn(cs string) ([]Domain, error) {
	entries, err := os.ReadDir(cs)
	if err != nil {
		return nil, err
	}

	var out []Domain

	for _, e := range entries {
		p := filepath.Join(cs, e.Name())

		v, err := GetXattr(p, DomainXattr)
		if err != nil {
			continue
		}

		id, ok := strings.CutPrefix(v, ProviderID+"/")
		if !ok {
			continue
		}

		out = append(out, Domain{ID: id, Name: strings.TrimPrefix(e.Name(), "KopiaBrowser-"), Mount: p})
	}

	return out, nil
}

// Resolve finds a domain by DomainConfig.id or display name among the
// mounted ones. A string shaped like a domain ID that isn't mounted comes
// back without a Mount (its database and store can still be read).
func Resolve(arg string) (Domain, error) {
	doms, err := Mounted()
	if err != nil {
		return Domain{}, err
	}

	return resolveIn(doms, arg)
}

func resolveIn(doms []Domain, arg string) (Domain, error) {
	var (
		found []Domain
		names []string
	)

	for _, d := range doms {
		names = append(names, fmt.Sprintf("%s (%s)", d.Name, d.ID))

		if arg == d.ID || arg == d.Name || arg == filepath.Base(d.Mount) {
			found = append(found, d)
		}
	}

	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if LooksLikeID(arg) {
			return Domain{ID: arg}, nil
		}

		return Domain{}, fmt.Errorf("no mounted domain %q; mounted: %s", arg, strings.Join(names, ", "))
	default:
		return Domain{}, fmt.Errorf("%q matches %d mounted domains; pass the domain id", arg, len(found))
	}
}

// LooksLikeID is whether s has the shape of a DomainConfig.id (a UUID).
func LooksLikeID(s string) bool {
	return len(s) == 36 && strings.Count(s, "-") == 4
}
