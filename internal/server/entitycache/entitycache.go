// Package entitycache keeps the app entities that change slowly (users,
// org memberships and member lists, org namespaces, repos with their
// grants, a namespace's plan) across requests, so most requests read none
// of them from the database (docs/design/2026-10-24-storage-performance.md,
// keeping query counts down, part 2). It sits under the request memo
// (reqmemo): a lookup is a memo hit, else a cache hit, else a read.
//
// The rules:
//
//   - Correct first. A request never sees a value older than a write that
//     finished before it started, on this server. A revoke (a grant or a
//     membership removed, a user disabled, a repo made private, a plan
//     downgraded) holds from the next request.
//   - Invalidated by table. Each lookup names the tables its reads read
//     (Lookup.Reads), and a write to one of them drops every value read
//     from it. The app database's pools report each statement that
//     writes, and again each commit, as it returns (Wrote, wired by
//     db.WatchWrites), so the server's own writes, through a store or round
//     it, clear the cache before they return. A statement whose table they
//     cannot tell clears everything.
//   - Writes from elsewhere. A trigger on every cached table sends a
//     notice with the table's name in the writer's transaction (the
//     baseline's entity_cache_bump), and a listener on a connection of its
//     own (appdb.ListenEntityCache) drops what the cache holds from that
//     table. That covers another server, gsadmin, `gitstack-server dev
//     grant` and hand-run SQL. The cache serves only while the listener
//     listens: it is suspended whenever the connection is down (Open). A
//     cache can read table versions once a request instead
//     (Options.Versions), as it did on SQLite, from a source that keeps
//     them; the server's Postgres keeps none.
//   - A load that raced a write is not kept. Each table has a generation
//     that every clear of it bumps; a load notes the generations of its
//     tables before it reads and keeps its value only if none moved, and
//     a kept value is served only while they have not moved since.
//   - Copies in, copies out, as the memo does: callers change what they
//     get.
//   - Bounded: at most Options.MaxEntries values, least recently used out
//     first, and each kept at most Options.TTL. The TTL is defense in depth,
//     not how the cache stays correct. Misses (a handle no user has) are
//     kept apart, at most Options.MaxMisses of them, so a client asking
//     for names that do not exist cannot push out the values that do.
//   - Requests only. A context without a request memo (a job, a boot step,
//     an event stream) reads the database every time.
//
// The cache is process-local on purpose: with several servers, each keeps
// its own and each listens for the others' writes (ttlstore's rule is about
// state the servers share, which this is not).
package entitycache

