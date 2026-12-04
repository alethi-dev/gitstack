// Package storage answers two questions: how many bytes does one repository
// occupy on disk, and how many does a whole namespace occupy? The first is
// the per-repo storage cap, the second is the namespace storage pool
// (plans.Entitlements.MaxRepoStorageBytes and MaxStorageBytes, #215).
//
// It lives in its own package rather than in httpapi for the same reason
// account/members does: more than one caller needs the number, and it is the
// SINGLE measurement behind both the plan caps and the operator-side
// per-repo size cap (#197). One measurement means the operator cap and the
// plan cap can never disagree about how big a repository is.
//
// The measurement is the git side's (repos/diskusage, which says why it is
// a directory walk rather than `git count-objects`): app code never opens a
// repo, so a repo is measured by asking the git side (Measurer).
//
// The walk counts everything under the bare directory EXCEPT git's transient
// scratch (receive-pack quarantine and interrupted index-pack leftovers), so
// the number is not a raw du of the directory. See diskusage.RepoBytes for
// the rule and why those bytes must not be charged to a user.
//
// COST AND CACHING. The walk is O(files) and sits on the push admission
// path, so both levels are cached (see cache.go). A namespace rollup reuses
// the per-repo entries, so the steady state after a push to one repo is a
// single re-walk, not a walk of every repo in the namespace. Concurrent
// MISSES are collapsed onto one walk (Cache.collapse), so a burst costs one
// walk rather than one per pusher, and each caller can stop waiting on its
// own context without stopping that walk. rollupCeiling caps how many repos
// the walk enters; it is not a wall clock bound, because the per-repo walk
// itself takes no context. See rollupCeiling in cache.go for the exact worst
// case.
//
// REPORTED SIZES (#303). The git side now runs this same walk after every
// operation that changes a repo and reports the number; a Counter given
// those reports (Counter.Reported) reads them instead of walking, and the
// walk and its caches above serve only repos with no report yet. See
// reported.go.
package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// Measurer measures one repo on disk: the git side, which owns the repos.
// A failed measurement is 0, the fail-open direction every reader of the
// number takes (see diskusage.RepoBytes).
type Measurer interface {
	RepoDiskBytes(ctx context.Context, ns, name string) int64
}

// GitMeasurer measures through the git side's Lifecycle.MeasureRepo,
// naming the repo by the stable id Repos holds for it.
type GitMeasurer struct {
	Git   gitserver.Lifecycle
	Repos registry.Store
}

// RepoDiskBytes implements Measurer.
func (m GitMeasurer) RepoDiskBytes(ctx context.Context, ns, name string) int64 {
	if m.Git == nil {
		return 0
	}
	n, err := m.Git.MeasureRepo(ctx, gitserver.MeasureRequest{Repo: registry.LookupRepoID(ctx, m.Repos, ns, name)})
	if err != nil {
		return 0
	}
	return n
}

// RepoKey is a repo's key in a Cache: shaped like the repo's place on disk
// (<ns>/<name>.git), so its namespace's key is its parent (see
// NamespaceDirOfPath).
func RepoKey(ns, name string) string { return ns + "/" + name + ".git" }

// Counter measures repo and namespace storage. The zero value is usable and
// measures nothing; every dependency is optional so partially-wired servers
// and tests degrade to a smaller answer rather than panicking.
//
// A Counter is a value: copies share Cache, so passing it around is cheap
// and keeps one cache per wiring site. Same shape as members.Counter.
type Counter struct {
	// Repos supplies the namespace's repo rows. ListByNamespace is used, not
	// List: it is namespace-scoped and it surfaces read errors, which the
	// fail-open policy depends on.
	Repos registry.Store
	// Measure measures the repos with no reported size. Nil measures
	// nothing: every repo reads as 0 and no namespace is rolled up.
	Measure Measurer
	// Cache is the optional TTL cache. Nil means uncached, which is what
	// the tests and any human-rate caller want.
	//
	// A NIL CACHE ALSO MEANS AN UNINTERRUPTIBLE NAMESPACE ROLLUP. There is
	// no flight to hang the work on, so measureNamespace runs inline on the
	// caller's goroutine, still under the detached context that exists to
	// protect OTHER sharers from this caller's cancellation. With no
	// sharers to protect, the effect is that cancellation arriving mid-walk
	// reaches nothing and the caller blocks until the walk finishes or
	// rollupCeiling expires. An already-canceled caller still returns
	// immediately (NamespaceBytes checks before measuring). Accepted rather
	// than fixed: every wiring site passes a Cache, and a goroutine plus a
	// select on the nil path would serve no production caller.
	Cache *Cache
	// Reported is the git side's reported sizes (see reported.go). When
	// set, a repo with a report is read from it and only a repo without one
	// is walked. Nil walks every repo.
	Reported Reported

	// repoMeasureStartedForTest, when non-nil, runs after RepoBytes
	// captures its generation and before the measurement starts. A test
	// seam, nil in production: the repo level has no other interleave point
	// (no registry read, just the measurement), so this is the only way a
	// test can land an Invalidate deterministically inside the
	// capture-to-put window. Unexported on purpose — the tests live in
	// this package, and nothing outside it has business in that window.
	repoMeasureStartedForTest func(key string)
}

