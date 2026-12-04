package entitycache

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

type testKind struct{}

func key(id string) Key { return Key{Kind: testKind{}, ID: id} }

// request is a new request's context: the cache serves only contexts that
// carry a memo.
func request() context.Context { return reqmemo.With(context.Background()) }

// loader counts its loads and answers the value it holds.
type loader struct {
	n   atomic.Int32
	val atomic.Value // []string
}

func newLoader(v ...string) *loader {
	l := &loader{}
	l.val.Store(v)
	return l
}

func (l *loader) set(v ...string) { l.val.Store(v) }

func (l *loader) lookup(id string, reads Set) Lookup[[]string] {
	return Lookup[[]string]{
		Key: key(id), Reads: reads, Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) {
			l.n.Add(1)
			return slices.Clone(l.val.Load().([]string)), true
		},
	}
}

func (l *loader) loads() int { return int(l.n.Load()) }

func TestLoadKeepsAcrossRequests(t *testing.T) {
	c := New(Options{})
	l := newLoader("alice")
	Load(request(), c, l.lookup("u1", Of(Users)))
	got := Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 1 || got[0] != "alice" {
		t.Fatalf("loads = %d, got %v; want one load and the kept value", l.loads(), got)
	}
	if s := c.Stats(); s.Hits != 1 || s.Misses != 1 || s.Entries != 1 {
		t.Fatalf("stats %+v; want 1 hit, 1 miss, 1 entry", s)
	}
}

// Without a request memo (a job, a boot step), with a nil cache, Load reads
// every time and keeps nothing.
func TestLoadOutsideARequestReads(t *testing.T) {
	c := New(Options{})
	l := newLoader("alice")
	Load(context.Background(), c, l.lookup("u1", Of(Users)))
	Load(context.Background(), c, l.lookup("u1", Of(Users)))
	var off *Cache
	Load(request(), off, l.lookup("u1", Of(Users)))
	off.Wrote("users")
	off.Flush()
	if l.loads() != 3 || c.Stats().Entries != 0 {
		t.Fatalf("loads = %d, entries %d; want 3 reads and nothing kept", l.loads(), c.Stats().Entries)
	}
}

// Every caller gets its own copy: changing it changes neither the cache's
// nor the next caller's.
func TestLoadCopiesInAndOut(t *testing.T) {
	c := New(Options{})
	l := newLoader("orig")
	first := Load(request(), c, l.lookup("u1", Of(Users)))
	first[0] = "first caller"
	second := Load(request(), c, l.lookup("u1", Of(Users)))
	if second[0] != "orig" {
		t.Fatalf("second caller got %v; want [orig]", second)
	}
}

// A write to a table drops what was read from it, and only that; a table
// no lookup reads drops nothing; a statement the driver could not read
// drops everything.
func TestWroteDropsByTable(t *testing.T) {
	c := New(Options{})
	user, repo := newLoader("alice"), newLoader("acme/app")
	fill := func() {
		Load(request(), c, user.lookup("u1", Of(Users)))
		Load(request(), c, repo.lookup("acme/app", Of(Repos, RepoGrants, Users)))
	}
	fill()
	c.Wrote("devices")
	c.Wrote("feedback")
	fill()
	if user.loads() != 1 || repo.loads() != 1 {
		t.Fatalf("loads %d, %d after writes to uncached tables; want 1, 1", user.loads(), repo.loads())
	}
	c.Wrote("repo_grants")
	fill()
	if user.loads() != 1 || repo.loads() != 2 {
		t.Fatalf("loads %d, %d after a grant write; want the repo reloaded only", user.loads(), repo.loads())
	}
	c.Wrote("users")
	fill()
	if user.loads() != 2 || repo.loads() != 3 {
		t.Fatalf("loads %d, %d after a user write; want both reloaded (a repo's grants join users)", user.loads(), repo.loads())
	}
	c.Wrote("")
	fill()
	if user.loads() != 3 || repo.loads() != 4 {
		t.Fatalf("loads %d, %d after a statement of no known table; want both reloaded", user.loads(), repo.loads())
	}
}

