package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// fakeReported serves reported sizes keyed "ns/name", counting reads.
type fakeReported struct {
	mu    sync.Mutex
	sizes map[string]int64
	err   error
}

func (f *fakeReported) RepoSize(_ context.Context, ns, name string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, false, f.err
	}
	n, ok := f.sizes[ns+"/"+name]
	return n, ok, nil
}

func (f *fakeReported) NamespaceSizes(_ context.Context, ns string) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]int64{}
	for k, n := range f.sizes {
		if dir, name := filepath.Split(k); filepath.Clean(dir) == ns {
			out[name] = n
		}
	}
	return out, nil
}

func (f *fakeReported) set(key string, n int64) {
	f.mu.Lock()
	f.sizes[key] = n
	f.mu.Unlock()
}

// reportedCounter is alice/one (1000 B on disk) and alice/two (2000 B on
// disk) registered, cached, with the given reports.
func reportedCounter(t *testing.T, rep *fakeReported) (Counter, string) {
	t.Helper()
	root := t.TempDir()
	makeRepo(t, root, "alice", "one", 1000)
	makeRepo(t, root, "alice", "two", 2000)
	return Counter{
		Measure:  diskMeasurer(root),
		Cache:    NewCache(),
		Reported: rep,
		Repos: &fakeRepos{rows: map[string][]registry.Repo{
			"alice": {{ID: repotest.ID("alice", "one"), Namespace: "alice", Name: "one"}, {ID: repotest.ID("alice", "two"), Namespace: "alice", Name: "two"}},
		}},
	}, root
}

// With every repo reported the pool is the sum of the reports, read fresh:
// a new report is seen by the next reader with no invalidation.
func TestNamespaceBytesSumsReportsWhenEveryRepoHasOne(t *testing.T) {
	rep := &fakeReported{sizes: map[string]int64{"alice/one": 10, "alice/two": 20}}
	c, _ := reportedCounter(t, rep)
	ctx := context.Background()
	if got, err := c.NamespaceBytes(ctx, "alice"); err != nil || got != 30 {
		t.Fatalf("NamespaceBytes = %d, %v; want 30 from the reports", got, err)
	}
	rep.set("alice/two", 25)
	if got, _ := c.NamespaceBytes(ctx, "alice"); got != 35 {
		t.Errorf("after a new report = %d; want 35 with no invalidation", got)
	}
}

// A repo without a report is walked; the others are read from theirs.
func TestNamespaceBytesWalksOnlyUnreportedRepos(t *testing.T) {
	rep := &fakeReported{sizes: map[string]int64{"alice/one": 10}}
	c, _ := reportedCounter(t, rep)
	if got, err := c.NamespaceBytes(context.Background(), "alice"); err != nil || got != 10+2000 {
		t.Errorf("NamespaceBytes = %d, %v; want 2010 (report for one, walk for two)", got, err)
	}
}

// Unreadable reports fall back to the walk; a failing registry still fails
// open with an error, as it always has.
func TestNamespaceBytesFallsBackWhenReportsFail(t *testing.T) {
	rep := &fakeReported{sizes: map[string]int64{}, err: errors.New("db down")}
	c, _ := reportedCounter(t, rep)
	if got, err := c.NamespaceBytes(context.Background(), "alice"); err != nil || got != 3000 {
		t.Errorf("NamespaceBytes = %d, %v; want the walk's 3000", got, err)
	}

	c.Cache = NewCache() // drop the walk the first call cached
	c.Repos = &fakeRepos{err: errors.New("registry down")}
	c.Reported = &fakeReported{sizes: map[string]int64{"alice/one": 10, "alice/two": 20}}
	if got, err := c.NamespaceBytes(context.Background(), "alice"); err == nil || got != 0 {
		t.Errorf("registry failure = %d, %v; want 0 with an error (fail open)", got, err)
	}
}

// One repo's size is its report, else the walk.
func TestRepoBytesAt(t *testing.T) {
	rep := &fakeReported{sizes: map[string]int64{"alice/one": 10}}
	c, _ := reportedCounter(t, rep)
	ctx := context.Background()
	if got := c.RepoBytesAt(ctx, "alice", "one"); got != 10 {
		t.Errorf("reported repo = %d; want 10", got)
	}
	if got := c.RepoBytesAt(ctx, "alice", "two"); got != 2000 {
		t.Errorf("unreported repo = %d; want the walk's 2000", got)
	}
	rep.err = errors.New("db down")
	if got := c.RepoBytesAt(ctx, "alice", "one"); got != 1000 {
		t.Errorf("unreadable report = %d; want the walk's 1000", got)
	}
}
