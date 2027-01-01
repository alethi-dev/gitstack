package repocache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Sync syncs repo's cache now and reports what it did. Reads sync on
// Open; this is for jobs and tests.
func (m *Manager) Sync(ctx context.Context, repoID string) (SyncResult, error) {
	c, err := m.cacheFor(repoID)
	if err != nil {
		return SyncResult{}, err
	}
	res, err := m.sync(ctx, c, nil)
	c.release()
	if err != nil {
		m.dropIfGone(repoID, err)
	}
	return res, err
}

// EvictEvery is how often EvictJob measures the caches and evicts idle
// ones down to Options.Budget. Between passes, a fill that would take the
// caches past the budget evicts first (makeRoom).
const EvictEvery = 5 * time.Minute

// trashPrefix names the folders a cache, or a cache's scratch, is moved
// into to be deleted outside the manager's lock. New removes any a dead
// process left.
const trashPrefix = ".evicted-"

// CacheStats is what the caches use on this server's disk, for
// server_health.
type CacheStats struct {
	// Bytes is the caches' size as the last eviction pass measured it,
	// plus the packs syncs downloaded since and less what was evicted
	// since: an estimate between passes, since pushes and scratch grow the
	// caches too. Repos is the number of caches on disk, counted the same
	// way.
	Bytes int64
	Repos int64
	// Budget is Options.Budget; zero never evicts.
	Budget int64
	// Evictions and EvictedBytes count the caches evicted, and their
	// bytes, since the manager started: by EvictJob's passes and by fills
	// that made room.
	Evictions    uint64
	EvictedBytes uint64
	// ColdFills counts the syncs since the manager started that filled a
	// cache from nothing; RequestColdFills the ones of those a request
	// ran, not a background job, so the request waited on the fill. A
	// request that waits behind a job's fill of the same cache is not
	// counted.
	ColdFills        uint64
	RequestColdFills uint64
}

// CacheStats reports the caches' use of the disk.
func (m *Manager) CacheStats() CacheStats {
	return CacheStats{
		Bytes: max(m.cacheBytes.Load(), 0), Repos: max(m.cacheRepos.Load(), 0), Budget: m.opts.Budget,
		Evictions: m.evictions.Load(), EvictedBytes: m.evictedBytes.Load(),
		ColdFills: m.coldFills.Load(), RequestColdFills: m.requestColdFills.Load(),
	}
}

// EvictJob is the eviction job: every EvictEvery, once at start, and
// after a full sync (a fill), it measures the caches and evicts idle ones,
// least recently used first, until they fit in Options.Budget, then tidies
// the rest (Evict). First it drops the caches of deleted stores,
// whatever the budget (DropRetired). It runs on every server, over its own caches.
func (m *Manager) EvictJob() jobs.Job {
	return jobs.Job{Name: "storage-cache-evict", Scope: jobs.PerServer, Interval: EvictEvery, Immediate: true, Wake: m.filled,
		Run: func(ctx context.Context) {
			if _, err := m.DropRetired(ctx); err != nil && ctx.Err() == nil {
				m.opts.Logger.Warn("repocache: drop the caches of deleted stores; the next pass tries again", "err", err)
			}
			if _, err := m.Evict(ctx); err != nil && ctx.Err() == nil {
				m.opts.Logger.Warn("repocache: the eviction pass did not finish; the next one tries again", "err", err)
			}
		}}
}

// DropRetired deletes this server's idle caches of stores the truth marks
// deleted or no longer has, and returns their ids. An operation that finds
// its store gone drops that cache itself (dropIfGone); this is for the
// ones nothing asks for again, such as the store a repo had before its
// history was rewritten, whose content must not stay on a server's disk.
// One read as a store set aside a short while ago stays (OpenStaged).
func (m *Manager) DropRetired(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(m.opts.Root)
	if err != nil {
		return nil, fmt.Errorf("repocache: drop retired: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".git"); ok && e.IsDir() && repoIDRe.MatchString(id) {
			ids = append(ids, id)
		}
	}
	states, err := m.opts.Refs.States(ctx, ids)
	if err != nil {
		return nil, err
	}
	var dropped []string
	for _, id := range ids {
		if st, ok := states[id]; ok && (!st.Deleted || m.stagedInUse(id)) && !m.isTainted(id) {
			continue
		}
		if m.Drop(id) {
			dropped = append(dropped, id)
		}
	}
	if m.stores.clearAgain.Swap(false) {
		m.opts.Forget()
	}
	return dropped, nil
}

