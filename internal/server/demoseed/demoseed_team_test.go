package demoseed_test

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestSeedTeamAndHistory pins what the tours and the demo dashboard lean
// on beyond the add-auth stack: every demo repo, acme-pay's landed history
// on main, the open stacks with their descriptions and requested
// reviewers, the writers whose LGTMs count, the checks on the add-auth
// tips, and the issues.
func TestSeedTeamAndHistory(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()
	us := users.NewPostgresStore(sqlDB)
	rs := registry.NewPostgresStore(sqlDB)
	if err := demoseed.Seed(ctx, gitDeps(repoRoot, demoseed.Deps{Users: us, Repos: rs, DB: sqlDB})); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	for _, name := range []string{"acme-pay", "acme-web", "acme-infra"} {
		if _, ok := rs.Get(ctx, demoseed.Namespace, name); !ok {
			t.Errorf("repo demo/%s not seeded", name)
		}
	}
	if u, ok := us.ByULID(ctx, demoseed.ReviewerULID); !ok || u.Handle != demoseed.ReviewerHandle {
		t.Errorf("reviewer = %+v, %v; want handle %s", u, ok, demoseed.ReviewerHandle)
	}

	rec, _ := rs.Get(ctx, demoseed.Namespace, demoseed.Name)
	if !slices.Contains(rec.WriteCollabs, demoseed.ReviewerULID) {
		t.Errorf("acme-pay writers %v lack the reviewer", rec.WriteCollabs)
	}

	bare := demoBare(t, rs)
	all, err := storetest.ListReviews(ctx, bare, store.Filter{Repo: demoseed.Namespace + "/" + demoseed.Name})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*store.Review{}
	for _, r := range all {
		byID[r.ReviewID] = r
	}

	// R1-R21 landed, their commits on main, main's tip the last of them.
	mainTip, err := refs.ReadTip(ctx, bare, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 21; n++ {
		id := fmt.Sprintf("R%d", n)
		r := byID[id]
		if r == nil || r.Status != store.StatusLanded || r.LandedCommitSHA == "" || r.LandID == "" {
			t.Fatalf("%s = %+v; want landed with a commit and a land id", id, r)
		}
		if err := exec.Command("git", "--git-dir", bare, "merge-base", "--is-ancestor", r.LandedCommitSHA, mainTip).Run(); err != nil {
			t.Errorf("%s's landed commit %s is not on main", id, r.LandedCommitSHA)
		}
	}
	if byID["R21"].LandedCommitSHA != mainTip {
		t.Errorf("main tip = %s; want R21's landed commit %s", mainTip, byID["R21"].LandedCommitSHA)
	}

	// The tours' stack sits at R22-R24, then the other open stacks.
	for id, branch := range map[string]string{"R22": "add-auth", "R24": "add-auth", "R25": "webhook-retries", "R27": "refund-api", "R29": "ledger-rounding"} {
		if r := byID[id]; r == nil || r.Status != store.StatusOpen || r.BranchName != branch {
			t.Errorf("%s = %+v; want open on %s", id, r, branch)
		}
	}
	if !slices.Contains(byID["R27"].ReviewerULIDs, demoseed.AuthorULID) {
		t.Errorf("R27 reviewers %v lack the demo user", byID["R27"].ReviewerULIDs)
	}
	desc, _, err := storetest.LoadBranchDescription(ctx, bare, "add-auth")
	if err != nil || desc == nil || !strings.HasPrefix(desc.Description, "Log in with a username and password") {
		t.Errorf("add-auth description = %+v, %v", desc, err)
	}

	gh := githubinbound.NewPostgresStore(sqlDB)
	tips := []string{byID["R23"].Patchsets[0].TipSHA, byID["R24"].Patchsets[0].TipSHA}
	ghChecks, err := gh.ChecksForCommits(ctx, demoseed.Namespace, demoseed.Name, tips)
	if err != nil {
		t.Fatal(err)
	}
	if got := checks.RollUp(githubinbound.Neutral(ghChecks[tips[0]])); got != checks.StateSuccess {
		t.Errorf("R23 checks roll up to %v; want success", got)
	}
	if got := checks.RollUp(githubinbound.Neutral(ghChecks[tips[1]])); got != checks.StatePending {
		t.Errorf("R24 checks roll up to %v; want pending", got)
	}
	if n, err := gh.CountIssues(ctx, demoseed.Namespace, demoseed.Name, githubinbound.IssueQuery{}); err != nil || n.Open != 6 {
		t.Errorf("open issues = %d, %v; want 6", n.Open, err)
	}
}
