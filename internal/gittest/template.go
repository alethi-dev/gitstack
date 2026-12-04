package gittest

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// Template is a fixture directory built once per test binary, on first use,
// and copied for every test that asks for it. Build it with the same git
// commands the test would have run; a copy is indistinguishable from a
// fresh build except that commit ids and dates repeat across tests.
//
// The build's value (a commit id, say) is handed back with every copy, so
// it must not hold paths inside the template directory. A package that
// uses templates removes them after its tests with Run in TestMain.
type Template[T any] struct {
	build func(t *testing.T, dir string) T
	once  sync.Once
	dir   string
	val   T
	ok    bool
}

// NewTemplate returns a template that build populates. build runs at most
// once, inside the first test that copies the template, and writes into
// dir (an existing empty directory). If it fails, that test fails and
// every later copy fails too.
func NewTemplate[T any](build func(t *testing.T, dir string) T) *Template[T] {
	return &Template[T]{build: build}
}

var (
	running atomic.Bool // set by Run
	builtMu sync.Mutex
	built   []string
)

// Copy gives t a private copy of the template and returns its directory and
// the build's value. Absolute paths into the template (a remote URL, a
// worktree link) are rewritten to point into the copy, so copies share no
// state with the template or with each other.
func (tp *Template[T]) Copy(t *testing.T) (string, T) {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "fixture")
	return dst, tp.CopyTo(t, dst)
}

// CopyTo is Copy into dst, which must not exist; its parent must. The copy
// is not removed after the test unless dst is inside t.TempDir().
func (tp *Template[T]) CopyTo(t *testing.T, dst string) T {
	t.Helper()
	if !running.Load() {
		t.Fatal("gittest: templates need TestMain to call gittest.Run, which removes them after the tests")
	}
	tp.once.Do(func() {
		dir, err := os.MkdirTemp("", "gittest-template-")
		if err != nil {
			t.Fatalf("template dir: %v", err)
		}
		builtMu.Lock()
		built = append(built, dir)
		builtMu.Unlock()
		tp.dir = dir
		tp.val = tp.build(t, dir)
		tp.ok = true
	})
	if !tp.ok {
		t.Fatal("gittest: template build failed (see the first test that used it)")
	}
	if err := copyTree(tp.dir, dst); err != nil {
		t.Fatalf("copy template: %v", err)
	}
	if err := repointPaths(tp.dir, dst); err != nil {
		t.Fatalf("copy template: %v", err)
	}
	return tp.val
}

// Run runs the package's tests and then removes every template they built.
// Call it from TestMain: os.Exit(gittest.Run(m)).
func Run(m *testing.M) int {
	running.Store(true)
	code := m.Run()
	builtMu.Lock()
	defer builtMu.Unlock()
	for _, dir := range built {
		_ = os.RemoveAll(dir)
	}
	built = nil
	return code
}

// copyTree copies the directory src to dst, which must not exist. It clones
// the tree copy-on-write where the platform can and copies it otherwise.
func copyTree(src, dst string) error {
	if cloneTree(src, dst) == nil {
		return nil
	}
	_ = os.RemoveAll(dst) // a failed clone may leave a partial tree
	return walkCopy(src, dst)
}

// walkCopy copies the directory src to dst file by file.
func walkCopy(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(target, info.Mode().Perm())
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, body, info.Mode().Perm())
		}
	})
}

// pathFiles are the files git writes absolute paths into: repository and
// worktree config (remote URLs), the gitdir links between a linked worktree
// and its repository, and object alternates.
var pathFiles = map[string]bool{
	"config": true, "config.worktree": true, "gitdir": true, ".git": true,
	"alternates": true, "FETCH_HEAD": true,
}

// repointPaths rewrites absolute paths into the template (in either its
// given or its symlink-resolved form, since git records both) to point into
// the copy. A path found in any other file fails the copy rather than let
// a copy quietly share state with the template. Object files are skipped:
// they are compressed and hold only content.
func repointPaths(template, copyDir string) error {
	type pair struct{ from, to []byte }
	pairs := []pair{{[]byte(template), []byte(copyDir)}}
	if real, err := filepath.EvalSymlinks(template); err == nil && real != template {
		realCopy, err := filepath.EvalSymlinks(copyDir)
		if err != nil {
			return err
		}
		// The resolved form first: it usually ends with the given form
		// (/private/var/... against /var/...).
		pairs = append([]pair{{[]byte(real), []byte(realCopy)}}, pairs...)
	}
	return filepath.WalkDir(copyDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "objects" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		changed := false
		for _, p := range pairs {
			if bytes.Contains(body, p.from) {
				body = bytes.ReplaceAll(body, p.from, p.to)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if !pathFiles[d.Name()] {
			return fmt.Errorf("%s holds the template's path and is not a file gittest knows how to repoint", path)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(path, body, info.Mode().Perm())
	})
}
