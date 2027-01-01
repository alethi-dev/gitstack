package local

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// newMirroredLeak is a leakRepo with two tags and a GitHub mirror, which
// also has a branch GitStack has no more, on the secret.
func newMirroredLeak(t *testing.T) (*leakRepo, string) {
	t.Helper()
	w := newLeakRepo(t)
	wl, err := lockRepo(context.Background(), w.repo, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	bareGit(t, wl.Dir(), "-c", "user.name=A", "-c", "user.email=a@example.com", "tag", "-a", "-m", "one", "v1", w.commits[2])
	bareGit(t, wl.Dir(), "update-ref", "refs/tags/light", w.commits[3])
	if err := wl.End(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := coreDir(t, w.bare)
	gh := filepath.Join(t.TempDir(), "github.git")
	bareGit(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", gh)
	bareGit(t, dir, "push", "--quiet", gh, "refs/heads/main", "refs/heads/early", "refs/tags/v1", "refs/tags/light", w.commits[2]+":refs/heads/stale",
		// Two pull requests on the secret, one from before it, and one at a
		// commit GitStack never had.
		w.commits[2]+":refs/pull/7/head", w.commits[3]+":refs/pull/12/head", w.commits[3]+":refs/pull/12/merge", w.commits[0]+":refs/pull/3/head")
	theirs := bareGit(t, gh, "-c", "user.name=A", "-c", "user.email=a@example.com", "commit-tree", "-m", "theirs", "refs/heads/main^{tree}")
	bareGit(t, gh, "update-ref", "refs/pull/20/head", theirs)
	w.s = New(w.root, WithRewriter(w.app), WithCredentials(&fixedRemote{remote: gitserver.Remote{URL: gh, Enabled: true}}))
	w.app.github, w.app.push = "acme/leak", w.s.MirrorPush
	return w, gh
}

// onGitHub is every branch and tag there, an annotated tag as its commit.
func onGitHub(t *testing.T, gh string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for line := range strings.Lines(bareGit(t, gh, "for-each-ref", "--format=%(refname) %(objectname) %(*objectname)", "refs/heads", "refs/tags")) {
		f := strings.Fields(line)
		out[f[0]] = f[len(f)-1]
	}
	return out
}

func TestRewriteReachesGitHub(t *testing.T) {
	w, gh := newMirroredLeak(t)
	w.app.rules = map[string]string{"main": "branch protection blocks force pushes"}
	rw, commits := w.check()
	r := rw.Report.GitHub
	if r == nil || r.Repo != "acme/leak" || !slices.Equal(r.Branches, []string{"main", "stale"}) || !slices.Equal(r.Tags, []string{"light", "v1"}) ||
		!slices.Equal(r.Pulls, []int{7, 12}) || r.PullsUnknown != 1 || len(r.Ahead)+len(r.Unknown) != 0 || r.Error != "" || r.Rules["main"] == "" {
		t.Fatalf("the report on GitHub: %+v", r)
	}
	before := onGitHub(t, gh)
	if len(w.app.pushed) != 0 {
		t.Fatalf("the check pushed %v", w.app.pushed)
	}
	rw, err := w.apply(rw.ID)
	if err != nil || rw.State != gitserver.RewriteDone {
		t.Fatalf("%+v, %v", rw, err)
	}
	for ref, sha := range onGitHub(t, gh) {
		want := before[ref]
		if to := commits[want]; to != "" {
			want = to
		}
		if sha != want {
			t.Errorf("GitHub's %s is at %s, want %s", ref, sha, want)
		}
	}

	// Taken back, GitHub gets the old history again.
	if rw, err = w.s.UndoRewrite(context.Background(), w.repo, rw.ID, operator); err != nil || rw.State != gitserver.RewriteUndone {
		t.Fatalf("the undo: %+v, %v", rw, err)
	}
	for ref, sha := range onGitHub(t, gh) {
		if sha != before[ref] {
			t.Errorf("after the undo GitHub's %s is at %s, want %s", ref, sha, before[ref])
		}
	}
}

// While GitHub refuses, nothing is fetched from it and nothing lands, the
// old files stay, and both ways out open the repo again.
func TestRewriteWaitsForGitHub(t *testing.T) {
	ctx := context.Background()
	for name, out := range map[string]func(w *leakRepo){
		"GitHub takes it":       func(w *leakRepo) { w.app.refuse = nil },
		"the mirror is removed": func(w *leakRepo) { w.app.github = "" },
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := newMirroredLeak(t)
			w.app.refuse = errors.New("GH006: Protected branch update failed")
			rw, _ := w.check()
			rw, err := w.apply(rw.ID)
			if err != nil {
				t.Fatal(err)
			}
			step := rw.Steps[gitserver.RewriteStepGitHub]
			if rw.State != gitserver.RewriteSwitched || step.Finished() || !strings.Contains(step.Error, "GH006") {
				t.Fatalf("after a refusal: %+v", rw)
			}
			if _, tried := rw.Steps[gitserver.RewriteStepFiles]; tried {
				t.Error("the old files were let go before GitHub had the new history")
			}
			pull := gitserver.PullBranchesRequest{Repo: w.repo, DefaultBranch: "main"}
			_, perr := w.s.Pull(ctx, pull)
			_, terr := w.s.PullTags(ctx, gitserver.PullTagsRequest{Repo: w.repo})
			_, rerr := w.s.PruneMerged(ctx, gitserver.PruneRequest{Repo: w.repo, BaseBranch: "main"})
			for what, err := range map[string]error{"pull": perr, "tag pull": terr, "prune": rerr} {
				var r *gitserver.Refusal
				if !errors.As(err, &r) || r.Code != gitserver.RewriteGitHubOpen || !strings.Contains(r.Message, "GH006") {
					t.Errorf("a %s: %v", what, err)
				}
			}
			land := func() error {
				_, err := NewStacks(w.root, StacksConfig{}, &fakeCallbacks{}).Land(ctx, gitserver.LandRequest{Repo: w.repo, Branch: "early", TargetReviewID: "R1", DefaultBranch: "main", LanderULID: owner})
				return err
			}
			var held *gitserver.StackError
			if err := land(); !errors.As(err, &held) || held.Code != gitserver.RewriteGitHubOpen || !strings.Contains(held.Message, "Nothing was landed") {
				t.Errorf("a land: %v", err)
			}

			// The job leaves a refused push alone for a while; a person
			// need not wait.
			pushed := len(w.app.pushed)
			w.s.RewriteJob().Run(ctx)
			if len(w.app.pushed) != pushed {
				t.Error("the job asked GitHub again at once")
			}
			out(w)
			if rw, err = w.s.ResumeRewrite(ctx, gitserver.ResumeRewriteRequest{Repo: w.repo, ID: rw.ID}); err != nil || rw.State != gitserver.RewriteDone {
				t.Fatalf("resumed: %+v, %v", rw, err)
			}
			if none := rw.Steps[gitserver.RewriteStepGitHub].Code == gitserver.RewriteGitHubNone; none != (w.app.github == "") {
				t.Errorf("the step's end: %+v", rw.Steps[gitserver.RewriteStepGitHub])
			}
			if open, err := w.s.GitHubOpen(ctx, w.repo); open || err != nil {
				t.Errorf("still open: %v", err)
			}
			if _, err := w.s.Pull(ctx, pull); err != nil && w.app.github != "" {
				t.Errorf("a pull after: %v", err)
			}
			if err := land(); err != nil {
				t.Errorf("a land after: %v", err)
			}
		})
	}
}

// A commit made on GitHub is never overwritten, and does not keep the rest
// from getting there.
func TestRewriteKeepsWorkOnGitHub(t *testing.T) {
	w, gh := newMirroredLeak(t)
	rw, commits := w.check()
	made := bareGit(t, gh, "-c", "user.name=B", "-c", "user.email=b@example.com", "commit-tree", "-p", w.commits[4], "-m", "on GitHub", w.commits[4]+"^{tree}")
	bareGit(t, gh, "update-ref", "refs/heads/main", made)
	bareGit(t, gh, "update-ref", "refs/heads/theirs", made)
	rw, err := w.apply(rw.ID)
	if err != nil {
		t.Fatal(err)
	}
	if step := rw.Steps[gitserver.RewriteStepGitHub]; step.Finished() || !strings.Contains(step.Error, "resync-github --force main") || strings.Contains(step.Error, "theirs") ||
		step.Code != gitserver.RewriteGitHubAhead || !slices.Equal(step.Branches, []string{"main"}) {
		t.Fatalf("the step: %+v", step)
	}
	got := onGitHub(t, gh)
	if got["refs/heads/main"] != made || got["refs/heads/theirs"] != made || got["refs/heads/stale"] != commits[w.commits[2]] {
		t.Fatalf("GitHub: %v", got)
	}
	// What gs repo resync-github --force main pushes.
	if outs, err := w.s.MirrorPush(context.Background(), w.repo, []gitserver.MirrorMove{{Branch: "main", New: commits[w.commits[4]], Lease: made}}); err != nil || !outs[0].OK {
		t.Fatalf("%+v, %v", outs, err)
	}
	if rw, err = w.s.ResumeRewrite(context.Background(), gitserver.ResumeRewriteRequest{Repo: w.repo, ID: rw.ID}); err != nil || rw.State != gitserver.RewriteDone {
		t.Fatalf("resumed: %+v, %v", rw, err)
	}
}

// In the background the repo has moved by the return, a step that failed
// reads as not tried while it runs again, and the push is waited for.
func TestRewriteInTheBackground(t *testing.T) {
	ctx := context.Background()
	w, _ := newMirroredLeak(t)
	rw, _ := w.check()
	push, answer := w.app.push, make(chan error)
	w.app.push = func(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error) {
		if err := <-answer; err != nil {
			return nil, err
		}
		return push(ctx, repo, moves)
	}
	rw, err := w.s.ApplyRewrite(ctx, gitserver.ApplyRewriteRequest{Repo: w.repo, ID: rw.ID, ActorULID: owner, Background: true})
	if err != nil || rw.State != gitserver.RewriteSwitched || rw.Steps[gitserver.RewriteStepGitHub].Tries != 0 {
		t.Fatalf("on the return: %+v, %v", rw, err)
	}
	github := func() gitserver.RewriteStep {
		t.Helper()
		now, err := w.s.GetRewrite(ctx, w.repo, rw.ID)
		if err != nil {
			t.Fatal(err)
		}
		return now.Steps[gitserver.RewriteStepGitHub]
	}
	answer <- context.DeadlineExceeded
	rewriteWork.waitIdle()
	if step := github(); step.Code != gitserver.RewriteGitHubPushing || step.Finished() {
		t.Errorf("still pushing: %+v", step)
	}
	if rw, err = w.s.ResumeRewrite(ctx, gitserver.ResumeRewriteRequest{Repo: w.repo, ID: rw.ID, Background: true}); err != nil {
		t.Fatal(err)
	}
	if step := github(); step.Error != "" || step.Code != "" || step.Tries != 1 {
		t.Errorf("while it runs again: %+v", step)
	}
	answer <- nil
	rewriteWork.waitIdle()
	if step := github(); !step.Finished() {
		t.Errorf("after the push: %+v", step)
	}
}

// A second rewrite is taken while GitHub refuses the first, and GitHub goes
// straight to the newest history.
func TestSecondRewriteTakesOverThePush(t *testing.T) {
	ctx := context.Background()
	w, gh := newMirroredLeak(t)
	w.app.refuse = errors.New("GH006")
	first, one := w.check()
	if _, err := w.apply(first.ID); err != nil {
		t.Fatal(err)
	}
	w.edit = func(s string) string { return strings.ReplaceAll(s, "none\n", "n0ne\n") }
	second, two := w.check()
	if _, err := w.apply(second.ID); err != nil {
		t.Fatal(err)
	}
	w.app.refuse = nil
	for _, id := range []string{first.ID, second.ID} {
		if rw, err := w.s.ResumeRewrite(ctx, gitserver.ResumeRewriteRequest{Repo: w.repo, ID: id}); err != nil || rw.State != gitserver.RewriteDone {
			t.Fatalf("%+v, %v", rw, err)
		}
	}
	got := onGitHub(t, gh)
	for ref, was := range map[string]string{"refs/heads/main": w.commits[4], "refs/tags/light": w.commits[3], "refs/heads/stale": w.commits[2], "refs/tags/v1": w.commits[2]} {
		if want := two[one[was]]; got[ref] != want {
			t.Errorf("GitHub's %s is at %s, want %s", ref, got[ref], want)
		}
	}
}

func TestPlanGitHub(t *testing.T) {
	plan := planGitHub(map[string]string{
		"refs/heads/main": "old", "refs/heads/same": "new2", "refs/heads/behind": "base", "refs/heads/gone": "old",
		"refs/heads/ahead": "x", "refs/heads/theirs": "y", "refs/heads/gh-pr/4": "old", "refs/heads/gitstack/ci/1": "old",
		"refs/tags/v1": "tag", "refs/tags/v2": "their-tag", "refs/tags/v3": "old",
	}, map[string]string{
		"refs/heads/main": "new", "refs/heads/same": "new2", "refs/heads/behind": "new", "refs/heads/ahead": "new", "refs/tags/v1": "tag2", "refs/tags/v2": "tag3",
	}, map[string]string{"refs/tags/v1": "tag", "refs/tags/v2": "ours"}, map[string]string{"old": "new-old"}, map[string]bool{"base": true})
	want := []gitserver.MirrorMove{
		{Branch: "gone", New: "new-old", Lease: "old"}, {Branch: "main", New: "new", Lease: "old"},
		{Tag: "v1", New: "tag2", Lease: "tag"}, {Tag: "v3", New: "new-old", Lease: "old"},
	}
	if !slices.Equal(plan.moves, want) || !slices.Equal(plan.ahead, []string{"ahead"}) || !slices.Equal(plan.unknown, []string{"theirs", "tag v2"}) {
		t.Errorf("%+v", plan)
	}
}