// dropTainted deletes a cache that holds objects the commit step refused,
// so that nobody reads them from it by id. One still in use goes with the
// next DropRetired.
func (m *Manager) dropTainted(c *cache) {
	if m.isTainted(c.repoID) {
		m.Drop(c.repoID)
	}
}

func (m *Manager) isTainted(repoID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.caches[repoID]
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tainted
}

// Evict deletes idle caches, least recently used first, until the caches
// on disk fit in Options.Budget, and returns the repos it evicted. A cache
// is idle when no request is using it (its in-use count is zero) and no
// operation holds its repo's lease here, so a long clone never loses its
// folder. Caches left on disk by an earlier process count as idle and
// oldest. With a zero budget it only measures. This replaces the low-disk
// guard once caches are the only repos on disk. After the pass, so no
// fill waiting on the pass waits on them, it packs the loose refs of each
// idle cache the pass found with packLooseRefs or more (packIdle), then
// writes the commit-graph of each kept cache with objects newer than its
// graph (writeGraph).
func (m *Manager) Evict(ctx context.Context) ([]string, error) {
	evicted, tidy, err := m.evictPass(ctx, m.opts.Budget, "")
	errs := []error{err}
	for _, t := range tidy {
		if ctx.Err() != nil {
			break
		}
		if t.loose >= packLooseRefs {
			if _, err := m.packIdle(ctx, t.repoID); err != nil {
				errs = append(errs, fmt.Errorf("repocache: pack the refs of %s: %w", t.repoID, err))
			}
		}
		if t.graphBehind {
			if _, err := m.writeGraph(ctx, t.repoID, t.newestObj); err != nil {
				errs = append(errs, fmt.Errorf("repocache: %s: %w", t.repoID, err))
			}
		}
	}
	return evicted, errors.Join(errs...)
}

// tidyWork is what EvictJob's pass leaves to do in a cache it kept.
type tidyWork struct {
	repoID string
	cacheSize
}

// evictTo is one eviction pass: it measures every cache, then evicts idle
// ones, least recently used first, until the caches fit in target bytes,
// never keep's (a fill making room for itself). Passes run one at a time,
// so two never count the same folder. A cache that cannot be measured or
// moved aside is skipped, and the pass goes on with the others: one bad
// folder must not leave the disk to fill. The error joins what it skipped.
// A fill's pass that ends over its target marks the caches stuck (no
// later fill walks them again for nothing); EvictJob's pass clears it.
func (m *Manager) evictTo(ctx context.Context, target int64, keep string) ([]string, error) {
	evicted, _, err := m.evictPass(ctx, target, keep)
	return evicted, err
}

