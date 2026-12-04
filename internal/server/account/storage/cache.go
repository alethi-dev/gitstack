package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// TTL bounds how long a measurement stays fresh, for both levels.
//
// The walk is O(files) and runs at the push admission steps, BEFORE the git
// slot governor throttles anything, so an uncached walk on every push
// attempt is an easy way to burn server CPU. A short TTL keeps admissions
// O(1) between writes.
//
// 30s carries over from the #197 repo-size cache this replaces, and the
// reasoning is unchanged: it collapses a push burst while keeping a real
// size change visible within a rebuild cycle. Staleness is tolerable because
// every consumer is advisory — off unless GITSTACK_PLAN_ENFORCE is set,
// bypassed for site admins, and fail-open on error — and because the writes
// that matter call Invalidate rather than waiting for expiry.
const TTL = 30 * time.Second

// ttl is a var, not a const, so tests can shrink it. Kept package-level
// rather than per-Cache because the git transport's cache is a process-wide
// singleton the tests reach through this knob.
var ttl = TTL

// SetTTLForTest overrides the cache TTL and returns a restore func. It is a
// test seam for the git-transport size-cap tests, which need an admission to
// re-measure immediately; it carries the same job the #197 repoSizeTTL var
// did, exported only because those tests live in another package.
func SetTTLForTest(d time.Duration) func() {
	prev := ttl
	ttl = d
	return func() { ttl = prev }
}

// rollupCeiling bounds how long a namespace rollup keeps ENTERING new
// repositories, which is what stops a cold pool check from walking an
// arbitrarily large namespace on the push admission path. It is NOT a wall
// clock bound on the rollup: RepoBytes takes no context, so the real worst
// case is this ceiling plus one repository's full walk, spelled out below.
//
// It exists because collapsing concurrent misses (Cache.collapse) converts
// duplicated CPU into SHARED LATENCY: every caller that misses now waits on
// the one in-flight walk rather than starting its own, so however long that
// walk takes is how long every one of them blocks on the admission path. A
// ceiling turns "walk every repo in the namespace, however many there
// are" into "walk until this expires, then fail open", which is the
// direction this whole package is required to fail in anyway.
//
// IT BOUNDS REPOS ENTERED, NOT WALL TIME. walkCtx is checked once per
// repo at the top of namespaceBytes's loop, and RepoBytes is a bare
// filepath.WalkDir with no context, so the true worst case is this
// ceiling PLUS one repository's full walk, and that second term is
// unbounded: one repo with a pathological file count, or one on a
// stalled mount, holds the flight for as long as it takes. Tightening
// that means a ctx-aware walk inside the #197 per-repo measurement;
// tracked in #232.
//
// 10s is a BACKSTOP, not a routine limit, and it has to be: a rollup that
// trips it returns an error, and errored totals are never cached, so a
// namespace that habitually exceeded it would re-walk on every admission
// instead of caching. The measured cost is ~26ms for a 5144-file repository,
// so a namespace at the Pro 200-repo ceiling with repos that size lands
// around 5s cold and fits with headroom. A namespace that does NOT fit
// degrades to "storage cap not enforced here" — the allowing direction, and
// visible in the fail-open log line at the call sites.
const defaultRollupCeiling = 10 * time.Second

// rollupCeiling is a var, not a const, so tests can drive a namespace into
// the ceiling without waiting ten seconds for it. Same shape as ttl above,
// but unexported on both halves: unlike SetTTLForTest, which is exported
// only because the git-transport tests live in another package, the only
// caller that needs this seam is in this package.
var rollupCeiling = defaultRollupCeiling

// setRollupCeilingForTest overrides the rollup ceiling and returns a restore
// func.
func setRollupCeilingForTest(d time.Duration) func() {
	prev := rollupCeiling
	rollupCeiling = d
	return func() { rollupCeiling = prev }
}