// RepoBytes is the cached on-disk size of ns/name, measured by the git side
// on a miss. It is the same seam the #197 per-repo size cap reads.
func (c Counter) RepoBytes(ctx context.Context, ns, name string) int64 {
	key := RepoKey(ns, name)
	if n, ok := c.Cache.repo(key); ok {
		return n
	}
	// Capture the key's generation BEFORE the walk starts (#231). An
	// Invalidate landing anywhere between here and the put moves the
	// generation, and the put is dropped — otherwise this walk's
	// pre-invalidation number would overwrite the invalidation and sit in
	// the map for a full TTL. The stale number is still RETURNED to this
	// one caller (it was true when the walk ran, and re-walking would
	// serialize measurement behind invalidation for no consumer that
	// needs it); the guard is about what the NEXT caller is served.
	gen := c.Cache.repoGeneration(key)
	if c.repoMeasureStartedForTest != nil {
		c.repoMeasureStartedForTest(key)
	}
	var n int64
	if c.Measure != nil {
		n = c.Measure.RepoDiskBytes(ctx, ns, name)
	}
	c.Cache.putRepo(key, n, gen)
	return n
}

// NamespaceBytes is the storage pool consumption of ns: the sum of every
// registered repo under it, PUBLIC AND PRIVATE ALIKE. Unlike the member
// count, visibility is irrelevant here — a public repo occupies exactly as
// much of the volume as a private one, and the published table caps a
// namespace's storage without qualification.
//
// Repos are enumerated from the REGISTRY rather than by walking the volume,
// so a leftover directory from a crashed deletion (an orphan no registered
// id names) is not charged to the user. Orphans are an operator problem
// (gsadmin storage doctor lists what the truth holds that the app does
// not); they must not eat someone's quota.
//
// FAIL OPEN: on error it returns the best-effort total it did compute
// ALONGSIDE a joined error, and callers must read a non-nil error as
// "allow". A failed directory read must never be the reason a namespace
// loses writes; this matches members.NamespaceMembers and httpapi's
// NamespaceWritable, which already fail open.
//
// CONCURRENT MISSES COLLAPSE (#228). A cache miss is routine rather than
// exceptional — the TTL is 30s, so any namespace idle that long is cold, and
// every restart and deploy empties both levels — and this sits on the push
// admission path UPSTREAM of the git slot governor, where nothing else bounds
// how many of these run at once. So the rollup runs inside a singleflight
// keyed by the same absolute namespace dir as the cache: N simultaneous
// pushes into a cold namespace share ONE walk instead of starting N.
func (c Counter) NamespaceBytes(ctx context.Context, ns string) (int64, error) {
	// Every repo reported: the sum, read fresh each time (two indexed
	// queries), so no cache stands between a report and the next reader.
	if total, ok := c.reportedNamespace(ctx, ns); ok {
		return total, nil
	}
	// The cache key is the namespace, matching Cache.Invalidate's
	// NamespaceDirOfPath of a RepoKey. A counter with no Measurer never
	// reaches a cache write (namespaceBytes returns (0, nil) before
	// measuring).
	if c.Measure == nil {
		// Nothing to measure with, and so nothing to collapse or cache.
		return c.namespaceBytes(ctx, ns)
	}
	key := ns
	if n, ok := c.Cache.namespace(key); ok {
		return n, nil
	}
	if err := ctx.Err(); err != nil {
		// A caller that is already gone gets the fail-open answer without
		// starting or joining a walk. Checked HERE rather than left to the
		// select inside Cache.collapse because a select with both arms ready
		// picks at random: this makes an already-canceled call deterministic.
		return 0, err
	}
	// One walk per namespace per miss, however many callers miss at once
	// (#228). The flight key is the same namespace key the cache is keyed
	// by, so a collapse and a cache hit can never disagree about which
	// namespace they are talking about.
	return c.Cache.collapse(ctx, key, func() (int64, error) {
		return c.measureNamespace(ctx, key, ns)
	})
}