// evictPass is evictTo, also listing the caches it kept that have
// packLooseRefs loose refs or more, or objects newer than their
// commit-graph.
func (m *Manager) evictPass(ctx context.Context, target int64, keep string) (evicted []string, tidy []tidyWork, err error) {
	m.evictMu.Lock()
	defer m.evictMu.Unlock()
	m.passes.Add(1)
	entries, err := os.ReadDir(m.opts.Root)
	if err != nil {
		return nil, nil, fmt.Errorf("repocache: evict: %w", err)
	}
	type candidate struct {
		repoID string
		cacheSize
		used time.Time
	}
	var (
		all   []candidate
		total int64
		errs  []error
	)
	for _, e := range entries {
		repoID, ok := strings.CutSuffix(e.Name(), ".git")
		if !e.IsDir() || !ok || !repoIDRe.MatchString(repoID) {
			continue
		}
		size, err := measure(filepath.Join(m.opts.Root, e.Name()))
		if err != nil {
			errs = append(errs, fmt.Errorf("repocache: measure %s: %w", repoID, err))
			continue
		}
		total += size.bytes
		cand := candidate{repoID: repoID, cacheSize: size}
		m.mu.Lock()
		if c := m.caches[repoID]; c != nil {
			c.mu.Lock()
			cand.used = c.lastUsed
			c.mu.Unlock()
		}
		m.mu.Unlock()
		all = append(all, cand)
	}
	slices.SortFunc(all, func(a, b candidate) int { return a.used.Compare(b.used) })

	var freed int64
	if m.opts.Budget > 0 {
		for _, cand := range all {
			if total <= target {
				break
			}
			if cand.repoID == keep {
				continue
			}
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				break
			}
			trash, ok, err := m.detach(cand.repoID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !ok {
				continue
			}
			os.RemoveAll(trash)
			total -= cand.bytes
			freed += cand.bytes
			evicted = append(evicted, cand.repoID)
		}
	}
	m.cacheBytes.Store(total)
	m.cacheRepos.Store(int64(len(all) - len(evicted)))
	m.stuck.Store(keep != "" && total > target)
	m.evictions.Add(uint64(len(evicted)))
	m.evictedBytes.Add(uint64(freed))
	if len(evicted) > 0 {
		m.opts.Logger.Info("repocache: evicted idle caches to stay in the budget",
			"evicted", len(evicted), "freed_bytes", freed, "cache_bytes", total, "budget", m.opts.Budget, "repos", sample(evicted))
	}
	if m.opts.Budget > 0 && total > target && keep == "" {
		m.opts.Logger.Warn("repocache: the caches are over their budget and every other cache is in use",
			"cache_bytes", total, "budget", m.opts.Budget)
	}
	for _, cand := range all {
		if (cand.loose >= packLooseRefs || cand.graphBehind) && !slices.Contains(evicted, cand.repoID) {
			tidy = append(tidy, tidyWork{repoID: cand.repoID, cacheSize: cand.cacheSize})
		}
	}
	return evicted, tidy, errors.Join(errs...)
}

// makeRoom is eviction under pressure: before a sync of repoID downloads
// need bytes of packs, it evicts idle caches, least recently used first,
// when the caches would pass Options.Budget with them. The fill goes
// ahead either way: the budget is a target for eviction, not a cap on
// reads, and the room guard of the jobs that need scratch space holds
// them back while the disk is short. It does not walk the caches for
// nothing: a fill bigger than the whole budget evicts nothing (emptying
// the disk of every idle cache would not make it fit), and after a fill's
// pass found every other cache in use (stuck), later fills skip the walk
// while the caches stay over the budget, until EvictJob's next pass. A
// fill that a pass leaves over the budget is logged.
func (m *Manager) makeRoom(ctx context.Context, repoID string, need int64) {
	budget := m.opts.Budget
	if budget <= 0 || need <= 0 {
		return
	}
	if need >= budget {
		m.opts.Logger.Warn("repocache: a fill is bigger than the whole cache budget; it evicts nothing",
			"repo", repoID, "need_bytes", need, "budget", budget)
		return
	}
	est := m.cacheBytes.Load()
	if est+need <= budget || (m.stuck.Load() && est >= budget) {
		return
	}
	evicted, err := m.evictTo(ctx, budget-need, repoID)
	if err != nil && ctx.Err() == nil {
		m.opts.Logger.Warn("repocache: making room for a fill", "repo", repoID, "err", err)
	}
	if total := m.cacheBytes.Load(); total+need > budget {
		m.opts.Logger.Warn("repocache: a fill takes the caches past their budget; every other cache is in use",
			"repo", repoID, "need_bytes", need, "cache_bytes", total, "budget", budget, "evicted", len(evicted))
	}
}

