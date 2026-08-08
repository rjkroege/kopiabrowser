package store

// Guards the lock-discipline invariant (documents/design.md §5.2): the store must never
// call into kopia, so its mutex and bbolt transactions are only ever held
// across in-memory and local operations — a minutes-long upload can never block
// FileProvider-facing store access. The store's ONLY permitted kopia dependency
// is the snapshot package, and only for its EntryType constants. This test fails
// if a future edit quietly imports a kopia operation into the store package.

import (
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestStoreDependsOnKopiaOnlyForConstants(t *testing.T) {
	const allowed = "github.com/kopia/kopia/snapshot"

	fset := token.NewFileSet()

	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go") // production sources only
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parsing store package: %v", err)
	}

	for _, pkg := range pkgs {
		for name, file := range pkg.Files {
			for _, imp := range file.Imports {
				path, uerr := strconv.Unquote(imp.Path.Value)
				if uerr != nil {
					t.Fatalf("%s: unparseable import %s", name, imp.Path.Value)
				}

				if strings.HasPrefix(path, "github.com/kopia/kopia") && path != allowed {
					t.Errorf("%s imports %q; the store package may depend on kopia only via %q "+
						"for EntryType constants (documents/design.md §5.2 lock discipline)", name, path, allowed)
				}
			}
		}
	}
}
