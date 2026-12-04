package repocache

import (
	"context"
	"fmt"
	"time"
)

// writeGraph brings repoID's commit-graph up to date with the cache's
// objects up to upTo (the newest object file's time), if the cache is
// warm and no write covered upTo yet: `git commit-graph write --reachable
// --split`, which adds a layer for the commits the graph lacks. It
// reports whether it ran git. New objects with no new commit (a merged
// pack from compaction, a tag's object, a push that aborted) leave the
// graph's files as they were, so the cache remembers what it covered. Without
// one, every walk of the repo's history parses each commit it meets: a
// clone counts its objects that way, and a push's connectivity check
// parses every ref's commit, about 8,000 in GitStack's repo. The volume
// has one from git gc; a cache gets one from here.
//
// It holds a use, so nothing evicts the cache while git writes, and
// leaves the cache's last-used time alone. It needs no idle cache: git
// writes the graph beside the old one under a lock and renames it into
// place, so a reader sees the old graph or the new, and a commit the
// graph lacks is read from its object as before. Nothing else writes a
// cache's graph (gitcmd turns git's own housekeeping off). A write
// killed with the process leaves a lock that the next process's New
// removes (deadLocks); one git killed alone, with the server left
// running, leaves a lock that ScratchJob's pass removes once it is old
// and the cache idle (clearStaleIndexLocks).
func (m *Manager) writeGraph(ctx context.Context, repoID string, upTo time.Time) (bool, error) {
	c, err := m.useCache(repoID, false)
	if err != nil {
		return false, err
	}
	defer func() {
		c.mu.Lock()
		c.inUse--
		c.mu.Unlock()
	}()
	c.mu.Lock()
	covered := !upTo.After(c.graphed)
	c.mu.Unlock()
	if covered {
		return false, nil
	}
	// A cold cache is left to its fill: its refs come last.
	if st, err := c.readState(); err != nil || st == nil {
		return false, err
	}
	if _, err := git(ctx, c.dir, nil, "commit-graph", "write", "--reachable", "--split"); err != nil {
		return true, fmt.Errorf("repocache: write the commit-graph: %w", err)
	}
	c.mu.Lock()
	c.graphed = upTo
	c.mu.Unlock()
	return true, nil
}
