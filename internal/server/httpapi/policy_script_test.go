package httpapi

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestScriptChecksPolicies: under a policy.star an open review is shown
// with the union of check(...) over it and the open reviews below it, and
// a landed one with the checks its land was held to (LandedChecks); under
// policy.toml every review has the policy's [checks].
func TestScriptChecksPolicies(t *testing.T) {
	rec := &registry.Repo{Namespace: "acme", Name: "site", DefaultBranch: "main"}
	revs := []*store.Review{
		{ReviewID: "R1", BranchName: "feat", PositionInStack: 1, Status: store.StatusLanded, LandedChecks: []string{"build", "lint"}},
		{ReviewID: "R2", BranchName: "feat", PositionInStack: 2, Status: store.StatusOpen},
		{ReviewID: "R3", BranchName: "feat", PositionInStack: 3, Status: store.StatusOpen},
	}
	own := map[string][]string{"R1": {"never-run"}, "R2": {"build"}, "R3": {"e2e"}}
	result := func(rev *store.Review) (policyscript.Result, error) {
		names, ok := own[rev.ReviewID]
		if !ok {
			return policyscript.Result{}, errors.New("not run")
		}
		var res policyscript.Result
		for _, n := range names {
			res.Requirements = append(res.Requirements, policyscript.Requirement{Kind: policyscript.KindCheck, Name: n})
		}
		return res, nil
	}

	star := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte("def review(r):\n    return []\n")}, rec)
	if !star.HasScript() {
		t.Fatalf("script file: %+v", star)
	}
	got := scriptChecksPolicies(star, revs, result)
	for i, want := range [][]string{{"build", "lint"}, {"build"}, {"build", "e2e"}} {
		if !got[i].Enabled || !slices.Equal(got[i].Required, want) || !got[i].Requested() {
			t.Errorf("%s: %+v; want enabled, %v, on requested results", revs[i].ReviewID, got[i], want)
		}
	}
	if sp := got[0].Specs; len(sp) != 2 || !sp[0].Landed || !sp[1].Landed {
		t.Errorf("the landed review's specs = %+v; want each landed", sp)
	}

	toml := reviewpolicy.FileFromConfig(map[string][]byte{reviewpolicy.PolicyPath: []byte("[prune]\nkeep = [\"staging\"]\n")}, rec)
	for i, p := range scriptChecksPolicies(toml, revs, result) {
		if p.Enabled || len(p.Required) != 0 {
			t.Errorf("%s without a policy.star: %+v; want no required checks", revs[i].ReviewID, p)
		}
	}
}

// fakeConfig serves the landing policy files.
type fakeConfig struct {
	gitserver.Settings
	files gitserver.ConfigFiles
}

func (f fakeConfig) ReadConfig(context.Context, gitserver.RepoID, string, []string) (gitserver.ConfigFiles, error) {
	return f.files, nil
}

// fakeLands serves landed reviews: every one to ListReviews but an open
// filter, and the one whose landed commit a sha is to ReviewForCommit.
type fakeLands struct {
	gitserver.ReviewReads
	landed []store.Review
}

func (f fakeLands) ListReviews(_ context.Context, _ gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	if filter.Status == store.StatusOpen {
		return nil, nil
	}
	var out []gitserver.ReviewRecord
	for _, r := range f.landed {
		out = append(out, gitserver.ReviewRecord{Review: r})
	}
	return out, nil
}

func (f fakeLands) Review(_ context.Context, _ gitserver.RepoID, id string) (gitserver.ReviewRecord, error) {
	for _, r := range f.landed {
		if r.ReviewID == id {
			return gitserver.ReviewRecord{Review: r}, nil
		}
	}
	return gitserver.ReviewRecord{}, gitserver.ErrReviewNotFound
}

func (f fakeLands) ReviewForCommit(_ context.Context, _ gitserver.RepoID, sha string) (gitserver.CommitReview, error) {
	for _, r := range f.landed {
		if r.LandedCommitSHA == sha {
			return gitserver.CommitReview{SHA: sha, Record: gitserver.ReviewRecord{Review: r}, Exact: true}, nil
		}
	}
	return gitserver.CommitReview{}, gitserver.ErrReviewNotFound
}