// A write to repos drops values read from repo_grants alone: a rename or
// delete of a repo carries its grants by a foreign key action.
func TestWroteFollowsCascades(t *testing.T) {
	c := New(Options{})
	grants := newLoader("g")
	Load(request(), c, grants.lookup("g", Of(RepoGrants)))
	c.Wrote("repos")
	Load(request(), c, grants.lookup("g", Of(RepoGrants)))
	if grants.loads() != 2 {
		t.Fatalf("loads = %d; want the grants reloaded after a repos write", grants.loads())
	}
}

// A load that a write overtook answers its caller and is not kept: it may
// have read the row before the write.
func TestLoadRacedByAWriteIsNotKept(t *testing.T) {
	c := New(Options{})
	var n int
	racy := Lookup[[]string]{
		Key: key("u1"), Reads: Of(Users), Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) {
			n++
			if n == 1 {
				c.Wrote("users") // the write lands while the first load reads
				return []string{"old"}, true
			}
			return []string{"new"}, true
		},
	}
	if got := Load(request(), c, racy); got[0] != "old" {
		t.Fatalf("first load = %v; want its own read", got)
	}
	if got := Load(request(), c, racy); got[0] != "new" || n != 2 {
		t.Fatalf("second load = %v after %d loads; want a fresh read, not the raced one", got, n)
	}
	// A write to another table does not void the load.
	n = 0
	other := racy
	other.Key = key("u2")
	other.Load = func() ([]string, bool) {
		n++
		c.Wrote("repos")
		return []string{"kept"}, true
	}
	Load(request(), c, other)
	Load(request(), c, other)
	if n != 1 {
		t.Fatalf("loads = %d; want the value kept across a write to a table it does not read", n)
	}
}

// A load that says its value may not be kept (a failed read) is read again
// next time.
func TestLoadNotKept(t *testing.T) {
	c := New(Options{})
	var n int
	failing := Lookup[[]string]{
		Key: key("u1"), Reads: Of(Users), Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) { n++; return nil, false },
	}
	Load(request(), c, failing)
	Load(request(), c, failing)
	if n != 2 {
		t.Fatalf("loads = %d; want 2", n)
	}
}

// Concurrent misses on one key load once; the others wait and take a copy.
func TestConcurrentMissesLoadOnce(t *testing.T) {
	c := New(Options{})
	release := make(chan struct{})
	var n atomic.Int32
	slow := Lookup[[]string]{
		Key: key("u1"), Reads: Of(Users), Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) {
			n.Add(1)
			<-release
			return []string{"alice"}, true
		},
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := Load(request(), c, slow); got[0] != "alice" {
				t.Errorf("got %v", got)
			}
		}()
	}
	for {
		c.mu.Lock()
		_, out := c.loading[key("u1")]
		c.mu.Unlock()
		if out {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond) // let the others queue behind it
	close(release)
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("loads = %d; want 1", n.Load())
	}
}

// A waiter whose load was overtaken by a write loads itself rather than
// share the raced read.
func TestWaiterLoadsAgainWhenNothingWasKept(t *testing.T) {
	c := New(Options{})
	release := make(chan struct{})
	var n atomic.Int32
	l := Lookup[[]string]{
		Key: key("u1"), Reads: Of(Users), Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) {
			if n.Add(1) == 1 {
				<-release
				return []string{"old"}, true
			}
			return []string{"new"}, true
		},
	}
	first := make(chan []string)
	go func() { first <- Load(request(), c, l) }()
	for n.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	second := make(chan []string)
	go func() { second <- Load(request(), c, l) }()
	time.Sleep(10 * time.Millisecond)
	c.Wrote("users")
	close(release)
	if got := <-first; got[0] != "old" {
		t.Fatalf("first = %v", got)
	}
	if got := <-second; got[0] != "new" {
		t.Fatalf("waiter = %v; want its own read after the write", got)
	}
}

// A value read by one key is kept under its aliases too, and a write drops
// it under all of them.
func TestAliases(t *testing.T) {
	c := New(Options{})
	l := newLoader("alice")
	byULID := l.lookup("ulid:u1", Of(Users))
	byULID.Also = func([]string) []Key { return []Key{key("handle:alice")} }
	Load(request(), c, byULID)
	Load(request(), c, l.lookup("handle:alice", Of(Users)))
	if l.loads() != 1 {
		t.Fatalf("loads = %d; want the alias served from the first load", l.loads())
	}
	c.Wrote("users")
	Load(request(), c, l.lookup("handle:alice", Of(Users)))
	if l.loads() != 2 {
		t.Fatalf("loads = %d; want the alias dropped with its value", l.loads())
	}
}

