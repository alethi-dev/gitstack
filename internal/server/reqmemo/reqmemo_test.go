package reqmemo

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testKind struct{}

type box struct{ tags []string }

func cloneBox(b *box) *box {
	if b == nil {
		return nil
	}
	return &box{tags: append([]string(nil), b.tags...)}
}

// counter is a loader that counts its loads.
type counter struct{ n int }

func (c *counter) load(tags ...string) func() (*box, bool) {
	return func() (*box, bool) {
		c.n++
		return &box{tags: tags}, true
	}
}

func key(id string) Key { return Key{Kind: testKind{}, ID: id} }

func TestLoadHitAndMiss(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	Load(ctx, key("a"), cloneBox, c.load("x"), nil)
	b := Load(ctx, key("a"), cloneBox, c.load("y"), nil)
	if c.n != 1 {
		t.Fatalf("loads = %d; want 1 (the second read is a hit)", c.n)
	}
	if b.tags[0] != "x" {
		t.Fatalf("hit = %v; want the first load's value", b.tags)
	}
	Load(ctx, key("b"), cloneBox, c.load("z"), nil)
	if c.n != 2 {
		t.Fatalf("loads = %d; want 2 (another key misses)", c.n)
	}
	Load(ctx, Key{Kind: struct{}{}, ID: "a"}, cloneBox, c.load("w"), nil)
	if c.n != 3 {
		t.Fatalf("loads = %d; want 3 (the same id under another kind misses)", c.n)
	}
}

func TestLoadAlsoKeys(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	Load(ctx, key("ulid"), cloneBox, c.load("u"), func(*box) []Key { return []Key{key("handle")} })
	got := Load(ctx, key("handle"), cloneBox, c.load("other"), nil)
	if c.n != 1 || got.tags[0] != "u" {
		t.Fatalf("loads = %d, got %v; want the alias served from the first load", c.n, got.tags)
	}
}

// A caller changing what it got changes no other caller's copy, nor the
// memo's: the first caller's change, the second's, and the loader's own
// value are three different slices.
func TestLoadCopiesAreIsolated(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	loaded := &box{tags: []string{"orig"}}
	first := Load(ctx, key("a"), cloneBox, func() (*box, bool) { c.n++; return loaded, true }, nil)
	first.tags[0] = "first caller"
	loaded.tags = append(loaded.tags, "loader kept a reference")
	second := Load(ctx, key("a"), cloneBox, c.load("unused"), nil)
	if len(second.tags) != 1 || second.tags[0] != "orig" {
		t.Fatalf("second caller got %v; want [orig]", second.tags)
	}
	second.tags[0] = "second caller"
	third := Load(ctx, key("a"), cloneBox, c.load("unused"), nil)
	if third.tags[0] != "orig" || c.n != 1 {
		t.Fatalf("third caller got %v after %d loads; want [orig] after 1", third.tags, c.n)
	}
}

func TestClearDropsEverything(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	Load(ctx, key("a"), cloneBox, c.load("old"), nil)
	Load(ctx, key("b"), cloneBox, c.load("old"), nil)
	Clear(ctx)
	a := Load(ctx, key("a"), cloneBox, c.load("new"), nil)
	Load(ctx, key("b"), cloneBox, c.load("new"), nil)
	if c.n != 4 || a.tags[0] != "new" {
		t.Fatalf("loads = %d, a = %v; want 4 loads and the reloaded value", c.n, a.tags)
	}
}

// A load that a Clear overtook answers its caller but is not kept: what it
// read may be from before the write that cleared.
func TestLoadRacingAClearIsNotKept(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	got := Load(ctx, key("a"), cloneBox, func() (*box, bool) {
		c.n++
		Clear(ctx) // a write lands while the read is out
		return &box{tags: []string{"maybe stale"}}, true
	}, nil)
	if got.tags[0] != "maybe stale" {
		t.Fatalf("caller got %v; want its own load", got.tags)
	}
	Load(ctx, key("a"), cloneBox, c.load("fresh"), nil)
	if c.n != 2 {
		t.Fatalf("loads = %d; want 2 (the raced load was not kept)", c.n)
	}
}

func TestStarted(t *testing.T) {
	if _, ok := Started(context.Background()); ok {
		t.Fatal("Started without a memo reported a start")
	}
	before := time.Now()
	ctx := With(context.Background())
	got, ok := Started(ctx)
	if !ok || got.Before(before) || got.After(time.Now()) {
		t.Fatalf("Started = %v, %v; want a time between %v and now", got, ok, before)
	}
	Clear(ctx)
	if again, _ := Started(ctx); !again.Equal(got) {
		t.Fatalf("a Clear moved the start from %v to %v", got, again)
	}
}