// TestPolicyStarLandedChecksSurfaces: under a policy.star a commit's
// required checks are its land's (commitChecksPolicy, none for a commit no
// land brought in), and the mirror removal warns about the GitHub checks
// recent lands were held to; without a policy.star neither has any.
func TestPolicyStarLandedChecksSurfaces(t *testing.T) {
	ctx := context.Background()
	rec := &registry.Repo{ID: "01REPO", Namespace: "acme", Name: "site", DefaultBranch: "main"}
	lands := fakeLands{landed: []store.Review{
		{ReviewID: "R1", Status: store.StatusLanded, LandedCommitSHA: "c1", LandedChecks: []string{"build"}},
		{ReviewID: "R2", Status: store.StatusLanded, LandedCommitSHA: "c2", LandedChecks: []string{"buildkite:ci", "e2e"}},
	}}
	script := gitserver.ConfigFiles{policyscript.Path: []byte("def review(r):\n    return [check(\"build\")]\n")}
	toml := gitserver.ConfigFiles{reviewpolicy.PolicyPath: []byte("[prune]\nkeep = [\"staging\"]\n")}

	s := &Server{settings: fakeConfig{files: script}, reviews: lands}
	for sha, want := range map[string][]string{"c1": {"build"}, "c2": {"buildkite:ci", "e2e"}, "c9": nil} {
		p, err := s.commitChecksPolicy(ctx, rec, sha)
		if err != nil || p.Enabled != (want != nil) || !slices.Equal(p.Required, want) || len(p.Specs) != len(want) {
			t.Errorf("commit %s under a script: %+v %v; want %v", sha, p, err, want)
		}
		// Only requested results count (decision 8): each name is a
		// landed spec, so EvaluateFor never reads reported runs.
		for _, sp := range p.Specs {
			if !sp.Landed || !p.Requested() {
				t.Errorf("commit %s: spec %+v; want a landed spec", sha, sp)
			}
		}
	}
	m, err := s.GitHubMirrorRemoval(ctx, rec)
	if err != nil || !slices.Equal(m.GitHubOnlyChecks, []string{"build", "e2e"}) {
		t.Errorf("mirror removal under a script: %+v %v; want build and e2e (buildkite:ci is Buildkite's)", m, err)
	}

	// A GitHub that refuses a rewritten history holds every land, so nothing
	// blocks the removal, and what depends on the link is still named.
	s.settings = fakeConfig{files: gitserver.ConfigFiles{reviewpolicy.PolicyPath: []byte("[mirror]\ngithub_managed = [\"deploy\"]\n")}}
	if m, err := s.GitHubMirrorRemoval(ctx, rec); err != nil || !m.Blocked() {
		t.Errorf("a managed branch: %+v %v; want it blocked", m, err)
	}
	s.rewrites = &fakeRewrites{}
	if m, err := s.GitHubMirrorRemoval(ctx, rec); err != nil || m.Blocked() || !m.Rewritten || !slices.Equal(m.ManagedBranches, []string{"deploy"}) {
		t.Errorf("with a rewrite GitHub refuses: %+v %v; want it open", m, err)
	}
	s.rewrites = nil

	s.settings = fakeConfig{files: toml}
	if p, err := s.commitChecksPolicy(ctx, rec, "c2"); err != nil || p.Enabled || len(p.Required) != 0 {
		t.Errorf("commit without a policy.star: %+v %v; want no required checks", p, err)
	}
	if m, err := s.GitHubMirrorRemoval(ctx, rec); err != nil || len(m.GitHubOnlyChecks) != 0 {
		t.Errorf("mirror removal without a policy.star: %+v %v; want no checks", m, err)
	}
}

