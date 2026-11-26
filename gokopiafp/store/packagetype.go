package store

import (
	"path/filepath"
	"strings"
	"sync"
)

// Packages by extension (prompts/182). A directory an app wrote on a real
// disk, such as a UTM `.utm` bundle snapshotted by the kopia CLI, has no
// PackageTypeXattr, but LaunchServices still calls it a package and Finder
// shows it as one. Reported as a folder, fileproviderd tracks each member as
// its own item: an evict then frees the members and leaves the directory
// local, and QuickLook's thumbnailer reads the local root and pulls the
// whole bundle back ("forcing recursive materialize of demoted package").
// Reported as a package, it is one item whose evict makes the root
// dataless, which the thumbnailer leaves alone.
//
// The store can't ask LaunchServices itself, so the FFI layer installs a
// resolver (Swift's UTType). Without one, as in tests and tools, only the
// snapshot's mark makes a package. The answer is decided once, when a
// record is registered, and then kept on the record: a type registered
// later (an app installed afterwards) never turns an item fileproviderd
// already knows as a folder into a package, which would be an
// itemKindMismatch.

var (
	pkgTypeMu       sync.RWMutex
	pkgTypeResolver func(ext string) string
	pkgTypeCache    map[string]string
)

// SetPackageTypeResolver installs the function that maps a directory name's
// extension (without the dot, lower case) to the UTType identifier of the
// package type it declares, or "" when that extension isn't a package.
// nil removes it. The results are cached for the life of the process.
func SetPackageTypeResolver(f func(ext string) string) {
	pkgTypeMu.Lock()
	defer pkgTypeMu.Unlock()

	pkgTypeResolver = f
	pkgTypeCache = map[string]string{}
}

// packageTypeByName is the package type LaunchServices gives a directory
// called name, "" for none or when no resolver is installed. A name with no
// extension, or only a leading dot (".git"), is never a package.
func packageTypeByName(name string) string {
	ext := filepath.Ext(name)
	if ext == "" || len(ext) == len(name) {
		return ""
	}

	ext = strings.ToLower(ext[1:])

	pkgTypeMu.RLock()
	f := pkgTypeResolver
	t, cached := pkgTypeCache[ext]
	pkgTypeMu.RUnlock()

	if f == nil {
		return ""
	}

	if cached {
		return t
	}

	t = f(ext)

	pkgTypeMu.Lock()
	pkgTypeCache[ext] = t
	pkgTypeMu.Unlock()

	return t
}
