package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gs is Apache-2.0 and the server AGPL-3.0 (LICENSING.md). A package under
// one of the Apache paths LICENSING.md lists, its tests included, may import
// only packages under those paths. gs's own packages are Apache, so gs is
// then built only from Apache code, and an import that would pull AGPL code
// into it fails here until someone decides that package is Apache too.
func TestApachePathsImportOnlyApache(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	root := filepath.Join("..", "..")
	doc, err := os.ReadFile(filepath.Join(root, "LICENSING.md"))
	if err != nil {
		t.Fatal(err)
	}
	paths := apachePaths(t, string(doc))

	cmd := exec.Command("go", "list", "-f",
		"{{.ImportPath}} {{join .Imports \" \"}} {{join .TestImports \" \"}} {{join .XTestImports \" \"}}", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const module = "github.com/alethi-dev/gitstack/"
	checked := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		pkg, ok := strings.CutPrefix(fields[0], module)
		if !ok || !underAny(pkg, paths) {
			continue
		}
		checked++
		for _, imp := range fields[1:] {
			rel, ok := strings.CutPrefix(imp, module)
			if ok && !underAny(rel, paths) {
				t.Errorf("%s (Apache-2.0) imports %s, which LICENSING.md doesn't list as Apache-2.0; drop the import or add the package to the list", pkg, rel)
			}
		}
	}
	if checked == 0 {
		t.Fatal("go list found no packages under LICENSING.md's Apache paths")
	}
}

// apachePaths reads the list between LICENSING.md's apache-paths markers.
func apachePaths(t *testing.T, doc string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(doc, "<!-- apache-paths")
	list, _, ok2 := strings.Cut(rest, "<!-- /apache-paths -->")
	if !ok || !ok2 {
		t.Fatal("LICENSING.md has no apache-paths list")
	}
	var paths []string
	for _, line := range strings.Split(list, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok {
			paths = append(paths, strings.Trim(p, "`"))
		}
	}
	if len(paths) == 0 {
		t.Fatal("LICENSING.md's apache-paths list is empty")
	}
	return paths
}

func underAny(rel string, paths []string) bool {
	for _, p := range paths {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// THIRD_PARTY_NOTICES.md, which gs's archives and the server image ship,
// must reproduce the license of every Go module the two binaries are built
// from and of every npm package the UI depends on. A new dependency fails
// here until `go run ./release/notices` regenerates the file.
func TestNoticesCoverEveryDependency(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	root := filepath.Join("..", "..")
	notices, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatal(err)
	}
	listed := func(name, kind string) bool {
		return strings.Contains(string(notices), "\n## "+name+" ("+kind)
	}

	cmd := exec.Command("go", "list", "-deps", "-f",
		"{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}", "./cmd/gs", "./cmd/gitstack-server")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, mod := range strings.Fields(string(out)) {
		if !listed(mod, "Go module") {
			t.Errorf("THIRD_PARTY_NOTICES.md has no license for Go module %s; run go run ./release/notices", mod)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, "ui", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	for name := range pkg.Dependencies {
		if !listed(name, "npm package") {
			t.Errorf("THIRD_PARTY_NOTICES.md has no license for npm package %s; run bun install in ui, then go run ./release/notices", name)
		}
	}
}
