package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// A rewrite's part on GitHub (docs/design/2026-12-26-rewrite-landed-history.md,
// "GitHub"). GitStack stops serving the old history first. GitHub then gets
// the new one by force, each ref leased on the tip just read there, and only
// where that tip is a commit the rewrite replaced: a commit GitStack never
// had is somebody's work, and is left for a person.
//
// Until that is done nothing is fetched from GitHub, and nothing lands.

const (
	// rewritePushInline is how long ApplyRewrite waits for GitHub before it
	// leaves the rest to the job, and rewritePushWait how long the job does.
	rewritePushInline = 15 * time.Second
	rewritePushWait   = 2 * time.Minute
	// rewritePushBackoff is the longest the job waits after a refusal.
	rewritePushBackoff = 15 * time.Minute
)

// githubPlan is what a rewrite does to the GitHub mirror.
type githubPlan struct {
	moves []gitserver.MirrorMove
	// ahead are the repo's branches that GitHub has at a commit GitStack
	// does not, and unknown the other refs there at an object it does not.
	ahead, unknown []string
}

// planGitHub compares GitHub's refs with now, the repo's after the rewrite.
// replaced gives the new commit of each one the rewrite replaced, was the
// refs before it, and has the objects GitStack knows.
func planGitHub(github, now, was, replaced map[string]string, has map[string]bool) githubPlan {
	var out githubPlan
	for _, ref := range slices.Sorted(maps.Keys(github)) {
		at, want := github[ref], now[ref]
		branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
		if at == want || isBranch && (gitserver.IsPRBranch(branch) || strings.HasPrefix(branch, gitserver.CIBranchPrefix)) {
			continue
		}
		to := replaced[at]
		if to == "" && want != "" && at == was[ref] {
			to = want // an annotated tag's object is in no commit map
		}
		switch {
		case to == "" && has[at]:
			continue // the old content is not there; the mirror sees to the rest
		case to == "" && isBranch && want != "":
			out.ahead = append(out.ahead, branch)
			continue
		case to == "" && isBranch:
			out.unknown = append(out.unknown, branch)
			continue
		case to == "":
			out.unknown = append(out.unknown, "tag "+strings.TrimPrefix(ref, "refs/tags/"))
			continue
		case want != "":
			to = want
		}
		mv := gitserver.MirrorMove{New: to, Lease: at}
		if isBranch {
			mv.Branch = branch
		} else {
			mv.Tag = strings.TrimPrefix(ref, "refs/tags/")
		}
		out.moves = append(out.moves, mv)
	}
	return out
}

// githubRefs lists the branches and tags GitHub has now.
func (s *Server) githubRefs(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	heads, err := s.MirrorHeads(ctx, repo)
	if err != nil {
		return nil, err
	}
	tags, err := s.MirrorTags(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(heads)+len(tags))
	for name, sha := range heads {
		out["refs/heads/"+name] = sha
	}
	for name, sha := range tags {
		out["refs/tags/"+name] = sha
	}
	return out, nil
}

// knownCommits returns which of the objects in github the repo at dir has.
func knownCommits(ctx context.Context, dir string, github map[string]string) (map[string]bool, error) {
	return mirrorgit.Known(ctx, dir, slices.Compact(slices.Sorted(maps.Values(github))))
}

// reportGitHub is the report's part on the GitHub mirror, nil for a repo
// with none. A GitHub that cannot be read does not stop the check: the
// report says so.
func (s *Server) reportGitHub(ctx context.Context, repo gitserver.RepoID, dir string, now, was map[string]string, commits map[string]store.NewCommit) (*gitserver.RewriteGitHub, error) {
	if s.opts.rewriter == nil {
		return nil, nil
	}
	name, _, err := s.opts.rewriter.MirrorRules(ctx, repo, nil)
	if err != nil || name == "" {
		return nil, err
	}
	out := &gitserver.RewriteGitHub{Repo: name}
	github, err := s.githubRefs(ctx, repo)
	if err != nil {
		log.WarnContext(ctx, "rewrite: GitHub could not be read for the report", "repo", repo.String(), "err", err)
		out.Error = "GitHub could not be reached"
		return out, nil
	}
	has, err := knownCommits(ctx, dir, github)
	if err != nil {
		return nil, err
	}
	replaced := make(map[string]string, len(commits))
	for old, to := range commits {
		replaced[old] = to.SHA
	}
	plan := planGitHub(github, now, was, replaced, has)
	out.Ahead, out.Unknown = plan.ahead, plan.unknown
	for _, mv := range plan.moves {
		if mv.Tag != "" {
			out.Tags = append(out.Tags, mv.Tag)
		} else {
			out.Branches = append(out.Branches, mv.Branch)
		}
	}
	if _, out.Rules, err = s.opts.rewriter.MirrorRules(ctx, repo, out.Branches); err != nil {
		log.WarnContext(ctx, "rewrite: GitHub's branch rules could not be read for the report", "repo", repo.String(), "err", err)
		out.Error = "GitHub's branch rules could not be read"
	}
	return out, s.reportPulls(ctx, repo, dir, replaced, out)
}