import (
	"container/list"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// Tables are the app tables a cached lookup reads, in Table order. The
// Postgres baseline's trigger on each sends a notice when it is written,
// and TestCachedTablesHaveTriggers holds the baseline to this list.
var Tables = []string{
	"users", "org_members", "org_namespaces", "repos", "repo_grants",
	"account_plans", "billing_customers", "billing_subscriptions",
	"repo_redirects",
}

// Table is an index into Tables.
type Table uint8

// The cached tables, in Tables order.
const (
	Users Table = iota
	OrgMembers
	OrgNamespaces
	Repos
	RepoGrants
	AccountPlans
	BillingCustomers
	BillingSubscriptions
	RepoRedirects
	numTables
)

// Set is a set of Tables.
type Set uint16

// Of is the set of tables ts.
func Of(ts ...Table) Set {
	var s Set
	for _, t := range ts {
		s |= 1 << t
	}
	return s
}

func (s Set) has(t Table) bool { return s&(1<<t) != 0 }

// tableIndex is each cached table's Table, by name.
var tableIndex = func() map[string]Table {
	m := make(map[string]Table, len(Tables))
	for i, name := range Tables {
		m[name] = Table(i)
	}
	return m
}()

// cascades are the cached tables a write to another changes through a
// foreign key action, which the driver does not see: a repo's rename or
// delete carries its grants, and its delete its redirects.
// TestCascadesCoverForeignKeys holds it to the schema.
var cascades = map[Table]Set{Repos: Of(RepoGrants, RepoRedirects)}

// Defaults for Options' zero values.
const (
	DefaultMaxEntries = 10_000
	DefaultMaxMisses  = 1_000
	DefaultTTL        = 5 * time.Minute
)

// Options configure a Cache.
type Options struct {
	// MaxEntries caps the values kept; 0 is DefaultMaxEntries.
	MaxEntries int
	// MaxMisses caps the misses kept (the values a lookup's Miss reports),
	// apart from MaxEntries; 0 is DefaultMaxMisses.
	MaxMisses int
	// TTL is the longest a value is kept; 0 is DefaultTTL.
	TTL time.Duration
	// Versions reads each cached table's version (by table name; a table
	// with no row is 0). With it set, the first lookup of each request
	// reads them and drops what the cache holds from every table whose
	// version moved since it last looked; a failed read makes that
	// request read the database for everything. Nil means something else
	// tells the cache of writes from elsewhere (the Postgres listener),
	// and no request reads the versions.
	Versions func(ctx context.Context) (map[string]int64, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Suspended starts the cache suspended (Suspend), for a cache that
	// may serve only once something tells it of writes from elsewhere:
	// the Postgres listener resumes it once it listens.
	Suspended bool
}

// Cache is the process's cache of app entities. A nil *Cache is a cache
// that is off: Load reads every time. Its methods are safe for concurrent
// use.
type Cache struct {
	max, maxMisses int
	ttl            time.Duration
	versions       func(ctx context.Context) (map[string]int64, error)
	now            func() time.Time

	mu sync.Mutex
	// gens counts each table's clears. A value is current while the gens
	// of the tables it was read from are the ones its load started with.
	gens [numTables]uint64
	// known is each table's version as the cache last read it.
	known   [numTables]int64
	entries map[Key]*list.Element
	lru     *list.List // of *entry, most recently used first
	missLRU *list.List // the misses, apart
	loading map[Key]chan struct{}
	// suspended makes Load read the database, keeping nothing, while the
	// cache cannot hear of writes (the Postgres listener is down).
	suspended bool

	hits, misses, invalidations, evictions atomic.Uint64
}

// Key names one cached value. Kind says whose it is: each lookup uses a
// kind of its own unexported type, so two lookups' IDs never meet. ID is
// the lookup's argument, as the lookup normalizes it.
type Key struct {
	Kind any
	ID   string
}

type entry struct {
	key     Key
	val     any
	reads   Set
	gens    [numTables]uint64
	expires time.Time
	// aliases are the other keys that name this value.
	aliases []Key
	// miss is a miss, kept on missLRU.
	miss bool
}

// list is the LRU e is kept on.
func (c *Cache) list(e *entry) *list.List {
	if e.miss {
		return c.missLRU
	}
	return c.lru
}

// New returns an empty cache.
func New(o Options) *Cache {
	if o.MaxEntries <= 0 {
		o.MaxEntries = DefaultMaxEntries
	}
	if o.MaxMisses <= 0 {
		o.MaxMisses = DefaultMaxMisses
	}
	if o.TTL <= 0 {
		o.TTL = DefaultTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Cache{
		max: o.MaxEntries, maxMisses: o.MaxMisses, ttl: o.TTL, versions: o.Versions, now: o.Now,
		entries: map[Key]*list.Element{}, lru: list.New(), missLRU: list.New(), loading: map[Key]chan struct{}{},
		suspended: o.Suspended,
	}
}

// Lookup is one cached read.
type Lookup[T any] struct {
	Key Key
	// Reads are the tables Load reads. A write to any of them drops the
	// value.
	Reads Set
	// Clone copies everything a caller could change; a value with no
	// pointers, slices or maps can return itself.
	Clone func(T) T
	// Load reads the value and reports whether it may be kept: a read
	// that failed must not be, nor a miss that a failed read looks like.
	Load func() (T, bool)
	// Also, when set, is the other keys that name the value Load read (a
	// user by ULID is the user by handle).
	Also func(T) []Key
	// Until, when set, is when the value goes stale on its own, before
	// the TTL (a plan whose payment grace runs out); zero for never.
	Until func(T) time.Time
	// Miss, when set, reports a value that says nothing was found, which
	// is kept under the misses' cap (Options.MaxMisses).
	Miss func(T) bool
}

// Load returns the value cached under l.Key, or loads it. Concurrent
// misses on one key load once: the first caller loads, the others wait
// and then take what it kept, or load themselves when it kept nothing.
// Without a cache, without a request memo in ctx, while suspended, or
// when this request's version read failed, Load is l.Load.
func Load[T any](ctx context.Context, c *Cache, l Lookup[T]) T {
	if c == nil || !reqmemo.Active(ctx) || !c.current(ctx) {
		v, _ := l.Load()
		return v
	}
	c.mu.Lock()
	for {
		if v, ok := c.hit(l.Key); ok {
			c.mu.Unlock()
			c.hits.Add(1)
			return l.Clone(v.(T))
		}
		wait, loading := c.loading[l.Key]
		if !loading {
			break
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			v, _ := l.Load()
			return v
		}
		c.mu.Lock()
	}
	c.misses.Add(1)
	done := make(chan struct{})
	c.loading[l.Key] = done
	gens, start := c.gens, c.now()
	c.mu.Unlock()

	var v T
	keep := false
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.loading, l.Key)
		close(done)
		if !keep || c.suspended || !c.unchanged(l.Reads, gens) {
			return
		}
		expires := start.Add(c.ttl)
		if l.Until != nil {
			if u := l.Until(v); !u.IsZero() && u.Before(expires) {
				expires = u
			}
		}
		e := &entry{key: l.Key, val: l.Clone(v), reads: l.Reads, gens: gens, expires: expires,
			miss: l.Miss != nil && l.Miss(v)}
		if l.Also != nil {
			e.aliases = l.Also(v)
		}
		c.put(e)
	}()
	v, keep = l.Load()
	return v
}

// Many is a cached read of many values in one load (a batch query): each
// key's value is kept on its own, as a Lookup keeps one.
type Many[T any] struct {
	Keys []Key
	// Reads, Clone, Also, Until and Miss are Lookup's, for each value.
	Reads Set
	Clone func(T) T
	Also  func(T) []Key
	Until func(T) time.Time
	Miss  func(T) bool
	// Load reads the values of the keys the cache lacks, in one read, and
	// reports whether they may be kept. It must answer every key it is
	// given (a miss is a value too), or say they may not be kept.
	Load func(missing []Key) (map[Key]T, bool)
}

// LoadMany returns the value of each of m.Keys: the ones kept, and the
// others from one m.Load of them all. Unlike Load, concurrent misses are
// not shared: each caller loads its own. Without a cache, a request memo,
// or when Load would read every time, it loads every key.
func LoadMany[T any](ctx context.Context, c *Cache, m Many[T]) map[Key]T {
	if c == nil || !reqmemo.Active(ctx) || !c.current(ctx) {
		vals, _ := m.Load(m.Keys)
		return vals
	}
	out := make(map[Key]T, len(m.Keys))
	var missing []Key
	c.mu.Lock()
	for _, k := range m.Keys {
		if _, dup := out[k]; dup || slices.Contains(missing, k) {
			continue
		}
		if v, ok := c.hit(k); ok {
			out[k] = m.Clone(v.(T))
		} else {
			missing = append(missing, k)
		}
	}
	gens, start := c.gens, c.now()
	c.mu.Unlock()
	c.hits.Add(uint64(len(out)))
	if len(missing) == 0 {
		return out
	}
	c.misses.Add(uint64(len(missing)))
	vals, keep := m.Load(missing)
	c.mu.Lock()
	defer c.mu.Unlock()
	keep = keep && !c.suspended && c.unchanged(m.Reads, gens)
	for _, k := range missing {
		v, ok := vals[k]
		if !ok {
			continue
		}
		out[k] = v
		if !keep {
			continue
		}
		expires := start.Add(c.ttl)
		if m.Until != nil {
			if u := m.Until(v); !u.IsZero() && u.Before(expires) {
				expires = u
			}
		}
		e := &entry{key: k, val: m.Clone(v), reads: m.Reads, gens: gens, expires: expires,
			miss: m.Miss != nil && m.Miss(v)}
		if m.Also != nil {
			e.aliases = m.Also(v)
		}
		c.put(e)
	}
	return out
}

// current reports whether ctx's request may use the cache: it is not
// suspended and, when the cache reads versions, this request's read of
// them (made once, by its first lookup) succeeded.
func (c *Cache) current(ctx context.Context) bool {
	c.mu.Lock()
	suspended := c.suspended
	c.mu.Unlock()
	if suspended {
		return false
	}
	if c.versions == nil {
		return true
	}
	return reqmemo.Once(ctx, onceKey{c}, func() bool { return c.check(ctx) })
}

type onceKey struct{ c *Cache }

// check reads the table versions and drops what the cache holds from each
// table whose version moved. It reports whether the read succeeded.
func (c *Cache) check(ctx context.Context) bool {
	vs, err := c.versions(ctx)
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, name := range Tables {
		// Any change drops the table, a version that went back included
		// (the table emptied, migration 00050 run down and up, the file
		// restored under a running server): a version only compared as
		// growing would hide every write until it passed the old value.
		// Two requests' reads landing out of order cost a drop each,
		// never a stale value.
		if v := vs[name]; v != c.known[i] {
			c.known[i] = v
			c.gens[i]++
			c.invalidations.Add(1)
		}
	}
	return true
}

// hit returns the current value under k, dropping one that is stale. The
// caller holds c.mu.
func (c *Cache) hit(k Key) (any, bool) {
	el, ok := c.entries[k]
	if !ok {
		return nil, false
	}
	e := el.Value.(*entry)
	if !c.unchanged(e.reads, e.gens) || !c.now().Before(e.expires) {
		c.remove(el)
		return nil, false
	}
	c.list(e).MoveToFront(el)
	return e.val, true
}

// unchanged reports whether no table in reads was cleared since gens.
// The caller holds c.mu.
func (c *Cache) unchanged(reads Set, gens [numTables]uint64) bool {
	for t := range numTables {
		if reads.has(t) && c.gens[t] != gens[t] {
			return false
		}
	}
	return true
}

// put keeps e under its key and aliases, replacing what they named, and
// evicts the least recently used past the cap: MaxEntries for values,
// MaxMisses for misses, each on its own list. The caller holds c.mu.
func (c *Cache) put(e *entry) {
	for _, k := range append([]Key{e.key}, e.aliases...) {
		if el, ok := c.entries[k]; ok {
			c.remove(el)
		}
	}
	l, limit := c.lru, c.max
	if e.miss {
		l, limit = c.missLRU, c.maxMisses
	}
	el := l.PushFront(e)
	c.entries[e.key] = el
	for _, k := range e.aliases {
		c.entries[k] = el
	}
	for l.Len() > limit {
		c.remove(l.Back())
		c.evictions.Add(1)
	}
}

// remove drops el and every key that names it. The caller holds c.mu.
func (c *Cache) remove(el *list.Element) {
	e := el.Value.(*entry)
	for _, k := range append([]Key{e.key}, e.aliases...) {
		if c.entries[k] == el {
			delete(c.entries, k)
		}
	}
	c.list(e).Remove(el)
}

// Wrote drops every value read from table, and from the cached tables a
// write to it changes through a foreign key. It is the app database's
// write hook (db.WatchWrites): "" is a statement whose table the driver
// could not tell, which drops everything; a table no lookup reads drops
// nothing.
func (c *Cache) Wrote(table string) {
	if c == nil {
		return
	}
	if table == "" {
		c.Flush()
		return
	}
	t, ok := tableIndex[table]
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens[t]++
	for u := range numTables {
		if cascades[t].has(u) {
			c.gens[u]++
		}
	}
	c.invalidations.Add(1)
}

// Flush drops everything.
func (c *Cache) Flush() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
}

