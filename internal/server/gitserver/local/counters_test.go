package local

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// raise-counters raises the review counter past every review number the
// repo's pins and manifests name (here R7's pin and a manifest naming R9)
// and past the app's floor, never lowering it.
func TestRaiseCountersPastPinsAndManifests(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "raise"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "raise")
	repo := repotest.RepoID("acme", "raise")
	tips := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"a.txt": "a\n"}},
	)
	gittest.Git(t, bare, "update-ref", "refs/gitstack/reviews/R7/patchsets/1", tips[0])
	hash := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(`{"branch":"feat","reviews":[{"review_id":"R9","tip_sha":"` + tips[0] + `"}]}`)
	manifest, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(manifest)))
	storeOnCore(t, bare)

	s := New(root)
	rep, err := s.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairRaiseCounters, Floor: 4})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Counters.NextReview != 9 {
		t.Errorf("raise-counters = %+v; want the review counter at R9", rep.Counters)
	}
	if n, err := storetest.AllocateReviewID(ctx, bare); err != nil || n != 10 {
		t.Errorf("the next review = R%d, %v; want R10", n, err)
	}
	// A lower floor never lowers it.
	rep, err = s.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairRaiseCounters, Floor: 2})
	if err != nil || rep.Counters.NextReview != 10 {
		t.Errorf("a second raise = %+v, %v; want R10 kept", rep.Counters, err)
	}
	if st, err := store.RepoAdmins().State(ctx, store.Repo{ID: repo.ID, Bare: bare}); err != nil || st.NextReview != 10 {
		t.Errorf("state = %+v, %v", st, err)
	}
}
