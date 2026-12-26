package local

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
)

// openRepo is a repo opened for go-git's object reads, for one reader at a
// time: go-git fills its pack index without a lock.
type openRepo struct {
	*gogit.Repository
	bare    string
	packs   []string // nil when it must not be kept
	objects cache.Object
}

// openRepos keeps repos open between reads, by folder. go-git decodes every
// pack's whole index on a repo's first object read, which for one file of a
// large repo costs many times the read itself. A sync.Pool per folder lets
// the garbage collector take back the ones no read is using.
var openRepos sync.Map // folder -> *sync.Pool of *openRepo

// borrowRepo opens the bare repo at bare, or takes one an earlier read left
// open while the folder's packs are the same. Refs and loose objects are
// read from disk each time, and a pack is named by its content, so the pack
// names are all that can go stale. The caller gives it back once nothing
// reads through it, or drops it after an error.
func borrowRepo(bare string) (*openRepo, error) {
	// Listed before the repo is opened: a pack that lands in between makes
	// the next read open it again.
	packs := packNames(bare)
	if pool, ok := openRepos.Load(bare); ok {
		if r, _ := pool.(*sync.Pool).Get().(*openRepo); r != nil && packs != nil && slices.Equal(r.packs, packs) {
			return r, nil
		}
	}
	objects := cache.NewObjectLRUDefault()
	r, err := openBareWith(bare, objects)
	if err != nil {
		return nil, err
	}
	// go-git loads the index once and keeps what it got when a pack's fails
	// to load, so load it here: a repo that is missing some is not kept.
	if err := r.Storer.HasEncodedObject(plumbing.ZeroHash); !errors.Is(err, plumbing.ErrObjectNotFound) {
		packs = nil
	}
	return &openRepo{Repository: r, bare: bare, packs: packs, objects: objects}, nil
}

// giveBack leaves r open for the next read of its folder, without the
// objects this one read: only the pack index is worth its memory.
func (r *openRepo) giveBack() {
	if r.packs == nil {
		return
	}
	r.objects.Clear()
	pool, _ := openRepos.LoadOrStore(r.bare, &sync.Pool{})
	pool.(*sync.Pool).Put(r)
}

// packNames lists the files of bare's pack folder, sorted. nil when it
// cannot be read or is empty: such a repo has no index worth keeping.
func packNames(bare string) []string {
	files, err := os.ReadDir(filepath.Join(bare, "objects", "pack"))
	if err != nil {
		return nil
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name())
	}
	return names
}
