package fixtures

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// Tests that build a bare repo at some path read it through the git side
// like the server does: LocalAt and RepoAt place it (by symlink) under a
// root of its own (repocachetest.Root, so a storage core of the test's own
// serves it) as a repo id unique to the test run, so caches keyed by repo
// id start cold for every fixture.

type placed struct {
	srv  *local.Server
	repo gitserver.RepoID
	at   string // the link to bare under the placed root
}

var (
	placements sync.Map // bare -> placed
	placeSeq   atomic.Int64
)

func place(t testing.TB, bare string) placed {
	t.Helper()
	if p, ok := placements.Load(bare); ok {
		return p.(placed)
	}
	abs, err := filepath.Abs(bare)
	if err != nil {
		t.Fatal(err)
	}
	root := repocachetest.Root(t)
	ns := "r" + strconv.FormatInt(placeSeq.Add(1), 10)
	at := repotest.Path(root, ns, "repo")
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(abs, at); err != nil {
		t.Fatal(err)
	}
	p := placed{srv: local.New(root), repo: repotest.RepoID(ns, "repo"), at: at}
	storetest.UseRepoID(t, abs, p.repo.ID)
	placements.Store(bare, p)
	t.Cleanup(func() { placements.Delete(bare) })
	return p
}

// LocalAt is the git side over the repo at bare.
func LocalAt(t testing.TB, bare string) *local.Server { return place(t, bare).srv }

// RepoAt is the repo id LocalAt knows bare by.
func RepoAt(t testing.TB, bare string) gitserver.RepoID { return place(t, bare).repo }