// reportPulls fills in the pull requests that keep replaced commits.
func (s *Server) reportPulls(ctx context.Context, repo gitserver.RepoID, dir string, replaced map[string]string, out *gitserver.RewriteGitHub) error {
	remote, err := s.remote(ctx, repo)
	var pulls map[int]string
	if err == nil {
		pulls, err = mirrorgit.RemotePulls(ctx, dir, remote)
	}
	if err != nil {
		log.WarnContext(ctx, "rewrite: GitHub's pull requests could not be read for the report", "repo", repo.String(), "err", err)
		out.Error = cmp.Or(out.Error, "GitHub's pull requests could not be read")
		return nil
	}
	has, err := mirrorgit.Known(ctx, dir, slices.Compact(slices.Sorted(maps.Values(pulls))))
	if err != nil {
		return err
	}
	for _, n := range slices.Sorted(maps.Keys(pulls)) {
		if replaced[pulls[n]] != "" {
			out.Pulls = append(out.Pulls, n)
		} else if !has[pulls[n]] {
			out.PullsUnknown++
		}
	}
	return nil
}

// pushRewritten gives GitHub the repo's current history wherever it still
// has a commit that rw replaced or, for one taken back, brought.
func (s *Server) pushRewritten(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, repo gitserver.RepoID, rw store.Rewrite, wait time.Duration) error {
	if s.opts.rewriter == nil {
		return errNoRewriter
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	name, _, err := s.opts.rewriter.MirrorRules(ctx, repo, nil)
	if err != nil {
		return err
	}
	if name == "" {
		return &stepEnd{code: gitserver.RewriteGitHubNone, done: true}
	}
	github, err := s.githubRefs(ctx, repo)
	if err != nil {
		return err
	}
	replaced, err := admin.RewrittenCommits(ctx, rec, slices.Compact(slices.Sorted(maps.Values(github))))
	if err != nil {
		return err
	}
	was := rw.Refs
	if rw.State == store.RewriteUndoing {
		full, err := admin.LoadRewrite(ctx, rec, rw.ID)
		if err != nil {
			return err
		}
		was = rw.NewRefs
		replaced = undoneCommits(full.Commits)
	}
	v, err := s.viewRepo(ctx, repo)
	if err != nil {
		return err
	}
	defer v.Close()
	now, _, err := refsAndHead(ctx, v.Dir())
	if err != nil {
		return err
	}
	has, err := knownCommits(ctx, v.Dir(), github)
	if err != nil {
		return err
	}
	plan := planGitHub(github, now, was, replaced, has)
	if len(plan.moves) > 0 {
		log.InfoContext(ctx, "rewrite: pushing the new history to GitHub", "repo", repo.String(), "rewrite", rw.ID, "refs", len(plan.moves))
		if err := s.opts.rewriter.PushMirror(ctx, repo, plan.moves); errors.Is(err, context.DeadlineExceeded) {
			return &stepEnd{code: gitserver.RewriteGitHubPushing, msg: "GitHub does not have every branch and tag yet; the pushes go on"}
		} else if err != nil {
			return err
		}
	}
	if len(plan.ahead) > 0 {
		b := plan.ahead[0]
		return &stepEnd{code: gitserver.RewriteGitHubAhead, branches: plan.ahead, msg: fmt.Sprintf(
			"GitHub has commits that GitStack does not on %s. Bring over what you need from them, then put GitStack's version there: gs repo resync-github --force %s",
			strings.Join(plan.ahead, ", "), b)}
	}
	return nil
}

// stepEnd is an end of a step that has a RewriteStep.Code: an error, or
// done.
type stepEnd struct {
	code, msg string
	branches  []string
	done      bool
}

func (e *stepEnd) Error() string { return e.msg }

// undoneCommits maps each new commit of a rewrite back to the old one.
func undoneCommits(commits map[string]store.NewCommit) map[string]string {
	back := make(map[string]string, len(commits))
	for _, old := range slices.Backward(slices.Sorted(maps.Keys(commits))) {
		back[commits[old].SHA] = old
	}
	return back
}

// githubStep is the open GitHub step of repo's rewrites, nil when GitHub
// has caught up with all of them.
func (s *Server) githubStep(ctx context.Context, repo gitserver.RepoID) (*gitserver.RewriteStep, error) {
	admin := store.Rewrites()
	if admin == nil {
		return nil, nil
	}
	p, err := s.path(repo)
	if err != nil {
		return nil, err
	}
	all, err := admin.Rewrites(ctx, store.Repo{ID: repo.ID, Bare: p})
	if err != nil {
		return nil, err
	}
	for _, raw := range all {
		if raw.State != store.RewriteSwitched && raw.State != store.RewriteUndoing {
			continue
		}
		rw, err := toRewrite(raw)
		if err != nil {
			return nil, err
		}
		if step := rw.Steps[gitserver.RewriteStepGitHub]; !step.Finished() {
			return &step, nil
		}
	}
	return nil, nil
}

// GitHubOpen implements gitserver.Rewrites.
func (s *Server) GitHubOpen(ctx context.Context, repo gitserver.RepoID) (bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.GitHubOpen")
	defer endSpan()
	step, err := s.githubStep(ctx, repo)
	return step != nil, err
}

// heldByGitHub is githubStep for the holds, whose callers have the repo's
// write, which a switch needs too. It asks nothing about a repo that is on
// the history it began with: one never rewritten, or taken back to it, whose
// mirror has nothing that must stay out.
func (s *Server) heldByGitHub(ctx context.Context, repo gitserver.RepoID) (*gitserver.RewriteStep, error) {
	if !repolock.Moved(repolock.Repo{ID: repo.ID}) {
		return nil, nil
	}
	return s.githubStep(ctx, repo)
}

// refuseGitHub refuses to take anything from GitHub while it still has a
// history the repo left: a fetch would only try to bring that back.
func (s *Server) refuseGitHub(ctx context.Context, repo gitserver.RepoID) error {
	step, err := s.heldByGitHub(ctx, repo)
	if err != nil || step == nil {
		return err
	}
	return &gitserver.Refusal{Code: gitserver.RewriteGitHubOpen, Message: githubOpenMsg(step) + "."}
}

func githubOpenMsg(step *gitserver.RewriteStep) string {
	msg := "The repo's history was rewritten, and GitHub does not have the new one yet"
	if step.Error != "" {
		msg += " (" + strings.TrimSuffix(strings.TrimPrefix(step.Error, "step github: "), ".") + ")"
	}
	return msg + ". Nothing is fetched from GitHub or landed until it does. GitStack keeps trying. Once the cause is fixed, a repo owner can run gs repo rewrite-history retry; removing the GitHub mirror in the repo's settings ends the wait too"
}

// githubStepDue reports whether the job tries the step again now: soon
// after a first refusal, and less often after many.
func githubStepDue(step gitserver.RewriteStep, now time.Time) bool {
	return now.Sub(step.TriedAt) >= min(time.Duration(step.Tries)*time.Minute, rewritePushBackoff)-rewriteStepsInterval/2
}

// landHeld refuses a land while GitHub lacks the repo's rewritten history.
func (st *Stacks) landHeld(ctx context.Context, req gitserver.LandRequest) *gitserver.StackError {
	step, err := st.srv.heldByGitHub(ctx, req.Repo)
	if err != nil {
		return internalErr("rewrite_check", err)
	}
	if step == nil {
		return nil
	}
	return stackErr(409, gitserver.RewriteGitHubOpen, githubOpenMsg(step)+". Nothing was landed.", nil)
}