func TestNoMemoWithoutContext(t *testing.T) {
	ctx := context.Background()
	if Active(ctx) {
		t.Fatal("a bare context reports a memo")
	}
	var c counter
	Load(ctx, key("a"), cloneBox, c.load("x"), nil)
	Load(ctx, key("a"), cloneBox, c.load("x"), nil)
	Clear(ctx) // no-op
	if c.n != 2 {
		t.Fatalf("loads = %d; want 2 (nothing memoized without a memo)", c.n)
	}
}

// Two requests' memos share nothing, and a fresh With replaces the memo
// its parent context carried.
func TestMemosAreIndependent(t *testing.T) {
	var c counter
	one := With(context.Background())
	two := With(context.Background())
	Load(one, key("a"), cloneBox, c.load("one"), nil)
	got := Load(two, key("a"), cloneBox, c.load("two"), nil)
	if c.n != 2 || got.tags[0] != "two" {
		t.Fatalf("loads = %d, got %v; want each request to load its own", c.n, got.tags)
	}
	Clear(two)
	Load(one, key("a"), cloneBox, c.load("unused"), nil)
	if c.n != 2 {
		t.Fatalf("loads = %d; want 2 (clearing one request's memo leaves the other's)", c.n)
	}
	nested := With(one)
	Load(nested, key("a"), cloneBox, c.load("nested"), nil)
	if c.n != 3 {
		t.Fatalf("loads = %d; want 3 (With starts empty)", c.n)
	}
}

// A load that says it may not be kept (a failed lookup) answers its
// caller, and the next caller loads again.
func TestLoadNotKept(t *testing.T) {
	ctx := With(context.Background())
	var c counter
	for range 2 {
		Load(ctx, key("a"), cloneBox, func() (*box, bool) { c.n++; return &box{}, false }, nil)
	}
	if c.n != 2 {
		t.Fatalf("loads = %d; want 2 (a failed lookup is not kept)", c.n)
	}
}

// Concurrent misses on one key load once; every caller gets its own copy.
func TestLoadConcurrentMissesLoadOnce(t *testing.T) {
	ctx := With(context.Background())
	var loads atomic.Int32
	release := make(chan struct{})
	load := func() (*box, bool) {
		loads.Add(1)
		<-release
		return &box{tags: []string{"x"}}, true
	}
	const callers = 16
	got := make([]*box, callers)
	var started, wg sync.WaitGroup
	started.Add(callers)
	wg.Add(callers)
	for i := range callers {
		go func() {
			defer wg.Done()
			started.Done()
			got[i] = Load(ctx, key("a"), cloneBox, load, nil)
		}()
	}
	started.Wait()
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("loads = %d; want 1", n)
	}
	for i := 1; i < callers; i++ {
		if got[i] == got[0] || got[i].tags[0] != "x" {
			t.Fatalf("caller %d got %v (shared %v); want its own copy of the load", i, got[i], got[i] == got[0])
		}
	}
}

// Callers waiting on a load that keeps nothing (a Clear overtook it, or a
// lookup failed, or it panicked) load again rather than share it.
func TestLoadWaitersReloadWhenNothingKept(t *testing.T) {
	for name, first := range map[string]func(ctx context.Context) (*box, bool){
		"cleared": func(ctx context.Context) (*box, bool) {
			Clear(ctx)
			return &box{tags: []string{"stale"}}, true
		},
		"failed":   func(context.Context) (*box, bool) { return &box{tags: []string{"failed"}}, false },
		"panicked": func(context.Context) (*box, bool) { panic("load failed") },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := With(context.Background())
			entered, release := make(chan struct{}), make(chan struct{})
			go func() {
				defer func() { _ = recover() }()
				Load(ctx, key("a"), cloneBox, func() (*box, bool) {
					close(entered)
					<-release
					return first(ctx)
				}, nil)
			}()
			<-entered
			done := make(chan *box)
			go func() {
				done <- Load(ctx, key("a"), cloneBox, func() (*box, bool) { return &box{tags: []string{"fresh"}}, true }, nil)
			}()
			close(release)
			if got := <-done; got.tags[0] != "fresh" {
				t.Fatalf("waiter got %v; want its own fresh load", got.tags)
			}
		})
	}
}

// Once runs once a request, a Clear in between included, and every caller
// gets the first call's answer; another request runs it again, and without
// a memo it runs every time.
func TestOnce(t *testing.T) {
	ctx := With(context.Background())
	var n atomic.Int32
	f := func() bool { n.Add(1); return true }
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !Once(ctx, testKind{}, f) {
				t.Error("Once = false; want the first call's true")
			}
		}()
	}
	wg.Wait()
	Clear(ctx)
	Once(ctx, testKind{}, f)
	if n.Load() != 1 {
		t.Fatalf("f ran %d times in one request; want 1", n.Load())
	}
	Once(With(context.Background()), testKind{}, f)
	Once(context.Background(), testKind{}, f)
	Once(context.Background(), testKind{}, f)
	if n.Load() != 4 {
		t.Fatalf("f ran %d times; want 4 (once more for the new request, twice without a memo)", n.Load())
	}
}