// flush drops everything. The caller holds c.mu.
func (c *Cache) flush() {
	for t := range numTables {
		c.gens[t]++
	}
	clear(c.entries)
	c.lru.Init()
	c.missLRU.Init()
	c.invalidations.Add(1)
}

// Suspend drops everything and makes every lookup read the database,
// keeping nothing, until Resume: for while the cache cannot hear of
// writes (the Postgres listener lost its connection).
func (c *Cache) Suspend() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suspended = true
	c.flush()
}

// Resume drops everything (writes made while the cache could not hear of
// them included) and serves from the cache again.
func (c *Cache) Resume() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
	c.suspended = false
}

// Stats are the cache's counters since it started, for server_health.
type Stats struct {
	// Hits and Misses count lookups served from the cache and loaded;
	// a lookup that bypassed the cache counts as neither.
	Hits, Misses uint64
	// Invalidations counts clears: a table's, or everything.
	Invalidations uint64
	// Evictions counts values dropped for the size cap.
	Evictions uint64
	// Entries is the number of values held now.
	Entries int
}

// Stats reads the counters. A nil cache has none.
func (c *Cache) Stats() Stats {
	if c == nil {
		return Stats{}
	}
	c.mu.Lock()
	n := c.lru.Len() + c.missLRU.Len()
	c.mu.Unlock()
	return Stats{
		Hits: c.hits.Load(), Misses: c.misses.Load(),
		Invalidations: c.invalidations.Load(), Evictions: c.evictions.Load(),
		Entries: n,
	}
}
