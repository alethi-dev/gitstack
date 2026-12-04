// Package repolocktest holds a repo's write lock for tests that stand in
// for a writer (an operation must wait for it, or a read must not), and
// gives the tests of hook and review logic over plain folders a lock per
// folder (Folders) in place of a storage core.
package repolocktest

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// HoldWrite takes the write the backend in use hands out for the repo
// whose folder is bare (repolock.Acquire, with the id the folder is named
// for: "<id>.git"), and returns its release: the repo's lease under a
// test's storage core, the folder's lock under Folders. It panics when the
// write cannot be taken.
func HoldWrite(bare string) (release func()) {
	id := strings.TrimSuffix(filepath.Base(bare), ".git")
	w, err := repolock.Acquire(context.Background(), repolock.Repo{ID: id, Bare: bare})
	if err != nil {
		panic(err)
	}
	return func() { w.End(context.Background()) }
}

// Folders is a repolock backend for tests of the logic around git (the
// hooks, the review engine) over plain bare repos: one in-process mutex
// per folder (Repo.Bare), whose write runs git in that folder. It keeps
// no repos and serves no reads, so code that needs a storage core fails
// with repolock.ErrNoBackend under it.
var Folders repolock.Locker = folders{}

// MainFolders runs run with Folders as repolock's backend, for a
// package's TestMain.
func MainFolders(run func() int) int {
	defer repolock.Use(Folders)()
	return run()
}

type folders struct{}

var (
	foldersMu sync.Mutex
	locks     = map[string]*sync.Mutex{}
)

func (folders) Acquire(_ context.Context, repo repolock.Repo) (repolock.Write, error) {
	if repo.Bare == "" {
		return nil, errors.New("repolocktest: a folder lock needs the repo's folder (Repo.Bare)")
	}
	foldersMu.Lock()
	m, ok := locks[repo.Bare]
	if !ok {
		m = new(sync.Mutex)
		locks[repo.Bare] = m
	}
	foldersMu.Unlock()
	m.Lock()
	return &folderWrite{dir: repo.Bare, m: m}, nil
}

// folderWrite holds one folder's mutex.
type folderWrite struct {
	dir  string
	m    *sync.Mutex
	once sync.Once
}

func (w *folderWrite) Dir() string                                 { return w.dir }
func (w *folderWrite) Context(ctx context.Context) context.Context { return ctx }

func (w *folderWrite) End(context.Context) error {
	w.once.Do(w.m.Unlock)
	return nil
}