// Cache is a two-level TTL cache of storage measurements, safe for
// concurrent use. A nil *Cache is a valid "do not cache" — every method
// tolerates it, so a Counter built without one simply recomputes.
//
// TWO LEVELS, ONE TTL:
//
//   - repos, keyed by RepoKey (<ns>/<name>.git), is what the per-repo cap
//     reads and what a namespace rollup is assembled from.
//   - namespaces, keyed by the namespace (<ns>), memoizes the rollup
//     itself. Without it a cold pool check on a namespace at the Pro repo
//     ceiling would walk every repository in the namespace on one push
//     admission.
//
// The keys name repos, not places on disk, so ONE CACHE SERVES ONE REPO
// STORE: two servers over different repo stores sharing a Cache would
// collide on a namespace called "alice". Each server and each callbacks
// instance owns its own.
//
// Entries are only replaced or dropped, never scanned: each map holds one
// small entry per touched repo or namespace, bounded by the repo count.
type Cache struct {
	mu         sync.Mutex
	repos      map[string]entry
	namespaces map[string]entry
	// repoGens and nsGens are per-key generation counters, bumped by
	// Invalidate and consulted by put (#231). Measurement and cache write
	// are deliberately not atomic — the walk is O(files) and must not run
	// under mu — so an Invalidate can land between a measurement's start
	// and its put. The generation is what keeps that ordering honest: a
	// measurement captures its key's generation before walking, and put
	// drops the write if the generation has moved since. Without this, a
	// walk that opened before an Invalidate would overwrite it and pin a
	// pre-invalidation number for a full TTL — over-counting after a repo
	// DELETE, the one staleness direction here that REFUSES.
	//
	// A missing key reads as generation 0, so only invalidated keys ever
	// occupy a slot. Entries are never deleted: dropping one on a
	// successful put would hand a still-running older measurement a
	// matching zero and re-open the race. The maps therefore grow by one
	// word per key ever invalidated — same order as the entry maps.
	repoGens map[string]uint64
	nsGens   map[string]uint64
	// flight collapses concurrent misses onto one computation per key. It
	// belongs on the Cache rather than on the Counter because a Counter is a
	// VALUE — copies share only the Cache pointer, so the Cache is the one
	// piece of state every caller at a wiring site provably has in common,
	// and it is already keyed the way the flight must be keyed.
	//
	// It is deliberately NOT process-global: two Counters over different
	// registry stores (which is what the tests are) must not be handed each
	// other's answers.
	flight singleflight.Group
}

type entry struct {
	bytes int64
	at    time.Time
}

// NewCache returns an empty cache using the standard TTL.
func NewCache() *Cache { return &Cache{} }

// level selects which of the two maps a get/put addresses. A bool selector
// rather than a *map[string]entry argument: taking the address of a field
// dereferences the receiver, which would defeat the nil-Cache guard inside
// get/put and panic on the "do not cache" path.
type level bool

const (
	repoLevel level = false
	nsLevel   level = true
)

func (c *Cache) repo(path string) (int64, bool) { return c.get(repoLevel, path) }

func (c *Cache) namespace(ns string) (int64, bool) { return c.get(nsLevel, ns) }

func (c *Cache) putRepo(path string, n int64, gen uint64) { c.put(repoLevel, path, n, gen) }

func (c *Cache) putNamespace(ns string, n int64, gen uint64) { c.put(nsLevel, ns, n, gen) }

func (c *Cache) repoGeneration(path string) uint64 { return c.generation(repoLevel, path) }

func (c *Cache) namespaceGeneration(ns string) uint64 { return c.generation(nsLevel, ns) }

// mapFor must be called with c.mu held and c non-nil.
func (c *Cache) mapFor(l level) map[string]entry {
	if l == nsLevel {
		return c.namespaces
	}
	return c.repos
}

// genFor must be called with c.mu held and c non-nil.
func (c *Cache) genFor(l level) map[string]uint64 {
	if l == nsLevel {
		return c.nsGens
	}
	return c.repoGens
}

// generation reports key's current generation, for a measurement to capture
// BEFORE it starts walking and to hand back to put when it finishes. On a nil
// Cache it returns 0, which pairs with put's nil no-op.
func (c *Cache) generation(l level, key string) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.genFor(l)[key]
}

func (c *Cache) get(l level, key string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.mapFor(l)[key]
	if !ok || time.Since(e.at) >= ttl {
		return 0, false
	}
	return e.bytes, true
}

// put stores n for key, unless key's generation has moved since gen was
// captured — then an Invalidate landed while the measurement ran, n predates
// whatever that invalidation was about, and writing it would pin the stale
// number for a full TTL. Dropped, not retried: the next reader misses and
// re-measures, which is exactly what the Invalidate asked for.
func (c *Cache) put(l level, key string, n int64, gen uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.genFor(l)[key] != gen {
		return
	}
	if c.mapFor(l) == nil {
		if l == nsLevel {
			c.namespaces = map[string]entry{}
		} else {
			c.repos = map[string]entry{}
		}
	}
	c.mapFor(l)[key] = entry{bytes: n, at: time.Now()}
}

