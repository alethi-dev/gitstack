package syncop

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// retargetedRepo builds the clone a clean `gs review rebase --stack --onto
// release/1.x` leaves behind: main moved past the release cut with a
// main-only commit before branch feat was made, so feat holds that commit
// under its two reviews. The server replayed the reviews onto
// origin/release/1.x (target); the local branch still has the old commits.
func retargetedRepo(t *testing.T) (wd, mainOnly, target string, bm *reviewclient.BranchManifest) {
	t.Helper()
	commit := func(name, body, msg string) string {
		writeF(t, wd, name, body)
		gittest.Git(t, wd, "add", name)
		gittest.Git(t, wd, "commit", "-q", "-m", msg)
		return gittest.Git(t, wd, "rev-parse", "HEAD")
	}
	wd, _ = initRealRepo(t, "main")
	gittest.Git(t, wd, "checkout", "-q", "-b", "release/1.x")
	commit("rel.txt", "rel\n", "release-only fix")
	gittest.Git(t, wd, "update-ref", "refs/remotes/origin/release/1.x", "HEAD")
	gittest.Git(t, wd, "checkout", "-q", "main")
	mainOnly = commit("MAIN_ONLY.md", "main\n", "main-only")
	gittest.Git(t, wd, "update-ref", "refs/remotes/origin/main", "HEAD")
	gittest.Git(t, wd, "checkout", "-q", "-b", "feat")
	one := commit("one.txt", "one\n", "rt: one")
	two := commit("two.txt", "two\n", "rt: two")

	gittest.Git(t, wd, "checkout", "-q", "--detach", "origin/release/1.x")
	gittest.Git(t, wd, "cherry-pick", one, two)
	target = gittest.Git(t, wd, "rev-parse", "HEAD")
	targetOne := gittest.Git(t, wd, "rev-parse", "HEAD~1")
	gittest.Git(t, wd, "checkout", "-q", "feat")

	if err := manifest.Save(wd, &manifest.Manifest{
		Branch: "feat", BranchTip: two,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: one}, {ReviewID: "R2", TipSHA: two}},
	}); err != nil {
		t.Fatal(err)
	}
	bm = &reviewclient.BranchManifest{
		Manifest: &manifest.Manifest{
			Branch: "feat", Base: "release/1.x", BranchTip: target,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: targetOne}, {ReviewID: "R2", TipSHA: target}},
		},
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 2}}},
			{ReviewID: "R2", Patchsets: []reviewclient.Patchset{{Num: 2}}},
		},
	}
	return wd, mainOnly, target, bm
}

// Commits on origin/main are on the server already: a reset that drops them
// along with pre-rebase copies of the stack's own commits loses nothing.
func TestOrphanRisk_RetargetIgnoresTrunkCommits(t *testing.T) {
	ctx := context.Background()
	wd, mainOnly, target, _ := retargetedRepo(t)
	if lines, err := orphanRisk(ctx, wd, "feat", target, []string{"refs/remotes/origin/main"}); err != nil || lines != nil {
		t.Fatalf("orphanRisk with origin/main = %v, %v; want nothing at risk", lines, err)
	}
	lines, err := orphanRisk(ctx, wd, "feat", target, nil)
	if err != nil || len(lines) == 0 || !strings.HasPrefix(lines[0], mainOnly[:7]) {
		t.Fatalf("orphanRisk without fork refs = %v, %v; want main's commit counted (the bug this fixes)", lines, err)
	}
}

func TestSync_ReconcileAfterRetargetAdoptsServerTips(t *testing.T) {
	wd, mainOnly, target, bm := retargetedRepo(t)
	out, err := reconcile(context.Background(), wd, "feat", mustLoadLocal(t, wd), bm, nil)
	if err != nil {
		t.Fatalf("reconcile after a clean retarget: %v", err)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feat"); got != target {
		t.Fatalf("feat = %s; want the server tip %s\n%s", got, target, out)
	}
	if isAncestorOf(wd, mainOnly, "refs/heads/feat") {
		t.Fatal("feat still carries main's commit")
	}
}

// An unrecorded local commit on top of a retargeted stack still refuses, and
// the refusal names only the stack's own commits, not main's.
func TestSync_ReconcileAfterRetargetRefusesUnrecordedCommit(t *testing.T) {
	wd, mainOnly, _, bm := retargetedRepo(t)
	writeF(t, wd, "three.txt", "three\n")
	gittest.Git(t, wd, "add", "three.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "uncovered local work")
	extra := gittest.Git(t, wd, "rev-parse", "HEAD")

	recorded := func(context.Context) ([]reviewclient.ReviewSummary, error) {
		var shas []string
		for _, r := range mustLoadLocal(t, wd).Reviews {
			shas = append(shas, r.TipSHA)
		}
		return []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{CommitSHAs: shas}}}}, nil
	}
	_, err := reconcile(context.Background(), wd, "feat", mustLoadLocal(t, wd), bm, recorded)
	if err == nil || !strings.Contains(err.Error(), "refusing to reset") || !strings.Contains(err.Error(), extra[:7]) {
		t.Fatalf("want the orphan refusal naming %s; got %v", extra[:7], err)
	}
	if strings.Contains(err.Error(), mainOnly[:7]) {
		t.Errorf("refusal names main's commit, which is on origin/main:\n%v", err)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feat"); got != extra {
		t.Fatalf("feat moved on refusal: %s -> %s", extra, got)
	}
}
