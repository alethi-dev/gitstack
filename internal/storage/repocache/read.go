package repocache

import (
	"errors"
	"os"
	"regexp"
)

// ErrMissingObject is a read's report that the cache lacks an object it
// needed: git or go-git could not find one its refs reach. A read
// passes an error matching it to its view's Recover (Locker.OpenRead),
// which then syncs the cache in full so the read can try once more
// (docs/design/2026-10-17-cloud-storage.md,
// Reads: "a server whose cache lacks a wanted object syncs and tries
// again").
var ErrMissingObject = errors.New("repocache: the cache lacks an object")

// missingObjectRe matches what git prints when a repo lacks an object:
// upload-pack's "Could not read <oid>" and "Failed to traverse parents",
// "missing blob/tree/commit", "bad object", "unable to read".
var missingObjectRe = regexp.MustCompile(`(?i)could not read [0-9a-f]{40}|failed to traverse parents|missing (blob|tree|commit|tag)|bad object|unable to read [0-9a-f]{40}|fatal: loose object [0-9a-f]{40}`)

// MissingObject reports whether git's output says the repo lacks an
// object, for a read that turns it into ErrMissingObject.
func MissingObject(output string) bool { return missingObjectRe.MatchString(output) }

// MarkStale marks repo's cache dirty, so its next sync rereads every ref
// and downloads every live pack it lacks, and checks its recorded packs
// again. A cache that does not exist yet is cold anyway.
func (m *Manager) MarkStale(repoID string) error {
	c, err := m.cacheFor(repoID)
	if err != nil {
		return err
	}
	defer c.release()
	c.mu.Lock()
	c.packsChecked = false
	c.mu.Unlock()
	if _, err := os.Stat(c.dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return c.markStale()
}