// collapse runs fn for key, sharing one execution with every other caller
// that is already waiting on the same key. It is the cache-stampede guard for
// the namespace rollup (#228): without it, N simultaneous pushes into a cold
// namespace each started a full walk of every repo in it, upstream of the git
// slot governor, so a burst multiplied a 200-repo walk by the burst size.
//
// A NIL CACHE DOES NOT COLLAPSE, it just runs fn. That is the same bargain
// every other method here makes: nil means "no shared state", and there is
// nowhere to hang a flight. Production always wires a Cache (httpapi's
// process-global repoSizes, hooksocket's per-server one), so the collapsing
// path is the one that runs on the push admission path. It also does not
// make the wait cancellable, because there is no wait: fn runs inline. See
// Counter.Cache.
//
// THE CALLER'S CANCELLATION DOES NOT REACH fn. DoChan runs fn on its own
// goroutine and hands every waiter a channel, so a caller whose context dies
// abandons its WAIT and leaves the shared computation running for everyone
// else. That is the whole reason for DoChan over Do: with Do, the goroutine
// that happened to arrive first owns the computation, and there is no way for
// it to stop waiting without either abandoning the others or blocking anyway.
// fn is responsible for not capturing a cancellable context (see
// Counter.measureNamespace); collapse only guarantees that the WAIT is
// cancellable.
//
// An abandoned wait is not wasted work: fn still finishes and still writes
// the cache (unless an Invalidate moved the key's generation while it ran —
// see put), so the next caller gets a hit rather than restarting the walk
// that a disconnecting client just paid for.
//
// A PANIC IN fn IS CONTAINED HERE, and it has to be. DoChan runs fn on a
// goroutine of singleflight's making, which is outside httpapi's recoverer
// middleware, and when waiters are attached x/sync deliberately re-panics on
// a fresh goroutine — so an unrecovered panic under namespaceBytes would take
// the whole server down instead of failing one push. Converting it to an
// error keeps the blast radius at one admission and lands on the fail-open
// side every call site already handles.
func (c *Cache) collapse(ctx context.Context, key string, fn func() (int64, error)) (int64, error) {
	if c == nil {
		return fn()
	}
	ch := c.flight.DoChan(key, func() (v any, err error) {
		defer func() {
			if r := recover(); r != nil {
				v, err = int64(0), fmt.Errorf("namespace rollup panicked: %v", r)
			}
		}()
		n, e := fn()
		return n, e
	})
	select {
	case res := <-ch:
		n, _ := res.Val.(int64)
		return n, res.Err
	case <-ctx.Done():
		// Fail open with nothing measured. Returning 0 rather than a partial
		// is honest: this caller measured nothing, it only stopped waiting.
		return 0, ctx.Err()
	}
}

// Invalidate forgets the repo at path (a RepoKey) and the namespace that
// owns it, forcing both to be re-measured on the next read.
//
// The namespace key is derived from the repo key rather than passed in: a
// RepoKey is <ns>/<name>.git, so its parent is the namespace key, and no
// call site has an extra argument to forget to thread through.
func (c *Cache) Invalidate(path string) {
	if c == nil {
		return
	}
	nsDir := NamespaceDirOfPath(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.repos, path)
	// Bump the generation alongside the delete (#231). The delete evicts
	// what is CACHED; the bump outruns what is still MEASURING: any walk
	// that captured its generation before this line has its put dropped,
	// so a measurement of pre-invalidation state can never land in the map
	// afterwards and sit there for a TTL, however the walks interleave.
	if c.repoGens == nil {
		c.repoGens = map[string]uint64{}
	}
	c.repoGens[path]++
	if nsDir != "" {
		delete(c.namespaces, nsDir)
		if c.nsGens == nil {
			c.nsGens = map[string]uint64{}
		}
		c.nsGens[nsDir]++
		// Forget the flight too, not just the map entry. A rollup that
		// opened BEFORE this invalidation is measuring pre-write state;
		// without this, the next admission JOINS it and is handed that
		// pre-write number as its RETURN VALUE. The generation bump above
		// already keeps that number out of the map — the forgotten flight
		// finishes and its putNamespace is dropped as stale — so Forget's
		// remaining job is the returned answer: a caller arriving after
		// this invalidation opens a fresh post-invalidation walk instead
		// of being handed the old one's result. Forget is safe on an
		// unknown key and does not disturb callers already parked on the
		// current flight (they keep their result channel); it only stops
		// NEW callers from joining.
		c.flight.Forget(nsDir)
	}
}

// CachedRepoBytes reports the currently-cached size for path without
// measuring anything, so callers can tell "cached at N" from "not cached".
// A diagnostic accessor: the transport tests use it to prove an invalidation
// actually happened rather than inferring it from a re-measured number.
func (c *Cache) CachedRepoBytes(path string) (int64, bool) { return c.get(repoLevel, path) }

// NamespaceDirOfPath extracts the namespace part of a repo key shaped like a
// bare-repo path (<ns>/<name>.git, RepoKey, or <root>/<ns>/<name>.git), i.e.
// it returns <ns> (or <root>/<ns>), the namespace level's cache key. Returns
// "" for anything that does not have that shape, so a key that names no
// repo invalidates nothing rather than some unrelated namespace. The .git
// suffix is what makes the check specific; without it any two-segment path
// would match.
func NamespaceDirOfPath(path string) string {
	clean := filepath.Clean(path)
	if filepath.Ext(clean) != ".git" {
		return ""
	}
	dir := filepath.Dir(clean)
	if dir == "." || dir == string(filepath.Separator) {
		return ""
	}
	if base := filepath.Base(dir); base == "." || base == string(filepath.Separator) || base == ".." {
		return ""
	}
	return dir
}
