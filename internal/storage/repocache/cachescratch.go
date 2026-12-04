package repocache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/scratch"
)

// The caches' scratch sweep: under the storage core it replaces the
// volume's scratch sweep and gc's temporary-pack sweep, which clean the
// volume's repos, with cleanup of this server's own caches. A git killed
// in a cache (a receive-pack at its timeout, a server killed mid-push)
// leaves the same scratch it leaves on the volume: receive-pack's
// quarantine under objects/, and git's tmp_* files under objects/ and
// objects/pack/ (scratch.RepoScratch). New clears the locks and the
// commit step's uploads a dead process left; this clears the rest, while
// the server runs.
//
// A cache's scratch is swept only while the cache is idle: no request
// uses it and no operation of this server holds its lease, the test
// eviction uses. Every git that runs in a cache runs under one of those,
// so an idle cache has no live owner for its scratch. The scratch is
// moved aside under the manager's lock, which keeps any use from starting
// meanwhile, and deleted outside it. The age is a second guard, not the
// first, as it is on the volume.
const (
	// ScratchSweepEvery is how often ScratchJob looks.
	ScratchSweepEvery = time.Hour
	// ScratchMinAge is how long an entry must have gone untouched.
	ScratchMinAge = time.Hour
)

// ScratchJob is the caches' scratch sweep, every ScratchSweepEvery and
// once at start, on every server over its own caches.
func (m *Manager) ScratchJob() jobs.Job {
	return jobs.Job{Name: "storage-cache-scratch-sweep", Scope: jobs.PerServer, Interval: ScratchSweepEvery, Immediate: true,
		Run: func(ctx context.Context) { m.SweepScratch(ctx, time.Now(), ScratchMinAge) }}
}

// SweepScratch removes the scratch at least minAge old (as of now) from
// every idle cache, and the commit-graph's and multi-pack-index's locks
// as old (clearStaleIndexLocks), and reports how many entries it removed
// and the scratch's bytes. A cache in use is left for the next pass.
func (m *Manager) SweepScratch(ctx context.Context, now time.Time, minAge time.Duration) (int, int64) {
	entries, err := os.ReadDir(m.opts.Root)
	if err != nil {
		return 0, 0
	}
	var (
		removed int
		freed   int64
	)
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		repoID, ok := strings.CutSuffix(e.Name(), ".git")
		if !e.IsDir() || !ok || !repoIDRe.MatchString(repoID) {
			continue
		}
		dir := filepath.Join(m.opts.Root, e.Name())
		removed += m.clearStaleIndexLocks(repoID, dir, now, minAge)
		var stale []scratch.Entry
		for _, s := range scratch.RepoScratch(dir) {
			if s.Stale(now, minAge) {
				stale = append(stale, s)
			}
		}
		if len(stale) == 0 {
			continue
		}
		trash, moved, err := m.setAside(repoID, stale)
		if err != nil {
			m.opts.Logger.Warn("repocache: set a cache's scratch aside", "repo", repoID, "err", err)
		}
		if trash == "" {
			continue
		}
		os.RemoveAll(trash)
		for _, s := range moved {
			removed++
			freed += s.Bytes
			m.opts.Logger.Info("repocache: removed stale git scratch from a cache", "repo", repoID, "entry", s.Rel(), "kind", string(s.Kind), "bytes", s.Bytes)
		}
	}
	if freed > 0 {
		m.cacheBytes.Add(-freed)
	}
	return removed, freed
}

// setAside moves stale, scratch of repoID's cache, into a trash folder
// while the cache is idle, under the manager's lock, and returns the
// folder ("" when nothing moved) and the entries it moved. A busy cache
// moves nothing. An entry gone since the listing is skipped quietly; a
// rename that fails otherwise stops the cache's sweep, keeping what moved.
func (m *Manager) setAside(repoID string, stale []scratch.Entry) (string, []scratch.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.caches[repoID]; c != nil {
		c.mu.Lock()
		busy := c.inUse > 0 || c.writer != nil
		c.mu.Unlock()
		if busy {
			return "", nil, nil
		}
	}
	trash, err := os.MkdirTemp(m.opts.Root, trashPrefix)
	if err != nil {
		return "", nil, fmt.Errorf("repocache: %w", err)
	}
	var (
		moved []scratch.Entry
		rerr  error
	)
	for i, s := range stale {
		if !scratch.IsRepoScratch(s.Anchor, s.Path, isDir(s.Path)) {
			continue
		}
		err := os.Rename(s.Path, filepath.Join(trash, fmt.Sprintf("%d-%s", i, filepath.Base(s.Path))))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			rerr = fmt.Errorf("repocache: %w", err)
			break
		}
		moved = append(moved, s)
	}
	if len(moved) == 0 {
		os.Remove(trash)
		return "", nil, rerr
	}
	return trash, moved, rerr
}

// indexLocks lists the lock files of a cache's commit-graph and
// multi-pack-index. EvictJob's pass writes the graph (writeGraph);
// nothing writes the index yet, but its lock is cleared the same way.
func indexLocks(dir string) []string {
	var locks []string
	for _, pattern := range []string{
		filepath.Join("objects", "pack", "multi-pack-index.lock"),
		filepath.Join("objects", "info", "commit-graph.lock"),
		filepath.Join("objects", "info", "commit-graphs", "*.lock")} {
		found, _ := filepath.Glob(filepath.Join(dir, pattern))
		locks = append(locks, found...)
	}
	return locks
}

// clearStaleIndexLocks removes the commit-graph's and multi-pack-index's
// locks at least minAge old (as of now) from repoID's cache while it is
// idle, and reports how many it removed. A git killed while it wrote one
// with the server left running (by the kernel, out of memory) leaves its
// lock, and git refuses every later write while it is there; New clears
// them only at a restart. The pass that writes them holds a use of the
// cache, so an idle cache has no live writer of either, and the check
// runs under the manager's lock, which keeps a use from starting.
func (m *Manager) clearStaleIndexLocks(repoID, dir string, now time.Time, minAge time.Duration) int {
	locks := indexLocks(dir)
	if len(locks) == 0 {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.caches[repoID]; c != nil {
		c.mu.Lock()
		busy := c.inUse > 0 || c.writer != nil
		c.mu.Unlock()
		if busy {
			return 0
		}
	}
	n := 0
	for _, l := range locks {
		if info, err := os.Lstat(l); err == nil && now.Sub(info.ModTime()) >= minAge && os.Remove(l) == nil {
			n++
			m.opts.Logger.Warn("repocache: removed a stale lock from an idle cache", "repo", repoID, "lock", l)
		}
	}
	return n
}

// isDir reports whether path is a folder, not following a symlink.
func isDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}
