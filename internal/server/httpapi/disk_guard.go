package httpapi

// Low-disk read-only degrade (#198). Every write to a repo runs in its
// cache on the disk of the storage core's folder
// (config.StorageConfig.CoreFolder); when that disk fills, pushes, lands
// and imports fail with no warning. The diskGuard watches free space on
// that disk and, below a configured low-water mark, flips the server into a
// read-only mode: pushes, review landing, and imports are refused with a
// clear message while clone/fetch and the rest of the read surface keep
// working. Recovery is automatic: the next reading above the mark lifts the
// refusal, with no restart and no operator action beyond freeing space.

import (
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/health"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// diskGuardTTL bounds how often the guard issues a statfs. The syscall is
// cheap, but the transport path is hot; a 10s cache keeps the guard O(1) per
// request while still degrading (and recovering) within seconds of the
// disk crossing the mark.
const diskGuardTTL = 10 * time.Second

// diskGuard caches a statfs reading of the disk the repo caches are on and
// compares free space against the low-water mark. Safe for concurrent use.
type diskGuard struct {
	path    string
	minFree uint64
	ttl     time.Duration
	// usage is the statfs seam, health.DiskUsage in production; tests swap
	// in canned readings to drive the guard below and back above the mark.
	usage func(path string) (total, free uint64, err error)

	mu        sync.Mutex
	checkedAt time.Time
	total     uint64
	free      uint64
	err       error
}

// newDiskGuard builds the guard for path. minFree <= 0 or an empty path
// disables it: low() is then always false and stats() reports zeros.
func newDiskGuard(path string, minFree int64) *diskGuard {
	g := &diskGuard{path: path, ttl: diskGuardTTL, usage: health.DiskUsage}
	if minFree > 0 {
		g.minFree = uint64(minFree)
	}
	return g
}

// stats returns the cached disk reading, refreshing it when stale.
func (g *diskGuard) stats() (total, free uint64, err error) {
	if g == nil || g.path == "" {
		return 0, 0, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.checkedAt) >= g.ttl {
		g.total, g.free, g.err = g.usage(existingDir(g.path))
		g.checkedAt = time.Now()
	}
	return g.total, g.free, g.err
}

// low reports whether free space on the disk is below the low-water
// mark. A failed statfs fails OPEN (writes stay allowed): the guard exists to
// pre-empt a full disk, and refusing every write over a transient stat error
// would be a worse outage than the one it prevents; an actually-full disk
// still surfaces through the writes themselves.
func (g *diskGuard) low() bool {
	if g == nil || g.minFree == 0 {
		return false
	}
	_, free, err := g.stats()
	if err != nil {
		return false
	}
	return free < g.minFree
}

// storageWritable reports whether the cache disk has enough free space for
// writes. There is deliberately NO site-admin bypass, unlike the plan
// read-only gates: low disk is a physical limit, and an admin push can fill
// the disk exactly as fast as anyone else's.
func (s *Server) storageWritable() bool {
	return !s.disk.low()
}

// canFit reports whether roughly n more bytes can land on the cache disk
// without dropping free space below the low-water mark. Used to refuse a
// GitHub import whose reported size clearly cannot fit before a byte of it
// is cloned (#198). n <= 0 (size unknown) reports true, and a failed statfs
// fails open like low(): this is a best-effort early refusal, and the entry
// low() check plus the in-flight clone watch still stand behind it.
func (g *diskGuard) canFit(n int64) bool {
	if g == nil || g.minFree == 0 || n <= 0 {
		return true
	}
	_, free, err := g.stats()
	if err != nil {
		return true
	}
	return free >= g.minFree+uint64(n)
}

// storageReadOnlyMsg is the plain-text refusal the git transport serves while
// the disk is below the low-water mark. Plain text, the same precedent as
// acquireGitSlot's 503: the git CLI surfaces it verbatim.
const storageReadOnlyMsg = "gitstack: the server's disk is low on free space, so writes are temporarily disabled.\n" +
	"Clone and fetch still work. Writes resume automatically once the operator frees space.\n"

// storageReadOnlyAPIMsg is the JSON-envelope variant for API write paths
// (review landing, GitHub imports).
const storageReadOnlyAPIMsg = "the server's disk is low on free space; writes are temporarily disabled until space is freed"

// writeStorageReadOnly writes the git-transport refusal: 503 + Retry-After,
// matching the transient-overload contract of acquireGitSlot (the condition
// clears on its own once space frees, so clients may retry).
func writeStorageReadOnly(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "300")
	http.Error(w, storageReadOnlyMsg, http.StatusServiceUnavailable)
}

// writeStorageReadOnlyJSON writes the API refusal for JSON write paths.
func writeStorageReadOnlyJSON(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "300")
	writeErr(w, http.StatusServiceUnavailable, "storage_readonly", storageReadOnlyAPIMsg)
}

// storageReadOnlyRefusal is writeStorageReadOnlyJSON's refusal for the
// GitHub import, which the web import form also has to word.
func storageReadOnlyRefusal() *uiserver.GitHubRepoError {
	return &uiserver.GitHubRepoError{
		Status: http.StatusServiceUnavailable, Code: "storage_readonly",
		Message: storageReadOnlyAPIMsg, RetryAfter: "300",
	}
}

// existingDir is path, or the nearest folder above it that exists: the
// disk a folder the server has not made yet will be on.
func existingDir(path string) string {
	for p := path; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		if filepath.Dir(p) == p {
			return path
		}
	}
}
