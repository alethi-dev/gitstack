package push

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Commits above the top review that no review covers ("uncovered") push as
// a plain branch update while the manifest is unchanged. A changed manifest
// must describe the branch tip, which the server checks, so gs push refuses
// it up front and says how to cover them, instead of sending a push the
// server refuses and latching "last push was rejected".
func TestPushRefusesChangedManifestUnderUncoveredCommits(t *testing.T) {
	ctx := context.Background()
	server := t.TempDir()
	git(t, server, "init", "-q", "--bare")
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "feature")
	git(t, dir, "remote", "add", "origin", server)
	c1 := commit(t, dir, "a.txt", "a\n")
	saveOneReviewManifest(t, dir, c1)
	if _, err := Push(ctx, Opts{Workdir: dir}); err != nil {
		t.Fatalf("initial push: %v", err)
	}

	// An uncovered commit with the manifest unchanged pushes as a branch.
	c2 := commit(t, dir, "b.txt", "b\n")
	if _, err := Push(ctx, Opts{Workdir: dir}); err != nil {
		t.Fatalf("push of an uncovered commit: %v", err)
	}
	if got := git(t, server, "rev-parse", "refs/heads/feature"); got != c2 {
		t.Fatalf("server branch = %s; want %s", got, c2)
	}
	serverManifest := git(t, server, "rev-parse", manifestRef("feature"))

	// Carve R2 at c2 while c3 and c4 sit above it uncovered.
	commit(t, dir, "c.txt", "c\n")
	commit(t, dir, "d.txt", "d\n")
	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: c2,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}},
	}
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
	_, err := Push(ctx, Opts{Workdir: dir})
	var rec *repostate.Recovery
	if !errors.As(err, &rec) {
		t.Fatalf("push = %v (%T); want a *repostate.Recovery", err, err)
	}
	if rec.Code != "uncovered_above_stack" || !strings.HasPrefix(rec.Next, "gs review create") ||
		!strings.Contains(rec.Msg, "2 commits above R2") {
		t.Errorf("recovery = %q / %q / next %q", rec.Code, rec.Msg, rec.Next)
	}
	if got := git(t, server, "rev-parse", "refs/heads/feature"); got != c2 {
		t.Errorf("server branch moved to %s; want %s", got, c2)
	}
	if got := git(t, server, "rev-parse", manifestRef("feature")); got != serverManifest {
		t.Errorf("server manifest moved to %s; want %s", got, serverManifest)
	}
	if pr, _ := manifest.LoadPushRejected(dir); pr != nil {
		t.Errorf("refusal latched last push rejected: %+v", pr)
	}
}
