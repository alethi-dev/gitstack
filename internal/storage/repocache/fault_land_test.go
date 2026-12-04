package repocache

import (
	"bytes"
	"context"
	"fmt"
	"testing"
)

// A land, as the fault scenarios run it. Under the lease a land runs the
// existing code in gitserver/local against the cache (design: "A land,
// and other stack operations"), and with review data in Postgres its git
// side is a run of single-ref updates, each its own git process and so
// its own trip through the commit step: the restacked review's new
// patchset pin (CommitLandPushing pins before the base moves), the base
// branch's compare-and-swap (the linearization point), then the land's
// after-steps, the stack branch advanced onto the restacked review
// (advanceLandedBranch) and the manifest rewritten to match
// (syncManifestAfterServerMove). planLand builds that run for the land
// fixture's bottom review, squashed.

const (
	landPinR1       = "refs/gitstack/reviews/R1/patchsets/1"
	landPinR2       = "refs/gitstack/reviews/R2/patchsets/1"
	landPinR2Rebase = "refs/gitstack/reviews/R2/patchsets/2"
	landManifest    = "refs/gitstack/branches/topic/manifest"
)

// landFixture writes a two-review stack on topic over main: main at c0,
// R1 = c1 and R2 = c2 on topic, each review's patchset pin, and the
// manifest. It returns the commits and the manifest blob by name.
func (e *env) landFixture(t *testing.T, s *server, repo string) map[string]string {
	t.Helper()
	w := s.begin(t, repo)
	defer end(t, w)
	c0 := commitIn(t, w.Dir(), "", map[string]string{"base": "0"}, "base")
	c1 := commitIn(t, w.Dir(), c0, map[string]string{"r1": "1"}, "R1")
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"r2": "2"}, "R2")
	blob := plain(t, w.Dir(), "R1 "+c1+"\nR2 "+c2+"\n", "hash-object", "-w", "--stdin")
	s.must(t, w, fmt.Sprintf("start\ncreate refs/heads/main %s\ncreate refs/heads/topic %s\ncreate %s %s\ncreate %s %s\ncreate %s %s\ncommit\n",
		c0, c2, landPinR1, c1, landPinR2, c2, landManifest, blob), "update-ref", "--stdin")
	return map[string]string{"c0": c0, "c1": c1, "c2": c2, "manifest": blob}
}

// landPlan is one land as git commands, in order.
type landPlan struct {
	steps [][]string
	// made are the objects the land built: the squash, the restacked R2
	// and the new manifest.
	made map[string]string
	// after is every ref the land moves, as it is once all steps ran.
	after map[string]string
}

// planLand builds the land of R1 from the cache at dir: its objects, and
// the ref updates that publish them.
func planLand(ctx context.Context, dir string) (landPlan, error) {
	read := func(ref string) (string, error) { return git(ctx, dir, nil, "rev-parse", ref) }
	base, err := read("refs/heads/main")
	if err != nil {
		return landPlan{}, err
	}
	top, err := read("refs/heads/topic")
	if err != nil {
		return landPlan{}, err
	}
	r1, err := read(landPinR1)
	if err != nil {
		return landPlan{}, err
	}
	manifest, err := read(landManifest)
	if err != nil {
		return landPlan{}, err
	}
	commit := func(of, parent, msg string) (string, error) {
		tree, err := read(of + "^{tree}")
		if err != nil {
			return "", err
		}
		return gitEnv(ctx, dir, ident, nil, "commit-tree", tree, "-p", parent, "-m", msg)
	}
	squash, err := commit(r1, base, "R1 (squashed)")
	if err != nil {
		return landPlan{}, err
	}
	restacked, err := commit(top, squash, "R2")
	if err != nil {
		return landPlan{}, err
	}
	newManifest, err := git(ctx, dir, bytes.NewBufferString("R2 "+restacked+"\n"), "hash-object", "-w", "--stdin")
	if err != nil {
		return landPlan{}, err
	}
	return landPlan{
		steps: [][]string{
			{"update-ref", landPinR2Rebase, restacked, zeroOID},
			{"update-ref", "refs/heads/main", squash, base},
			{"update-ref", "refs/heads/topic", restacked, top},
			{"update-ref", landManifest, newManifest, manifest},
		},
		made: map[string]string{"squash": squash, "restacked": restacked, "manifest": newManifest},
		after: map[string]string{
			landPinR2Rebase: restacked, "refs/heads/main": squash,
			"refs/heads/topic": restacked, landManifest: newManifest,
		},
	}, nil
}