// The cache keeps at most MaxEntries values, dropping the least recently
// used.
func TestEvictsLeastRecentlyUsed(t *testing.T) {
	c := New(Options{MaxEntries: 2})
	a, b, d := newLoader("a"), newLoader("b"), newLoader("d")
	Load(request(), c, a.lookup("a", Of(Users)))
	Load(request(), c, b.lookup("b", Of(Users)))
	Load(request(), c, a.lookup("a", Of(Users))) // a is now the most recent
	Load(request(), c, d.lookup("d", Of(Users))) // evicts b
	Load(request(), c, a.lookup("a", Of(Users)))
	Load(request(), c, b.lookup("b", Of(Users)))
	if a.loads() != 1 || b.loads() != 2 {
		t.Fatalf("loads a=%d b=%d; want a kept and b evicted", a.loads(), b.loads())
	}
	if s := c.Stats(); s.Entries != 2 || s.Evictions != 2 {
		t.Fatalf("stats %+v; want 2 entries, 2 evictions", s)
	}
}

// A value is kept at most TTL, and until its own Until when that is
// sooner.
func TestTTLAndUntil(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New(Options{TTL: time.Minute, Now: func() time.Time { return now }})
	l := newLoader("v")
	Load(request(), c, l.lookup("a", Of(Users)))
	now = now.Add(59 * time.Second)
	Load(request(), c, l.lookup("a", Of(Users)))
	if l.loads() != 1 {
		t.Fatalf("loads = %d before the TTL; want 1", l.loads())
	}
	now = now.Add(time.Second)
	Load(request(), c, l.lookup("a", Of(Users)))
	if l.loads() != 2 {
		t.Fatalf("loads = %d at the TTL; want a reload", l.loads())
	}

	graced := l.lookup("plan", Of(AccountPlans))
	ends := now.Add(10 * time.Second)
	graced.Until = func([]string) time.Time { return ends }
	Load(request(), c, graced)
	now = now.Add(9 * time.Second)
	Load(request(), c, graced)
	now = now.Add(time.Second)
	Load(request(), c, graced)
	if l.loads() != 4 {
		t.Fatalf("loads = %d; want the graced value kept until its Until, then reloaded", l.loads())
	}
}

// fakeVersions is a Versions source the test bumps by hand, as another
// process's write would through the triggers.
type fakeVersions struct {
	mu    sync.Mutex
	v     map[string]int64
	err   error
	reads int
}

func (f *fakeVersions) read(context.Context) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string]int64, len(f.v))
	for k, v := range f.v {
		out[k] = v
	}
	return out, nil
}

func (f *fakeVersions) bump(table string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v[table]++
}

// Each request reads the versions once, at its first lookup, and drops
// what the cache holds from a table whose version moved: a write from
// another process holds from the next request.
func TestVersionsReadOnceARequest(t *testing.T) {
	vs := &fakeVersions{v: map[string]int64{}}
	c := New(Options{Versions: vs.read})
	user, repo := newLoader("alice"), newLoader("acme/app")

	ctx := request()
	Load(ctx, c, user.lookup("u1", Of(Users)))
	Load(ctx, c, repo.lookup("r", Of(Repos)))
	Load(ctx, c, user.lookup("u1", Of(Users)))
	reqmemo.Clear(ctx) // a write in the request does not read them again
	Load(ctx, c, user.lookup("u1", Of(Users)))
	if vs.reads != 1 {
		t.Fatalf("version reads = %d in one request; want 1", vs.reads)
	}

	vs.bump("repos")
	user.set("alice, changed elsewhere")
	ctx = request()
	got := Load(ctx, c, user.lookup("u1", Of(Users)))
	Load(ctx, c, repo.lookup("r", Of(Repos)))
	if vs.reads != 2 || repo.loads() != 2 || user.loads() != 1 || got[0] != "alice" {
		t.Fatalf("reads %d, repo loads %d, user loads %d (got %v); want the repo dropped and the user kept",
			vs.reads, repo.loads(), user.loads(), got)
	}

	vs.bump("users")
	if got := Load(request(), c, user.lookup("u1", Of(Users))); got[0] != "alice, changed elsewhere" {
		t.Fatalf("after another process's write: %v; want the new value", got)
	}
}

