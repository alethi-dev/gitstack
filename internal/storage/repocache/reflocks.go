package repocache

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// deadLockAge is how long a ref's lock must have gone untouched before
// clearDeadRefLocks removes it. The check for a live write is what makes a
// lock dead; the age is a second guard.
const deadLockAge = 10 * time.Second

// refLocks lists the lock files a ref transaction takes in the bare repo
// at dir: HEAD's and packed-refs', and every *.lock under refs/ and logs/.
func refLocks(dir string) []string {
	var locks []string
	for _, name := range []string{"HEAD.lock", "packed-refs.lock"} {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); err == nil {
			locks = append(locks, path)
		}
	}
	for _, sub := range []string{"refs", "logs"} {
		filepath.WalkDir(filepath.Join(dir, sub), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".lock") {
				locks = append(locks, path)
			}
			return nil
		})
	}
	return locks
}

// clearDeadRefLocks removes the ref locks a git that was killed left in
// c, at least deadLockAge old, and reports whether it removed any. git
// refuses every later change of a ref while its lock is there, so one left
// behind fails each sync and write of the repo until the file is gone. New
// clears them at a start; this does while the server runs.
//
// The caller holds c.syncMu with no writer active. Only syncs and writes
// change a cache's refs: syncMu keeps out the first, and while an earlier
// write that lost its lease has not ended (its git may still run) nothing
// is removed. A lock found otherwise has no live owner.
//
// The dead git may have moved some of its refs, so the cache is marked
// stale and its next sync rereads every one.
func (m *Manager) clearDeadRefLocks(c *cache) bool {
	locks := refLocks(c.dir)
	if len(locks) == 0 || m.hasWrite(c) {
		return false
	}
	// A cold cache's fill clears its own.
	if st, err := c.readState(); err != nil || st == nil {
		return false
	}
	var removed []string
	for _, l := range locks {
		if info, err := os.Lstat(l); err == nil && time.Since(info.ModTime()) >= deadLockAge && os.Remove(l) == nil {
			removed = append(removed, strings.TrimPrefix(l, c.dir+string(filepath.Separator)))
		}
	}
	if len(removed) == 0 {
		return false
	}
	m.opts.Logger.Warn("repocache: removed the ref locks a killed git left", "repo", c.repoID, "locks", removed)
	if err := c.markStale(); err != nil {
		// The mark is kept in memory whatever the disk said.
		m.opts.Logger.Error("repocache: mark a cache stale after removing its locks", "repo", c.repoID, "err", err)
	}
	return true
}

// hasWrite reports whether a write on c that began has not ended,
// including one whose lease was lost.
func (m *Manager) hasWrite(c *cache) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.writes {
		if w.c == c {
			return true
		}
	}
	return false
}