// TestCommitChecksPolicyCarriesTheLand: a squash or rebase land's own
// commit carries its land's checks from the reviewed commits the land was
// checked on (the land's top tip, then the review's own), a lower
// review's commit in a batch included; a fast-forward land's top commit is
// the checked tip and carries nothing, and a lower review's in a
// fast-forward batch carries the batch's top tip.
func TestCommitChecksPolicyCarriesTheLand(t *testing.T) {
	ctx := context.Background()
	rec := &registry.Repo{ID: "01REPO", Namespace: "acme", Name: "site", DefaultBranch: "main"}
	ps := func(tips ...string) []store.Patchset {
		var out []store.Patchset
		for i, tip := range tips {
			kind := store.PatchsetKindRebase
			if i == 0 {
				kind = store.PatchsetKindInitial
			}
			out = append(out, store.Patchset{Num: i + 1, Kind: kind, TipSHA: tip})
		}
		return out
	}
	landed := func(id, land string, pos int, commit string, tips ...string) store.Review {
		return store.Review{ReviewID: id, BranchName: "feat", Status: store.StatusLanded, LandID: land, PositionInStack: pos,
			LandedCommitSHA: commit, LandedChecks: []string{"build"}, Patchsets: ps(tips...)}
	}
	lands := fakeLands{landed: []store.Review{
		landed("R1", "L1", 1, "sq1", "t1"),
		landed("R2", "L1", 2, "sq2", "t2old", "t2"),
		landed("R3", "L2", 3, "t3", "t3"),
		landed("R4", "L3", 4, "t4", "t4"),
		landed("R5", "L3", 5, "t5", "t5"),
	}}
	script := gitserver.ConfigFiles{policyscript.Path: []byte("def review(r):\n    return [check(\"build\")]\n")}
	s := &Server{settings: fakeConfig{files: script}, reviews: lands}
	for _, tt := range []struct {
		sha, review   string
		carried, from []string
	}{
		{sha: "sq2", review: "R2", carried: []string{"t2", "t2old"}, from: []string{"R2", "R2"}},
		{sha: "sq1", review: "R1", carried: []string{"t2", "t1"}, from: []string{"R2", "R1"}},
		{sha: "t3", carried: nil},
		{sha: "t5", carried: nil},
		{sha: "t4", review: "R4", carried: []string{"t5"}, from: []string{"R5"}},
	} {
		p, err := s.commitChecksPolicy(ctx, rec, tt.sha)
		if err != nil || len(p.Specs) != 1 || !p.Specs[0].Landed || p.Specs[0].Review != tt.review ||
			!slices.Equal(p.Specs[0].Carried, tt.carried) || !slices.Equal(p.Specs[0].CarriedReviews, tt.from) {
			t.Errorf("commit %s: %+v %v; want build carried from %v of %v (%q)", tt.sha, p.Specs, err, tt.carried, tt.from, tt.review)
		}
	}

	// A landed review's page judges it on its own reviewed tip: a lower
	// review of a batch carries the batch's top tip, the top review of a
	// land carries nothing (or only its own earlier tips with the same
	// diff), and an open review's policy is left alone.
	f := reviewpolicy.FileFromConfig(script, rec)
	agg := func(id string, tips ...string) *aggregate.Aggregate {
		a := &aggregate.Aggregate{ReviewID: id, Status: store.StatusLanded}
		for _, tip := range tips {
			a.Patchsets = append(a.Patchsets, aggregate.Patchset{TipSHA: tip})
		}
		return a
	}
	for _, tt := range []struct {
		agg           *aggregate.Aggregate
		carried, from []string
	}{
		{agg: agg("R4", "t4"), carried: []string{"t5"}, from: []string{"R5"}},
		{agg: agg("R1", "t1"), carried: []string{"t2"}, from: []string{"R2"}},
		{agg: agg("R2", "t2old", "t2"), carried: []string{"t2old"}, from: []string{"R2"}},
		{agg: agg("R5", "t5")},
		{agg: agg("R3", "t3")},
	} {
		p, err := s.carryReviewLand(ctx, rec, tt.agg, f.LandedChecks([]string{"build"}))
		if err != nil || len(p.Specs) != 1 || !slices.Equal(p.Specs[0].Carried, tt.carried) || !slices.Equal(p.Specs[0].CarriedReviews, tt.from) {
			t.Errorf("review %s: %+v %v; want build carried from %v of %v", tt.agg.ReviewID, p.Specs, err, tt.carried, tt.from)
		}
	}
	if p, err := s.carryReviewLand(ctx, rec, agg("R1", "t1"), f.LandedChecks(nil)); err != nil || p.Requested() {
		t.Errorf("no landed checks: %+v %v; want nothing to carry", p, err)
	}
}

// TestLandScriptOfScriptError: a review whose policy.star fails refuses
// the land with policy_invalid, so its check() and signed() can't drop
// out of the gates, except a repo owner's land that changes policy.star
// (the fix), which is gated on the checks of the reviews whose script
// ran; a fix through a contributor's lane is refused too.
func TestLandScriptOfScriptError(t *testing.T) {
	rec := &registry.Repo{Namespace: "acme", Name: "site", DefaultBranch: "main"}
	f := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte("def review(r):\n    return []\n")}, rec)
	if !f.HasScript() {
		t.Fatalf("script file: %+v", f)
	}
	broken := func() (policyscript.Result, error) {
		return policyscript.Result{}, &policyscript.Error{Pos: "2:5", Msg: "boom"}
	}
	build := func() (policyscript.Result, error) {
		return policyscript.Result{Requirements: []policyscript.Requirement{{Kind: policyscript.KindCheck, Name: "build"}}}, nil
	}
	plan := func(branch string) gitserver.LandPlan {
		return gitserver.LandPlan{Reviews: []gitserver.LandingReview{
			{Review: store.Review{ReviewID: "R1", BranchName: branch}},
			{Review: store.Review{ReviewID: "R2", BranchName: branch}, PolicyChange: gitserver.PolicyChange{TouchesScript: true}},
		}}
	}
	for _, tt := range []struct {
		name   string
		owner  bool
		fix    bool
		branch string
		code   string
	}{
		{name: "a writer's land", fix: true, branch: "feat", code: reviewpolicy.CodePolicyInvalid},
		{name: "an owner's land that does not fix it", owner: true, branch: "feat", code: reviewpolicy.CodePolicyInvalid},
		{name: "an owner's land of the fix", owner: true, fix: true, branch: "feat"},
		{name: "an owner's land of a fix through a lane", owner: true, fix: true, branch: "@01CONTRIB/fix", code: reviewpolicy.CodePolicyInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ap := landApprovals{ScriptFix: tt.fix, Scripts: map[string]func() (policyscript.Result, error){"R1": broken, "R2": build}}
			ls, lerr := landScriptOf(f, ap, plan(tt.branch), tt.owner)
			switch {
			case tt.code != "" && (lerr == nil || lerr.Code != tt.code):
				t.Fatalf("landScriptOf = %+v, %+v; want %s", ls, lerr, tt.code)
			case tt.code == "" && lerr != nil:
				t.Fatalf("landScriptOf refused: %+v", lerr)
			case tt.code == "" && (!ls.Checks.Enabled || !slices.Equal(ls.Checks.Required, []string{"build"})):
				t.Fatalf("checks = %+v; want the union of the scripts that ran, build", ls.Checks)
			}
		})
	}
}