// A request whose version read fails reads the database for everything and
// keeps nothing: it cannot know what changed.
func TestVersionsReadFailureBypasses(t *testing.T) {
	vs := &fakeVersions{v: map[string]int64{}}
	c := New(Options{Versions: vs.read})
	l := newLoader("alice")
	Load(request(), c, l.lookup("u1", Of(Users)))
	vs.err = errors.New("database is locked")
	ctx := request()
	Load(ctx, c, l.lookup("u1", Of(Users)))
	Load(ctx, c, l.lookup("u2", Of(Users)))
	if l.loads() != 3 || vs.reads != 2 {
		t.Fatalf("loads %d, version reads %d; want every lookup read and the versions tried once", l.loads(), vs.reads)
	}
	vs.err = nil
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 3 {
		t.Fatalf("loads = %d; want the kept value once the versions read", l.loads())
	}
}

// Suspended (the Postgres listener lost its connection), the cache serves
// nothing and keeps nothing; Resume starts it again from empty.
func TestSuspendAndResume(t *testing.T) {
	c := New(Options{})
	l := newLoader("alice")
	Load(request(), c, l.lookup("u1", Of(Users)))
	c.Suspend()
	Load(request(), c, l.lookup("u1", Of(Users)))
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 3 || c.Stats().Entries != 0 {
		t.Fatalf("loads %d, entries %d while suspended; want every read and nothing kept", l.loads(), c.Stats().Entries)
	}
	c.Resume()
	Load(request(), c, l.lookup("u1", Of(Users)))
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 4 {
		t.Fatalf("loads = %d after Resume; want one more read, then hits", l.loads())
	}
}

// A load that started before Suspend is not kept, even if it ends after
// Resume.
func TestLoadAcrossSuspendIsNotKept(t *testing.T) {
	c := New(Options{})
	var n int
	l := Lookup[[]string]{
		Key: key("u1"), Reads: Of(Users), Clone: slices.Clone[[]string],
		Load: func() ([]string, bool) {
			n++
			if n == 1 {
				c.Suspend()
				c.Resume()
			}
			return []string{"v"}, true
		},
	}
	Load(request(), c, l)
	Load(request(), c, l)
	if n != 2 {
		t.Fatalf("loads = %d; want the load across the suspension dropped", n)
	}
}

func TestOfAndTables(t *testing.T) {
	if len(Tables) != int(numTables) {
		t.Fatalf("Tables lists %d, the constants %d", len(Tables), numTables)
	}
	s := Of(Users, Repos)
	if !s.has(Users) || !s.has(Repos) || s.has(RepoGrants) {
		t.Fatalf("Of(Users, Repos) = %b", s)
	}
}

// LoadMany serves the keys it holds and loads the rest in one read, keeping
// each value on its own, misses included; a load that a write overtook or
// that may not be kept answers its caller and keeps nothing.
func TestLoadMany(t *testing.T) {
	c := New(Options{})
	var loads [][]Key
	many := func(keep bool) Many[[]string] {
		return Many[[]string]{
			Keys: []Key{key("a"), key("b"), key("a"), key("c")}, Reads: Of(Users), Clone: slices.Clone[[]string],
			Load: func(missing []Key) (map[Key][]string, bool) {
				loads = append(loads, missing)
				out := map[Key][]string{}
				for _, k := range missing {
					out[k] = []string{k.ID}
				}
				return out, keep
			},
		}
	}
	l := newLoader("a, alone")
	Load(request(), c, l.lookup("a", Of(Users)))
	got := LoadMany(request(), c, many(true))
	if len(got) != 3 || got[key("a")][0] != "a, alone" || got[key("c")][0] != "c" {
		t.Fatalf("LoadMany = %v", got)
	}
	if len(loads) != 1 || !slices.Equal(loads[0], []Key{key("b"), key("c")}) {
		t.Fatalf("loads = %v; want one load of b and c", loads)
	}
	LoadMany(request(), c, many(true))
	if len(loads) != 1 {
		t.Fatalf("loads = %v; want every key served from the cache", loads)
	}

	c.Wrote("users")
	LoadMany(request(), c, many(false))
	LoadMany(request(), c, many(true))
	if len(loads) != 3 || len(loads[2]) != 3 {
		t.Fatalf("loads = %v; want a load not kept to be loaded again", loads)
	}

	// A write during the load voids it.
	c.Wrote("users")
	racy := many(true)
	inner := racy.Load
	racy.Load = func(missing []Key) (map[Key][]string, bool) {
		c.Wrote("users")
		return inner(missing)
	}
	LoadMany(request(), c, racy)
	LoadMany(request(), c, many(true))
	if len(loads) != 5 {
		t.Fatalf("loads = %d; want the raced load dropped", len(loads))
	}

	// Outside a request every key loads.
	LoadMany(context.Background(), c, many(true))
	if len(loads) != 6 || len(loads[5]) != 4 {
		t.Fatalf("loads = %v; want all four keys loaded outside a request", loads)
	}
}

