package repostate

import (
	"slices"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// MirrorCurrent reports whether the server's manifest (bm, the canonical view
// the manifest endpoint serves) is still the one this clone last saw (mirror,
// the branch's mirror ref), allowing for the review closes this clone made
// itself. The canonical view leaves out rows whose review is no longer open,
// and `gs review fold` closes the upper review on the server before the
// client pushes the folded manifest, so right after a fold the server reads
// as the mirror minus that row. Anything else, such as new tips, another
// order, or another base, is a server change this clone has not seen.
//
// A mirror row whose review the server closed but this clone did not (an
// abandon from the web) also reads as current. That is safe for the callers:
// a push that still lists the closed review is refused by the server, which
// points at gs sync.
func MirrorCurrent(mirror *manifest.Manifest, bm *reviewclient.BranchManifest) bool {
	current, _ := mirrorCurrent(mirror, bm)
	return current
}

// MirrorCurrentExceptClosed is MirrorCurrent restricted to the case where the
// server closed at least one of the mirror's reviews: the one difference
// between the two that this clone's own fold explains. The push gate uses it
// so that any other difference still reads as another client's push.
func MirrorCurrentExceptClosed(mirror *manifest.Manifest, bm *reviewclient.BranchManifest) bool {
	current, closed := mirrorCurrent(mirror, bm)
	return current && closed > 0
}

// mirrorCurrent is MirrorCurrent plus the number of mirror rows whose review
// the server closed.
func mirrorCurrent(mirror *manifest.Manifest, bm *reviewclient.BranchManifest) (bool, int) {
	if mirror == nil || bm == nil || bm.Manifest == nil {
		return false, 0
	}
	server := bm.Manifest
	if server.Base != mirror.Base || !slices.Equal(server.Fixes, mirror.Fixes) {
		return false, 0
	}
	closed := map[string]bool{}
	for _, r := range bm.Reviews {
		if r.Status != "" && r.Status != "open" {
			closed[r.ReviewID] = true
		}
	}
	var want []manifest.ManifestRow
	for _, r := range mirror.Reviews {
		if !closed[r.ReviewID] {
			want = append(want, r)
		}
	}
	return slices.Equal(want, server.Reviews), len(mirror.Reviews) - len(want)
}
