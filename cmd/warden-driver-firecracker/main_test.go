package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// kit is what a driver may import of buildwarden's module: the kit's
// boundary (buildwarden's docs/book/src/contributing/structure.md).
var kit = []string{"driver", "driver/buildlink", "driver/drivercmd", "driver/linuxguest",
	"driver/relaysource", "driver/relayvm", "driver/resolvers", "driver/winguest",
	"ledger", "relaycfg"}

// TestImportsStayInsideTheKit fails on any Go file of this repository, a
// test included, that imports a package of buildwarden's module outside the
// kit's boundary.
func TestImportsStayInsideTheKit(t *testing.T) {
	const module = "github.com/buildwarden/buildwarden/"
	root := filepath.Join("..", "..")
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") ||
			d.IsDir() && d.Name() == "dist" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		checked++
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if rest, ok := strings.CutPrefix(p, module); ok && !slices.Contains(kit, rest) {
				t.Errorf("%s imports %s, outside the kit's boundary", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 10 {
		t.Fatalf("checked %d Go files; the walk missed the repository", checked)
	}
}