// measureNamespace is the body of one flight: the rollup, plus the cache
// write that lets the next caller skip it.
//
// THE WALK RUNS UNDER A DETACHED CONTEXT. ctx here belongs to whichever
// caller happened to open the flight, and every other caller in the flight is
// waiting on its result — so honoring that one caller's cancellation would
// let a single disconnecting client abort a measurement several other pushes
// are blocked on. context.WithoutCancel keeps the request's VALUES (trace and
// log correlation still work) while dropping its cancellation and deadline.
// The waiters' own cancellation is handled where it belongs, in
// Cache.collapse, which lets each caller stop waiting without touching the
// shared walk.
//
// Detaching is what makes rollupCeiling necessary rather than
// decorative: it is now the only thing that stops the walk. What it
// stops is the LOOP, at the next repo boundary, so a walk already inside
// one repo runs that repo to completion first.
func (c Counter) measureNamespace(ctx context.Context, key, ns string) (int64, error) {
	// Re-check under the flight. singleflight only collapses callers that
	// OVERLAP in the flight, so a caller that missed the cache just before
	// another flight wrote it would otherwise re-walk for nothing.
	if n, ok := c.Cache.namespace(key); ok {
		return n, nil
	}
	// Capture the key's generation BEFORE any measuring starts — the
	// registry read included (#231). An Invalidate landing anywhere
	// between here and the put below moves the generation and the put is
	// dropped, so a rollup of pre-invalidation state cannot pin itself
	// for a TTL, whatever order competing flights finish in. Captured
	// AFTER the re-check above: a hit needs no guard, and a walk that
	// starts after an invalidation is measuring post-invalidation state,
	// which is exactly what the invalidation asked for.
	gen := c.Cache.namespaceGeneration(key)
	walkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollupCeiling)
	defer cancel()

	total, err := c.namespaceBytes(walkCtx, ns)
	if err != nil {
		// An ERRORED ROLLUP is never cached, so a registry read failure, a
		// path failure or an exhausted rollupCeiling cannot pin its partial
		// total for a TTL. Every caller sharing this flight gets the same
		// (partial, err) pair and every one of them fails open on it.
		//
		// This does NOT cover a degraded per-repo WALK. RepoBytes swallows
		// unreadable entries and returns (total, nil), so a permission
		// hiccup inside one repo produces a silently low number that IS
		// cached at both levels for a full TTL, with no error and no log
		// line. That is accepted: undercounting reads as under quota, which
		// allows, and every consumer of this number is a gate that must
		// fail open.
		return total, err
	}
	c.Cache.putNamespace(key, total, gen)
	return total, nil
}

// namespaceBytes is the uncached rollup. Cancellation is checked ONCE PER
// REPO, so the granularity of a canceled rollup is one repo's walk, not one
// file; a canceled rollup returns its partial total alongside a non-nil
// error, which the fail-open contract reads as "allow" and which keeps the
// truncated number out of the cache. Its ctx is the DETACHED, ceiling-bounded
// one built by measureNamespace, not a caller's — see that function for why.
//
// The per-repo cache under this loop is what keeps the collapsed walk cheap
// in the steady state; the per-repo level itself is NOT collapsed, because
// duplicating one repo's walk costs one repo's walk, which is the pre-#197
// status quo and not the amplification #228 is about.
func (c Counter) namespaceBytes(ctx context.Context, ns string) (int64, error) {
	if c.Repos == nil || c.Measure == nil {
		return 0, nil
	}
	rows, err := c.Repos.ListByNamespace(ctx, ns)
	var errs []error
	if err != nil {
		errs = append(errs, fmt.Errorf("list repos for %q: %w", ns, err))
	}
	// The repos that do have a report are read from it; only the rest are
	// walked. An unreadable report set walks them all, as before reports.
	var reported map[string]int64
	if c.Reported != nil && len(rows) > 0 {
		if reported, err = c.Reported.NamespaceSizes(ctx, ns); err != nil {
			reported = nil
		}
	}
	var total int64
	for i := range rows {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if n, ok := reported[rows[i].Name]; ok {
			total += n
			continue
		}
		if err := gsrepo.Validate(rows[i].Namespace, rows[i].Name); err != nil {
			errs = append(errs, fmt.Errorf("path for %s: %w", rows[i].QualifiedName(), err))
			continue
		}
		// Per-repo cached: a rollup right after a push to one repo re-walks
		// only that repo, not the whole namespace.
		total += c.RepoBytes(ctx, rows[i].Namespace, rows[i].Name)
	}
	return total, errors.Join(errs...)
}

// Invalidate drops the cached size of ns/name AND the cached total of its
// namespace. Call it after any write into a repository (push,
// fetch, gc) so the next admission re-measures instead of trusting a
// pre-write reading. Invalidating the namespace alongside the repo is the
// point: without it a push would refresh the per-repo cap but leave the pool
// stale for a full TTL, and the pool is the gate with the wider blast
// radius.
//
// An invalidation also outruns any measurement already in flight: every
// cache put is generation-guarded (#231), so a walk that started before this
// call cannot write its pre-invalidation number back afterwards. That closes
// the one staleness window in this design that OVER-counts — a repo DELETE
// racing a rollup — where a stale total REFUSES a user who just did what the
// refusal told them to do.
func (c Counter) Invalidate(ns, name string) { c.Cache.Invalidate(RepoKey(ns, name)) }
