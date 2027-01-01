package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/buildwarden/buildwarden/"

// kit is what a driver may import of buildwarden's module: the kit's
// boundary (buildwarden's docs/book/src/contributing/structure.md).
var kit = []string{"driver", "driver/buildlink", "driver/drivercmd", "driver/linuxguest",
	"driver/relaysource", "driver/relayvm", "driver/resolvers", "driver/winguest",
	"ledger", "relaycfg"}

// eachGoFile parses every Go file of this repository, tests included, and
// gives it to check.
func eachGoFile(t *testing.T, check func(path string, f *ast.File)) {
	t.Helper()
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
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		check(path, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 10 {
		t.Fatalf("checked %d Go files; the walk missed the repository", checked)
	}
}

// TestImportsStayInsideTheKit fails on any Go file of this repository, a
// test included, that imports a package of buildwarden's module outside the
// kit's boundary.
func TestImportsStayInsideTheKit(t *testing.T) {
	eachGoFile(t, func(path string, f *ast.File) {
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if rest, ok := strings.CutPrefix(p, module); ok && !slices.Contains(kit, rest) {
				t.Errorf("%s imports %s, outside the kit's boundary", path, p)
			}
		}
	})
}

// lookups are the kit's searches for guest files beside the program and in a
// source tree, which are not for a released driver, by package. Find and Bundled
// left the kit with buildwarden's own copies of the drivers; they stay named
// here, so that one that comes back is not used unseen.
var lookups = map[string][]string{
	"driver":             {"GuestBinary", "ModuleRoot", "SetModuleRootForTests"},
	"driver/linuxguest":  {"Seed"},
	"driver/relayvm":     {"Find"},
	"driver/relaysource": {"Bundled"},
}

// TestNoGuestFileLookup holds the driver to being one file: no Go file of
// this repository, a test included, names one of the kit's lookups, so every
// guest file comes from internal/firecracker/guestfiles.
func TestNoGuestFileLookup(t *testing.T) {
	eachGoFile(t, func(file string, f *ast.File) {
		for _, name := range lookupsIn(f) {
			t.Errorf("%s names %s, which searches for files beside the program and in a "+
				"source tree; take them from internal/firecracker/guestfiles", file, name)
		}
	})
}

// lookupsIn are the lookups f names, whatever name it imports their package
// by. A dot import of one of the packages counts as naming it, since a bare
// name in f could then be a lookup.
func lookupsIn(f *ast.File) []string {
	var found []string
	banned := map[string]string{} // the name f gives a package: the package
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		pkg, ok := strings.CutPrefix(p, module)
		if !ok || lookups[pkg] == nil {
			continue
		}
		local := path.Base(p)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." {
			found = append(found, pkg)
		}
		banned[local] = pkg
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok &&
			slices.Contains(lookups[banned[x.Name]], sel.Sel.Name) {
			found = append(found, banned[x.Name]+"."+sel.Sel.Name)
		}
		return true
	})
	return found
}

// The check above sees a lookup under the package's own name, under another
// and through a dot import, and nothing in what the driver does use.
func TestLookupsIn(t *testing.T) {
	for src, want := range map[string]string{
		`import "github.com/buildwarden/buildwarden/driver"
		var p, _ = driver.GuestBinary("warden-io", "linux", "amd64")`: "driver.GuestBinary",
		`import kit "github.com/buildwarden/buildwarden/driver/linuxguest"
		var seed = kit.Seed`: "driver/linuxguest.Seed",
		`import . "github.com/buildwarden/buildwarden/driver/relayvm"`: "driver/relayvm",
		`import "github.com/buildwarden/buildwarden/driver/linuxguest"
		var seed = linuxguest.SeedFrom`: "",
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(lookupsIn(f), " "); got != want {
			t.Errorf("%s: found %q, want %q", src, got, want)
		}
	}
}
