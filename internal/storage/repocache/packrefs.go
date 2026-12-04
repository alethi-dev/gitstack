package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// A cache keeps its refs packed (docs/design/2026-10-24-storage-performance.md,
// C3). Loose, every ref is a file, and every git command that walks the
// refs reads them all: a repo with 11,000 refs takes hundreds of
// milliseconds a walk, against tens packed, and writing them loose on a
// cold fill takes seconds.

// packLooseRefs is how many loose refs a warm cache may gather before
// EvictJob's pass packs them. Each push writes a few (its pins and
// manifest), and packing a few into an already packed file is cheap.
const packLooseRefs = 100

// writePackedRefs gives a cold cache its refs as one packed-refs file
// instead of a loose file per ref. Only for a cache with no refs at all:
// a loose ref hides the packed one, so in a cache that has loose refs a
// written file would serve stale values. Nothing runs git in a cold cache
// before its first sync ends (reads and writes sync first, under
// syncMu), so writing the file under git's own lock and renaming it into
// place is enough. The header claims sorted (bytewise, as git sorts) and
// not peeled, so git peels a tag when asked. It returns how many refs it
// wrote.
func writePackedRefs(dir string, refs []refstore.Ref) (int, error) {
	live := make([]refstore.Ref, 0, len(refs))
	for _, r := range refs {
		if r.Target != "" {
			live = append(live, r)
		}
	}
	if len(live) == 0 {
		return 0, nil
	}
	slices.SortFunc(live, func(a, b refstore.Ref) int { return strings.Compare(a.Name, b.Name) })
	var buf bytes.Buffer
	buf.WriteString("# pack-refs with: sorted \n")
	for _, r := range live {
		buf.WriteString(r.Target + " " + r.Name + "\n")
	}
	lock := filepath.Join(dir, "packed-refs.lock")
	f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, fmt.Errorf("repocache: write packed-refs: %w", err)
	}
	_, werr := f.Write(buf.Bytes())
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		os.Remove(lock)
		return 0, fmt.Errorf("repocache: write packed-refs: %w", err)
	}
	if err := os.Rename(lock, filepath.Join(dir, "packed-refs")); err != nil {
		os.Remove(lock)
		return 0, fmt.Errorf("repocache: write packed-refs: %w", err)
	}
	return len(live), nil
}

// packRefs packs a cache's loose refs into packed-refs. git's pack-refs
// is housekeeping: gitcmd never runs a hook for it, so it changes no ref
// row (TestHousekeepingChangesNoRow). The caller holds the cache's
// syncMu, with nothing else running git in the cache: an update-ref of a
// packed ref and pack-refs both take packed-refs.lock, and git fails on a
// held lock rather than waits.
func packRefs(ctx context.Context, dir string) error {
	if _, err := git(ctx, dir, nil, "pack-refs", "--all"); err != nil {
		return fmt.Errorf("repocache: pack refs: %w", err)
	}
	return nil
}

// packIdle packs repoID's loose refs if its cache is idle: no request
// using it, no write holding it, and no sync running. A cache that is
// busy is left for the next pass; the reads and writes waiting on syncMu
// are never held up by one. A cold cache is left to its fill, which
// writes its refs packed. It reports whether it packed.
func (m *Manager) packIdle(ctx context.Context, repoID string) (bool, error) {
	// A use, so nothing evicts the cache while it packs, that leaves its
	// last-used time alone: packing is not a use eviction should see.
	c, err := m.useCache(repoID, false)
	if err != nil {
		return false, err
	}
	defer func() {
		c.mu.Lock()
		c.inUse--
		c.mu.Unlock()
	}()
	if !c.syncMu.TryLock() {
		return false, nil
	}
	defer c.syncMu.Unlock()
	c.mu.Lock()
	idle := c.inUse == 1 && c.writer == nil
	c.mu.Unlock()
	if !idle {
		return false, nil
	}
	if st, err := c.readState(); err != nil || st == nil {
		return false, err
	}
	return true, packRefs(ctx, c.dir)
}
