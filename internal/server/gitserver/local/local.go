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
	fs := noLocksFS{osfs.New(p)}
	r, err := gogit.Open(filesystem.NewStorage(fs, cache.NewObjectLRUDefault()), nil)
	if errors.Is(err, gogit.ErrRepositoryNotExists) {
		return nil, gitserver.ErrRepoNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return r, nil
}

// noLocksFS leaves lock files out of folder listings. go-git lists refs by
// reading every file under refs/, the lock git holds on a ref while it
// moves it included: an empty one failed the whole listing, and a written
// one was listed as a branch named main.lock. Git allows no ref name to end
// in .lock.
type noLocksFS struct{ billy.Filesystem }

func (fs noLocksFS) ReadDir(path string) ([]os.FileInfo, error) {
	files, err := fs.Filesystem.ReadDir(path)
	return slices.DeleteFunc(files, func(f os.FileInfo) bool { return strings.HasSuffix(f.Name(), ".lock") }), err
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