// missingBytes is what a sync downloads of packs: the bytes of those not
// in packDir yet.
func missingBytes(packDir string, packs []refstore.PackFile) int64 {
	var n int64
	for _, p := range packs {
		if sum, err := packChecksum(p.File); err == nil && packPlaced(packDir, sum) {
			continue
		}
		n += p.Bytes
	}
	return n
}

// detach moves an idle cache's folder aside, under the manager's lock so
// no Open or BeginWrite can start using it meanwhile (both count their
// use under the same lock, in cacheFor), and forgets the cache. The next
// Open of the repo cold-fills a fresh folder. A cache with no folder
// (never filled, or removed by a Drop or another pass meanwhile) is
// forgotten too, and reported as not detached.
func (m *Manager) detach(repoID string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.caches[repoID]
	if c != nil {
		c.mu.Lock()
		busy := c.inUse > 0 || c.writer != nil
		c.mu.Unlock()
		if busy {
			return "", false, nil
		}
	}
	dir := filepath.Join(m.opts.Root, repoID+".git")
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		delete(m.caches, repoID)
		return "", false, nil
	}
	trash, err := os.MkdirTemp(m.opts.Root, trashPrefix)
	if err != nil {
		return "", false, fmt.Errorf("repocache: evict %s: %w", repoID, err)
	}
	if err := os.Rename(dir, filepath.Join(trash, "repo.git")); err != nil {
		os.Remove(trash)
		return "", false, fmt.Errorf("repocache: evict %s: %w", repoID, err)
	}
	delete(m.caches, repoID)
	return trash, true, nil
}

// InUse reports how many requests are using repo's cache, and whether one
// of this server's operations holds its lease.
func (m *Manager) InUse(repoID string) (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.caches[repoID]
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inUse, c.writer != nil
}

// dirBytes sums the sizes of the files under dir. A cache in use changes
// while it is walked (a sync's lock files and temporary packs come and
// go), so a file or folder that vanishes during the walk counts as gone,
// not as a failure of the whole eviction pass.
func dirBytes(dir string) (int64, error) {
	size, err := measure(dir)
	return size.bytes, err
}

// cacheSize is what measure finds in a cache.
type cacheSize struct {
	bytes int64
	// loose is the files under refs/.
	loose int
	// graphBehind is an object file (a pack or a loose object) newer than
	// the newest commit-graph file, or objects and no graph. newestObj is
	// the newest object file's time.
	graphBehind bool
	newestObj   time.Time
}

// measure is dirBytes, also counting the cache's loose refs (the files
// under its refs/ folder) and telling whether its commit-graph is behind
// its objects. A transaction's temporary files under refs/ count while
// they last, which is close enough for a threshold.
func measure(dir string) (cacheSize, error) {
	var (
		size                cacheSize
		newestObj, newestCG time.Time
	)
	sep := string(filepath.Separator)
	refsDir := filepath.Join(dir, "refs") + sep
	objectsDir := filepath.Join(dir, "objects") + sep
	infoDir := filepath.Join(dir, "objects", "info") + sep
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		size.bytes += info.Size()
		lock := strings.HasSuffix(path, ".lock")
		switch {
		case strings.HasPrefix(path, refsDir):
			if !lock {
				size.loose++
			}
		case strings.HasPrefix(path, infoDir):
			// The graph is objects/info/commit-graph, or a chain of layers
			// under objects/info/commit-graphs/.
			if !lock && strings.Contains(path[len(infoDir):], "commit-graph") && info.ModTime().After(newestCG) {
				newestCG = info.ModTime()
			}
		case strings.HasPrefix(path, objectsDir):
			// A pack or a loose object; an upload's or a receive's
			// scratch (tmp_) is not one yet.
			if !strings.HasPrefix(path[len(objectsDir):], "pack"+sep+"tmp_") && !strings.HasPrefix(d.Name(), "tmp_") && info.ModTime().After(newestObj) {
				newestObj = info.ModTime()
			}
		}
		return nil
	})
	size.graphBehind, size.newestObj = newestObj.After(newestCG), newestObj
	return size, err
}
