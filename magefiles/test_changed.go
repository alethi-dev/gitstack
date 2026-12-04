//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pkg/errors"
)

// changedTestProcs is how many packages `mage test changed` runs at once
// unless GITSTACK_TEST_PROCS says otherwise. It is the run an agent makes
// while other agents and worktrees test on the same machine, so it stays
// small; CI runs the whole suite on land.
const changedTestProcs = 2

// testChanged runs the unit tests of the Go packages this branch changes:
// every file that differs from the merge base with origin/main, committed
// or not, plus untracked files. args are extra go test flags (e.g. -run).
func testChanged(ctx context.Context, root string, args []string) error {
	files, err := changedFiles(ctx, root)
	if err != nil {
		return err
	}
	pkgs, skipped := packagesForFiles(root, files)
	for _, s := range skipped {
		fmt.Println("mage test changed:", s)
	}
	if len(pkgs) == 0 {
		fmt.Println("mage test changed: no Go package changed since origin/main")
		return nil
	}
	procs := changedTestProcs
	if os.Getenv(testProcsEnv) != "" {
		if procs, err = testProcs(); err != nil {
			return err
		}
	}
	fmt.Printf("mage test changed: %s\n", strings.Join(pkgs, " "))
	return testUnit(ctx, root, procs, append(pkgs, args...))
}

// changedFiles is the repo-relative paths that differ from the merge base
// of HEAD and origin/main (falling back to main), in commits or in the
// working tree, and the untracked files git does not ignore.
func changedFiles(ctx context.Context, root string) ([]string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", args...).Output()
		if err != nil {
			return "", errors.Wrapf(err, "git %s", strings.Join(args, " "))
		}
		return string(out), nil
	}
	base, err := git("-C", root, "merge-base", "HEAD", "origin/main")
	if err != nil {
		if base, err = git("-C", root, "merge-base", "HEAD", "main"); err != nil {
			return nil, err
		}
	}
	diff, err := git("-C", root, "diff", "--name-only", strings.TrimSpace(base))
	if err != nil {
		return nil, err
	}
	untracked, err := git("-C", root, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	return strings.Fields(diff + "\n" + untracked), nil
}

// packagesForFiles maps changed files to the Go packages whose tests cover
// them, as ./-prefixed patterns, sorted. A file belongs to the nearest
// directory at or above it that holds Go files, ignoring the parts go
// ignores (testdata, and names starting with . or _), so a golden or an
// embedded asset tests the package that reads it. Files that no package
// here covers come back as notes: the magefiles module, the integration
// suite (build-tagged out of unit runs), and anything outside every
// package.
func packagesForFiles(root string, files []string) (pkgs, notes []string) {
	seen := map[string]bool{}
	var magefiles, integration bool
	for _, f := range files {
		f = filepath.ToSlash(f)
		switch {
		case strings.HasPrefix(f, "magefiles/"):
			magefiles = true
			continue
		case strings.HasPrefix(f, "test/integration/"):
			integration = true
			continue
		case strings.Contains("/"+f, "/node_modules/"):
			continue
		}
		dir := goVisibleDir(path.Dir(f))
		for {
			if hasGoFiles(filepath.Join(root, filepath.FromSlash(dir))) {
				seen[dir] = true
				break
			}
			if dir == "." {
				break
			}
			dir = path.Dir(dir)
		}
	}
	for dir := range seen {
		if dir == "." {
			pkgs = append(pkgs, ".")
		} else {
			pkgs = append(pkgs, "./"+dir)
		}
	}
	sort.Strings(pkgs)
	if magefiles {
		notes = append(notes, "magefiles changed: check them with `cd magefiles && go vet -tags mage ./... && go test -tags mage ./...`")
	}
	if integration {
		notes = append(notes, "test/integration changed: run the tests you touched with `mage test integration -run <TestName>`")
	}
	return pkgs, notes
}

// goVisibleDir is dir cut at the first part go ignores when it lists
// packages: testdata, or a name starting with . or _.
func goVisibleDir(dir string) string {
	parts := strings.Split(dir, "/")
	for i, p := range parts {
		if p == "testdata" || (p != "." && (strings.HasPrefix(p, ".") || strings.HasPrefix(p, "_"))) {
			if i == 0 {
				return "."
			}
			return strings.Join(parts[:i], "/")
		}
	}
	return dir
}

// hasGoFiles reports whether dir holds a .go file of its own.
func hasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			return true
		}
	}
	return false
}
