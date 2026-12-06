package httpapi

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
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

	star, err := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte("def review(r):\n    return []\n")}, rec)
	if err != nil || !star.HasScript() {
		t.Fatalf("script file: %v", err)
	}
	got := scriptChecksPolicies(star, revs, result)
	for i, want := range [][]string{{"build", "lint"}, {"build"}, {"build", "e2e"}} {
		if !got[i].Enabled || !slices.Equal(got[i].Required, want) {
			t.Errorf("%s: %+v; want enabled, %v", revs[i].ReviewID, got[i], want)
		}
	}

	toml, err := reviewpolicy.FileFromConfig(map[string][]byte{reviewpolicy.PolicyPath: []byte("[checks]\nenabled = true\nrequired = [\"ci\"]\n")}, rec)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range scriptChecksPolicies(toml, revs, result) {
		if !slices.Equal(p.Required, []string{"ci"}) {
			t.Errorf("%s under policy.toml: %+v; want [checks]", revs[i].ReviewID, p)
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
// recent lands were held to; under policy.toml both read [checks].
func TestPolicyStarLandedChecksSurfaces(t *testing.T) {
	ctx := context.Background()
	rec := &registry.Repo{ID: "01REPO", Namespace: "acme", Name: "site", DefaultBranch: "main"}
	lands := fakeLands{landed: []store.Review{
		{ReviewID: "R1", Status: store.StatusLanded, LandedCommitSHA: "c1", LandedChecks: []string{"build"}},
		{ReviewID: "R2", Status: store.StatusLanded, LandedCommitSHA: "c2", LandedChecks: []string{"buildkite:ci", "e2e"}},
	}}
	script := gitserver.ConfigFiles{policyscript.Path: []byte("def review(r):\n    return [check(\"build\")]\n")}
	toml := gitserver.ConfigFiles{reviewpolicy.PolicyPath: []byte("[checks]\nenabled = true\nrequired = [\"ci\"]\n")}

	s := &Server{settings: fakeConfig{files: script}, reviews: lands}
	for sha, want := range map[string][]string{"c1": {"build"}, "c2": {"buildkite:ci", "e2e"}, "c9": nil} {
		p, err := s.commitChecksPolicy(ctx, rec, sha)
		if err != nil || p.Enabled != (want != nil) || !slices.Equal(p.Required, want) {
			t.Errorf("commit %s under a script: %+v %v; want %v", sha, p, err, want)
		}
	}
	m, err := s.GitHubMirrorRemoval(ctx, rec)
	if err != nil || !slices.Equal(m.GitHubOnlyChecks, []string{"build", "e2e"}) {
		t.Errorf("mirror removal under a script: %+v %v; want build and e2e (buildkite:ci is Buildkite's)", m, err)
	}

	s.settings = fakeConfig{files: toml}
	if p, err := s.commitChecksPolicy(ctx, rec, "c2"); err != nil || !slices.Equal(p.Required, []string{"ci"}) {
		t.Errorf("commit under policy.toml: %+v %v; want [checks]", p, err)
	}
	if m, err := s.GitHubMirrorRemoval(ctx, rec); err != nil || !slices.Equal(m.GitHubOnlyChecks, []string{"ci"}) {
		t.Errorf("mirror removal under policy.toml: %+v %v; want ci", m, err)
	}
}