// A version that goes back (the versions table emptied, the migration run
// down and up, the file restored under a running server) still drops the
// table: a write made after it is seen at once, not once the counter
// passes its old value.
func TestVersionsGoingBackDrop(t *testing.T) {
	vs := &fakeVersions{v: map[string]int64{"users": 50}}
	c := New(Options{Versions: vs.read})
	l := newLoader("alice")
	Load(request(), c, l.lookup("u1", Of(Users)))
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 1 {
		t.Fatalf("loads = %d; want the value kept at version 50", l.loads())
	}
	vs.mu.Lock()
	vs.v["users"] = 1 // emptied, then another process's write
	vs.mu.Unlock()
	l.set("alice, changed elsewhere")
	if got := Load(request(), c, l.lookup("u1", Of(Users))); got[0] != "alice, changed elsewhere" {
		t.Fatalf("after the version went back: %v; want the new value", got)
	}
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 2 {
		t.Fatalf("loads = %d; want the new value kept at version 1", l.loads())
	}
}

// Misses are kept apart, under their own cap: a stream of lookups for
// names nobody has pushes out older misses, never a found value.
func TestMissesHaveTheirOwnCap(t *testing.T) {
	c := New(Options{MaxEntries: 2, MaxMisses: 2})
	found := newLoader("alice")
	Load(request(), c, found.lookup("alice", Of(Users)))
	for i := range 10 {
		miss := newLoader()
		lk := miss.lookup("nobody-"+string(rune('a'+i)), Of(Users))
		lk.Miss = func(v []string) bool { return len(v) == 0 }
		Load(request(), c, lk)
	}
	Load(request(), c, found.lookup("alice", Of(Users)))
	if found.loads() != 1 {
		t.Fatalf("loads = %d; want alice kept through the misses", found.loads())
	}
	if s := c.Stats(); s.Entries != 3 || s.Evictions != 8 {
		t.Fatalf("stats %+v; want alice and the last two misses, 8 misses evicted", s)
	}
	// LoadMany's misses go to the same cap.
	many := Many[[]string]{
		Keys: []Key{key("m1"), key("m2"), key("m3")}, Reads: Of(Users), Clone: slices.Clone[[]string],
		Miss: func(v []string) bool { return len(v) == 0 },
		Load: func(missing []Key) (map[Key][]string, bool) {
			out := map[Key][]string{}
			for _, k := range missing {
				out[k] = nil
			}
			return out, true
		},
	}
	LoadMany(request(), c, many)
	Load(request(), c, found.lookup("alice", Of(Users)))
	if found.loads() != 1 || c.Stats().Entries != 3 {
		t.Fatalf("loads %d, stats %+v; want alice kept and two misses", found.loads(), c.Stats())
	}
}

// A cache built Suspended serves nothing until Resume.
func TestStartsSuspended(t *testing.T) {
	c := New(Options{Suspended: true})
	l := newLoader("alice")
	Load(request(), c, l.lookup("u1", Of(Users)))
	Load(request(), c, l.lookup("u1", Of(Users)))
	c.Resume()
	Load(request(), c, l.lookup("u1", Of(Users)))
	Load(request(), c, l.lookup("u1", Of(Users)))
	if l.loads() != 3 {
		t.Fatalf("loads = %d; want two reads while suspended, then one kept", l.loads())
	}
}
