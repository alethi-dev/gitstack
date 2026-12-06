package aggregate

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime/debug"
	"strconv"
	"sync"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// etagSchemaVersion is mixed into every review ETag. Bump it whenever the
// aggregate/capabilities JSON shape changes (e.g. a new capability field) so that
// clients holding a cached aggregate refetch instead of being served a stale copy
// via 304 — the review's git state is unchanged, so nothing else in the ETag moves.
// It is a var (not const) only so tests can prove it affects the ETag.
var etagSchemaVersion = "8"

// etagBuildSeed combines the explicit schema version with the commit the
// binary was built from (buildRevision), so a redeploy auto-invalidates cached aggregates even when nobody
// remembered to bump etagSchemaVersion.
func etagBuildSeed() string {
	return etagSchemaVersion + "|" + buildRevision()
}

var (
	buildRevisionOnce   sync.Once
	buildRevisionCached string
)

// buildRevision returns the commit this binary was built from (see
// pickBuildRevision), read once.
func buildRevision() string {
	buildRevisionOnce.Do(func() {
		vcsRevision := ""
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" {
					vcsRevision = s.Value
				}
			}
		}
		buildRevisionCached = pickBuildRevision(vcsRevision, buildinfo.Commit)
	})
	return buildRevisionCached
}

// pickBuildRevision prefers the VCS revision Go stamps when building from a
// checkout, then the commit stamped with -X into buildinfo.Commit. The
// production image builds without .git, so only the stamped commit is there;
// without it every deploy would share one ETag seed. "unknown" only when
// neither is set (go run, the sandbox).
func pickBuildRevision(vcsRevision, stampedCommit string) string {
	if vcsRevision != "" {
		return vcsRevision
	}
	if stampedCommit != "" && stampedCommit != "unknown" {
		return stampedCommit
	}
	return "unknown"
}

// reviewETag is the aggregate's ETag: the snapshot's git-state ETag with
// the schema/build version folded in (see etagBuildSeed), so a server build
// with a changed aggregate shape invalidates cached aggregates rather than
// serving a stale one via 304. The viewed patchset and comment filter shape
// the body (comment placement, the comment list) without moving the git
// state, so they are folded in too: one review's URLs for two patchsets must
// never share a validator. access is the caller's access to the repo
// (accessKey): grants and org roles live outside git, and they decide the
// capabilities the body carries. The result is quoted, as an ETag is on the
// wire.
func reviewETag(gitETag string, viewPatchset int, filter, access string) string {
	h := sha256.New()
	h.Write([]byte("schema:"))
	h.Write([]byte(etagBuildSeed()))
	h.Write([]byte("\n"))
	h.Write([]byte("git:"))
	h.Write([]byte(gitETag))
	h.Write([]byte("\n"))
	h.Write([]byte("view:" + strconv.Itoa(viewPatchset) + "\nfilter:" + filter))
	h.Write([]byte("\naccess:" + access))
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}
