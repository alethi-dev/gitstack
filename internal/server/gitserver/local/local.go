// Package local is the in-process git side: gitserver's operations run
// against bare repos under one directory on this machine. It is the only
// implementation until the git server becomes its own process.
//
// Every exported Server method opens a "gitserver.<Method>" span first
// (tracing.Start), so a slow page's trace shows which git reads it waited
// on. A method that returns a reader or streams to a writer is timed up to
// its return, not through the caller's reads.
package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// Server serves the repos under one root directory, each placed by its
// stable id alone (gsrepo.Dir: <root>/@id/<xx>/<id>.git). A repo's name
// never locates it.
type Server struct {
	root string
	opts options
	// catchUps is where the events of what an operation's catch-ups
	// recorded go (PublishCatchUpsTo); nil sends them to opts.publisher.
	catchUps atomic.Pointer[Publisher]
}

var _ gitserver.Reads = (*Server)(nil)

// New returns a Server for the repos under root.
func New(root string, opts ...Option) *Server {
	s := &Server{root: root}
	for _, o := range opts {
		o(&s.opts)
	}
	return s
}

// path places repo on disk by its stable id. ErrRepoNotFound when the id
// is missing or malformed. It names the repo to repolock (Repo.Bare): a
// read finds its folder through readRepo (readview.go), which is the
// repo's cache, and a write runs in its write's Dir.
func (s *Server) path(repo gitserver.RepoID) (string, error) {
	p, err := gsrepo.Dir(s.root, repo.ID)
	if err != nil {
		return "", gitserver.ErrRepoNotFound
	}
	return p, nil
}

// openBare opens the bare repo at p for reading its objects and refs.
func openBare(p string) (*gogit.Repository, error) {
	return openBareWith(p, cache.NewObjectLRUDefault())
}

// openBareWith is openBare with the cache the repo keeps its objects in.
func openBareWith(p string, objects cache.Object) (*gogit.Repository, error) {
	fs := settledFS{osfs.New(p)}
	r, err := gogit.Open(filesystem.NewStorage(fs, objects), nil)
	if errors.Is(err, gogit.ErrRepositoryNotExists) {
		return nil, gitserver.ErrRepoNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return r, nil
}

// settledFS leaves out of folder listings the files git is still writing.
//
// Lock files: go-git lists refs by reading every file under refs/, the lock
// git holds on a ref while it moves it included: an empty one failed the
// whole listing, and a written one was listed as a branch named main.lock.
// Git allows no ref name to end in .lock.
//
// Packs with no index yet: a pack is placed before its index, and go-git,
// which finds packs by their .pack file, failed every read in between.
//
// Files gone since the folder was read, as git's temporary ones are: the
// wrapped listing failed on one, which go-git took for a repo with no packs.
type settledFS struct{ billy.Filesystem }

func (fs settledFS) ReadDir(path string) ([]os.FileInfo, error) {
	entries, err := os.ReadDir(filepath.Join(fs.Root(), path))
	if err != nil {
		return nil, err
	}
	files := make([]os.FileInfo, 0, len(entries))
	for _, e := range entries {
		f, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	indexed := map[string]bool{}
	for _, f := range files {
		if name, ok := strings.CutSuffix(f.Name(), ".idx"); ok {
			indexed[name] = true
		}
	}
	return slices.DeleteFunc(files, func(f os.FileInfo) bool {
		pack, isPack := strings.CutSuffix(f.Name(), ".pack")
		return strings.HasSuffix(f.Name(), ".lock") || (isPack && strings.HasPrefix(pack, "pack-") && !indexed[pack])
	}), nil
}

// commitObject reads the commit with the full id sha. ErrUnknownRev when
// sha is not a full id or names no commit.
func commitObject(r *gogit.Repository, sha string) (*object.Commit, error) {
	if !plumbing.IsHash(sha) {
		return nil, gitserver.ErrUnknownRev
	}
	c, err := r.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return nil, gitserver.ErrUnknownRev
	}
	return c, nil
}

// RepoDir is where the git side over root keeps repo, for operator and
// dev tooling that must name the folder (the sandbox seeds its demo repo by
// writing into it). The app never needs it: it names repos by RepoID.
func RepoDir(root string, repo gitserver.RepoID) (string, error) {
	return gsrepo.Dir(root, repo.ID)
}
