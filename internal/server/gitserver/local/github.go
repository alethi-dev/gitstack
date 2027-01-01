package local

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The GitHub operations wrap the git half of githubapp's mirror, pull and
// prune code, taking the repo lock where the app took it before: pull,
// prune and the branch-delete follow run under it; a mirror push never
// did.

var _ gitserver.GitHub = (*Server)(nil)

// errNoMirror: the repo has no GitHub link to reach.
var errNoMirror = errors.New("repo has no GitHub mirror")

// MirrorPush implements gitserver.GitHub. The remote is minted once per
// call, before the first move.
func (s *Server) MirrorPush(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.MirrorPush", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]gitserver.MirrorOutcome, error) {
		out := make([]gitserver.MirrorOutcome, len(moves))
		remote, remoteErr := s.remote(ctx, repo)
		for i, mv := range moves {
			out[i] = gitserver.MirrorOutcome{Branch: mv.Branch, SHA: mv.New}
			err := remoteErr
			if err == nil {
				err = mirrorgit.PushMirrorMove(ctx, bare, remote, mv)
			}
			if err != nil {
				out[i].Error = err.Error()
				continue
			}
			out[i].OK = true
		}
		return out, nil
	})
}

// MirrorHeads implements gitserver.GitHub. A failure to reach the
// mirror's credentials is a *StepError "remote_url".
func (s *Server) MirrorHeads(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.MirrorHeads", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]string, error) {
		remote, err := s.remote(ctx, repo)
		if err != nil {
			return nil, &gitserver.StepError{Step: "remote_url", Err: err}
		}
		return mirrorgit.RemoteHeads(ctx, bare, remote)
	})
}

// MirrorTags implements gitserver.GitHub. A failure to reach the mirror's
// credentials is a *StepError "remote_url".
func (s *Server) MirrorTags(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.MirrorTags", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]string, error) {
		remote, err := s.remote(ctx, repo)
		if err != nil {
			return nil, &gitserver.StepError{Step: "remote_url", Err: err}
		}
		return mirrorgit.RemoteTags(ctx, bare, remote)
	})
}

// Pull implements gitserver.GitHub. A failure to reach the mirror's
// credentials is a *StepError "remote_url".
func (s *Server) Pull(ctx context.Context, req gitserver.PullBranchesRequest) (_ []gitserver.BranchAction, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Pull")
	defer endSpan()
	if out, ok, err := s.pullKeepsAll(ctx, req); err != nil || ok {
		return out, err
	}
	bare, err := s.path(req.Repo)
	if err != nil {
		return nil, err
	}
	// The fetch writes objects even for a dry run, and can even when the
	// pull fails, so the size is reported whatever the outcome.
	defer s.reportSize(ctx, req.Repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return nil, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	// Finish or discard a land a crash cut off before moving any branch, as a
	// land does: one cut off after its push to GitHub is finished here, not
	// mistaken for GitHub's own commits and pulled in with its reviews open.
	// Best effort: the pull itself does not depend on it.
	if err := landing.ReconcilePending(ctx, h, bare); err != nil {
		log.WarnContext(ctx, "github pull: pending land not reconciled", "repo", req.Repo.String(), "err", err)
	}
	if err := s.refuseGitHub(ctx, req.Repo); err != nil {
		return nil, err
	}
	remote, err := s.remote(ctx, req.Repo)
	if err != nil {
		return nil, &gitserver.StepError{Step: "remote_url", Err: err}
	}
	// Under the repo lock, so no review can open between the check and the
	// ref move.
	force := map[string]bool{}
	held := map[string]string{}
	for _, b := range req.Force {
		// A stack whose push is not recorded yet counts: the branch is
		// caught up before its open reviews are read, and one that cannot
		// be is kept rather than forced.
		if b != req.DefaultBranch {
			more, cerr := catchUpFirst(ctx, h, req.Repo, bare, req.DefaultBranch, b)
			owed = append(owed, more...)
			if cerr != nil {
				log.WarnContext(ctx, "github pull: branch not caught up; not forcing", "repo", req.Repo.String(), "branch", b, "err", cerr)
				held[b] = gitserver.PullKeptOpenReviews
				continue
			}
		}
		switch open, oerr := store.BranchHasOpenReviews(ctx, h, b); {
		case b == req.DefaultBranch:
			held[b] = gitserver.PullKeptDefault
		case oerr != nil:
			log.WarnContext(ctx, "github pull: open reviews unreadable; not forcing", "repo", req.Repo.String(), "branch", b, "err", oerr)
			held[b] = gitserver.PullKeptOpenReviews
		case open:
			held[b] = gitserver.PullKeptOpenReviews
		default:
			force[b] = true
		}
	}
	rep, err := mirrorgit.PullFromGitHub(ctx, bare, remote, pullOptions(req, force))
	if err != nil {
		return nil, err
	}
	return pullActions(ctx, req, rep, held), nil
}

// pullOptions is req's options for the git side, forcing force.
func pullOptions(req gitserver.PullBranchesRequest, force map[string]bool) mirrorgit.PullOptions {
	opts := mirrorgit.PullOptions{
		Branches: req.Branches,
		Force:    force,
		DryRun:   req.DryRun,
	}
	if req.DefaultBranch != "" && !req.AcceptOwnerFiles {
		opts.HoldBranch, opts.HoldPaths = req.DefaultBranch, reviewpolicy.OwnerControlledPaths
	}
	return opts
}

// pullActions is rep as Pull reports it. held names the branches that were
// not forced though req asked, with the reason.
func pullActions(ctx context.Context, req gitserver.PullBranchesRequest, rep mirrorgit.PullReport, held map[string]string) []gitserver.BranchAction {
	out := make([]gitserver.BranchAction, len(rep.Actions))
	for i, a := range rep.Actions {
		action := a.Action
		if action == mirrorgit.PullHeld {
			log.WarnContext(ctx, "github pull: default branch held; GitHub's commits change owner-controlled files", "repo", req.Repo.String(), "branch", a.Branch, "github", a.GitHub)
			action = gitserver.PullHeldOwnerFiles
		}
		if reason, ok := held[a.Branch]; ok && (action == mirrorgit.PullDivergent || action == mirrorgit.PullLocalAhead) {
			log.InfoContext(ctx, "github pull: kept forge branch instead of forcing", "repo", req.Repo.String(), "branch", a.Branch, "reason", reason)
			action = reason
		}
		out[i] = gitserver.BranchAction{Branch: a.Branch, Local: a.Local, GitHub: a.GitHub, Action: action}
	}
	return out
}

// pullKeepsAll answers a pull of every branch that would move none of them,
// which is nearly every one the reconcile poll makes: it lists GitHub's
// tips and compares, with no fetch and without the repo's write lock, which
// a fetch holds against pushes and lands while it waits on GitHub. ok is
// false when the pull must run under the lock: a branch would move, GitHub
// has a commit the repo lacks, or a cut-off land is waiting to be finished.
//
// A pull that names its branches skips the look. It follows a push GitHub
// reported, so there is almost always something to fetch.
func (s *Server) pullKeepsAll(ctx context.Context, req gitserver.PullBranchesRequest) (_ []gitserver.BranchAction, ok bool, _ error) {
	if len(req.Branches) > 0 {
		return nil, false, nil
	}
	bare, err := s.path(req.Repo)
	if err != nil {
		return nil, false, err
	}
	if pending, err := hasPendingLand(ctx, req.Repo, bare); err != nil || pending {
		return nil, false, nil // the pull itself reports what it can't read
	}
	github, err := s.MirrorHeads(ctx, req.Repo)
	if err != nil {
		return nil, false, err
	}
	// Whether a branch may really be forced is decided under the lock, so
	// here each one asked for counts: any that would move takes the lock.
	force := map[string]bool{}
	for _, b := range req.Force {
		force[b] = true
	}
	var rep mirrorgit.PullReport
	err = s.readRepo(ctx, req.Repo, func(bare string) (err error) {
		rep, ok, err = mirrorgit.PullWouldKeep(ctx, bare, github, pullOptions(req, force))
		return err
	})
	if err != nil {
		log.DebugContext(ctx, "github pull: could not compare without the lock; pulling", "repo", req.Repo.String(), "err", err)
		return nil, false, nil
	}
	if !ok {
		return nil, false, nil
	}
	return pullActions(ctx, req, rep, nil), true, nil
}

// PullTags implements gitserver.GitHub. A failure to reach the mirror's
// credentials is a *StepError "remote_url". The created tags are written
// under the repo lock, like a pull's branches, and publish no event: a tag
// that came from GitHub has nothing to mirror back.
func (s *Server) PullTags(ctx context.Context, req gitserver.PullTagsRequest) (_ []gitserver.TagAction, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PullTags", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	if out, ok, err := s.tagsAsReported(ctx, req); err != nil || ok {
		return out, err
	}
	bare, err := s.path(req.Repo)
	if err != nil {
		return nil, err
	}
	// The fetch writes objects even for a dry run, and can even when the
	// pull fails, so the size is reported whatever the outcome.
	defer s.reportSize(ctx, req.Repo, bare)
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return nil, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	if err := s.refuseGitHub(ctx, req.Repo); err != nil {
		return nil, err
	}
	remote, err := s.remote(ctx, req.Repo)
	if err != nil {
		return nil, &gitserver.StepError{Step: "remote_url", Err: err}
	}
	acts, err := mirrorgit.PullTags(ctx, bare, remote, mirrorgit.TagPullOptions{Tags: req.Tags, DryRun: req.DryRun})
	if err != nil {
		return nil, err
	}
	out := make([]gitserver.TagAction, len(acts))
	for i, a := range acts {
		out[i] = gitserver.TagAction{Tag: a.Tag, Local: a.Local, GitHub: a.GitHub, Action: a.Action}
	}
	return out, nil
}

// tagsAsReported answers a pull of named tags the repo already has at the
// objects req.Reported names, reading the repo without its lock or the
// network. ok is false when any named tag is missing, unreported or
// elsewhere, and the pull must fetch.
func (s *Server) tagsAsReported(ctx context.Context, req gitserver.PullTagsRequest) ([]gitserver.TagAction, bool, error) {
	if len(req.Tags) == 0 || len(req.Reported) == 0 {
		return nil, false, nil
	}
	for _, name := range req.Tags {
		if err := mirrorgit.ValidTagName(ctx, name); err != nil {
			return nil, false, err
		}
	}
	local, err := readBare(ctx, s, req.Repo, func(bare string) (map[string]string, error) {
		return mirrorgit.LocalTags(ctx, bare, req.Tags)
	})
	if err != nil {
		return nil, false, err
	}
	out := make([]gitserver.TagAction, 0, len(req.Tags))
	for _, name := range req.Tags {
		obj, ok := local[name]
		if !ok || obj != req.Reported[name] {
			return nil, false, nil
		}
		out = append(out, gitserver.TagAction{Tag: name, Local: obj, GitHub: obj, Action: gitserver.TagUpToDate})
	}
	return out, true, nil
}

// PruneMerged implements gitserver.GitHub. Reading the policy, the open
// reviews and the mirror's credentials fail as *StepError "load_policy",
// "list_reviews" and "remote_url".
func (s *Server) PruneMerged(ctx context.Context, req gitserver.PruneRequest) (_ gitserver.PruneResult, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PruneMerged")
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.PruneResult{}, err
	}
	defer s.settleSize(ctx, req.Repo, bare, &err)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.PruneResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.PruneResult{}, &gitserver.StepError{Step: "list_reviews", Err: err}
	}
	defer h.Close()
	// The prune keeps every branch with an open review, so every branch
	// that still owes a push is caught up first; one that cannot be is
	// kept as if it had one.
	owed, notCaughtUp, err := catchUpOwed(ctx, h, req.Repo, bare, req.BaseBranch)
	if err != nil {
		return gitserver.PruneResult{}, &gitserver.StepError{Step: "list_reviews", Err: err}
	}
	for branch, cerr := range notCaughtUp {
		log.WarnContext(ctx, "github prune: branch not caught up; keeping it", "repo", req.Repo.String(), "branch", branch, "err", cerr)
	}

	policy, err := prunePolicy(ctx, bare, req.BaseBranch)
	if err != nil {
		return gitserver.PruneResult{}, &gitserver.StepError{Step: "load_policy", Err: err}
	}
	if policy.Invalid != nil {
		return gitserver.PruneResult{}, &gitserver.Refusal{Code: "policy_invalid",
			Message: policy.Invalid.Error() + "; fix it before pruning, since its [prune] keep list can't be read"}
	}

	// Never delete a branch that still backs an open review (covers native
	// reviews and PR-synced ones), or that the caller explicitly keeps.
	openReviews, err := store.ListReviews(ctx, h, store.Filter{Status: store.StatusOpen})
	if err != nil {
		return gitserver.PruneResult{}, &gitserver.StepError{Step: "list_reviews", Err: err}
	}
	openBranch := map[string]bool{}
	for _, rev := range openReviews {
		if rev.BranchName != "" {
			openBranch[rev.BranchName] = true
		}
	}
	protected := func(branch string) bool {
		if openBranch[branch] || notCaughtUp[branch] != nil {
			return true
		}
		for _, g := range req.Keep {
			if ok, _ := path.Match(g, branch); ok {
				return true
			}
		}
		return false
	}
	if err := s.refuseGitHub(ctx, req.Repo); err != nil {
		return gitserver.PruneResult{}, err
	}
	remote, err := s.remote(ctx, req.Repo)
	if err != nil {
		return gitserver.PruneResult{}, &gitserver.StepError{Step: "remote_url", Err: err}
	}
	rep, err := mirrorgit.PruneMerged(ctx, bare, remote, req.BaseBranch, mirrorgit.PruneOptions{
		Protected: protected,
		// A GitHub-managed branch is GitHub's to keep or delete.
		PolicyKeep:         func(b string) bool { return policy.PruneKeeps(b) || policy.GitHubManaged(b) },
		MergedPullRequests: req.MergedPullRequests,
		DryRun:             req.DryRun,
	})
	if err != nil {
		return gitserver.PruneResult{}, err
	}
	out := make([]gitserver.PruneAction, len(rep.Actions))
	for i, a := range rep.Actions {
		out[i] = gitserver.PruneAction{
			Branch: a.Branch, Merged: a.Merged, OnGitHub: a.OnGitHub, Protected: a.Protected,
			MergedBy: a.MergedBy, LandedAt: a.LandedAt, PullRequest: a.PullRequest,
			Action: a.Action, Error: a.Error,
		}
	}
	return gitserver.PruneResult{Actions: out, PolicyKeep: append(append([]string{}, policy.PruneKeep...), policy.GitHubManagedGlobs...)}, nil
}

// prunePolicy reads the landing policy on baseBranch for its [prune] keep
// globs. Only its default branch is read of the repo record, so an empty
// one stands in.
func prunePolicy(ctx context.Context, bare, baseBranch string) (reviewpolicy.File, error) {
	bodies, err := reviewpolicy.ReadConfigAt(ctx, bare, "refs/heads/"+baseBranch)
	if err != nil {
		return reviewpolicy.File{}, err
	}
	return reviewpolicy.FileFromBodies(bodies[0], bodies[1], &registry.Repo{DefaultBranch: baseBranch}), nil
}

// FollowBranchDelete implements gitserver.GitHub: it deletes the forge copy
// of a branch GitHub just deleted (usually a PR branch deleted on merge).
// Without it the forge keeps every such branch forever: the branch sync is
// advance-only and never removes a branch GitHub no longer has.
//
// GitStack is the system of record, so the forge follows a GitHub delete only
// when losing its copy loses nothing:
//
//   - the branch is not the repo's base branch;
//   - it is not a ref GitStack manages itself (a gh-pr/<n> PR mirror, which
//     the materializer prunes on its own, or a CI request branch);
//   - no open review is on it (a finished stack, all landed or abandoned, or
//     a branch with no reviews at all);
//   - the forge tip is the tip GitHub deleted, or an ancestor of it, so the
//     forge holds no commit GitHub did not have.
//
// The ancestor case is common: the push webhook only syncs the default branch,
// so a PR branch's forge copy catches up on the reconcile poll and is often a
// few commits behind when GitHub deletes it on merge. The deleted tip is then
// usually missing from the bare repo and is fetched from GitHub by id (it
// stays reachable there under refs/pull/<n>/head) when req.AllowFetch says
// the app's size and free-space checks passed.
//
// The tip and review checks and the delete itself run under the repo lock,
// and the delete is a compare-and-delete against the checked tip, so a forge
// push that lands first wins and the branch stays.
//
// It does what the forge's post-receive does for a plain branch delete:
// retire the stack description, which would otherwise attach to a later
// stack reusing the name. It leaves the manifest ref alone for the same
// reason post-receive does (the next stack's first push overwrites it), and
// moves no mirror, since GitHub already lacks the branch.
//
// Every outcome is logged and returned; the error is always nil.
func (s *Server) FollowBranchDelete(ctx context.Context, req gitserver.FollowBranchDeleteRequest) (outcome string, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.FollowBranchDelete")
	defer endSpan()
	repoQual, branch := req.Repo.String(), req.Branch
	ref := "refs/heads/" + branch
	if branch == "" {
		return gitserver.BranchDeleteAbsent, nil
	}
	keep := func(reason string, attrs ...any) (string, error) {
		log.InfoContext(ctx, "github branch delete: kept forge branch",
			append([]any{"repo", repoQual, "branch", branch, "reason", reason}, attrs...)...)
		return reason, nil
	}
	fail := func(step string, err error) (string, error) {
		log.WarnContext(ctx, "github branch delete: kept forge branch",
			"repo", repoQual, "branch", branch, "reason", gitserver.BranchDeleteKeptError, "step", step, "err", err)
		return gitserver.BranchDeleteKeptError, nil
	}
	switch {
	case branch == req.BaseBranch:
		return keep(gitserver.BranchDeleteKeptDefault)
	case gitserver.IsPRBranch(branch), githubapp.IsCIBranch(branch):
		return keep(gitserver.BranchDeleteKeptManaged)
	}
	bare, err := s.path(req.Repo)
	if err != nil {
		return fail("repo path", err)
	}
	// A GitHub-managed branch deleted on GitHub stays on the forge: GitStack
	// follows its moves, but losing the branch there is left to a person.
	if policy, perr := readBare(ctx, s, req.Repo, func(dir string) (reviewpolicy.File, error) {
		return prunePolicy(ctx, dir, req.BaseBranch)
	}); perr != nil {
		return fail("policy", perr)
	} else if policy.GitHubManaged(branch) {
		return keep(gitserver.BranchDeleteKeptManaged)
	}
	// A fetch of the deleted tip (when allowed) writes objects and a delete
	// drops a ref: report the size once the follow is done.
	defer func() {
		if req.AllowFetch || outcome == gitserver.BranchDeleteDeleted {
			s.reportSize(ctx, req.Repo, bare)
		}
	}()

	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return fail("repo lock", err)
	}
	// A lock lost before the end refused whatever came after the loss:
	// report the branch kept.
	defer func() {
		if endErr := wl.End(context.WithoutCancel(ctx)); endErr != nil {
			outcome, err = fail("repo lock", endErr)
		}
	}()
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return fail("open review data", err)
	}
	defer h.Close()
	// A stack whose push is not recorded yet has open reviews all the same.
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, req.BaseBranch, branch); err != nil {
		return fail("catch up the branch's review records", err)
	}

	tip, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		// The usual echo of the forge's own delete (gs cleanup), mirrored to
		// GitHub and reported back: nothing to do, and not worth an Info line.
		log.DebugContext(ctx, "github branch delete: branch not on the forge", "repo", repoQual, "branch", branch)
		return gitserver.BranchDeleteAbsent, nil
	}
	if err != nil {
		return fail("read tip", err)
	}
	if tip != req.DeletedSHA {
		if reason, err := s.forgeCopyBehind(ctx, req, bare, tip); err != nil {
			return fail("compare with the deleted tip", err)
		} else if reason != "" {
			return keep(reason, "forge_tip", tip, "github_tip", req.DeletedSHA)
		}
	}
	open, err := store.ListReviews(ctx, h, store.Filter{Branch: branch, Status: store.StatusOpen})
	if err != nil {
		return fail("list open reviews", err)
	}
	if len(open) > 0 {
		ids := make([]string, len(open))
		for i, r := range open {
			ids[i] = r.ReviewID
		}
		return keep(gitserver.BranchDeleteKeptOpenReviews, "reviews", strings.Join(ids, ","))
	}

	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "-d", ref, tip).CombinedOutput()
	if err != nil {
		return fail("compare-and-delete", errors.New(strings.TrimSpace(err.Error()+": "+string(out))))
	}
	if err := store.DeleteBranchDescription(ctx, h, branch); err != nil {
		log.WarnContext(ctx, "github branch delete: clear stack description", "repo", repoQual, "branch", branch, "err", err)
	}
	log.InfoContext(ctx, "github branch delete: deleted forge branch", "repo", repoQual, "branch", branch, "tip", tip, "github_tip", req.DeletedSHA)
	return gitserver.BranchDeleteDeleted, nil
}

// forgeCopyBehind checks a forge tip that differs from the tip GitHub
// deleted. It returns "" when the forge tip is an ancestor of it (a stale
// copy, safe to delete), otherwise the keep reason. It fetches the deleted
// tip from GitHub when the bare repo lacks it and req.AllowFetch.
func (s *Server) forgeCopyBehind(ctx context.Context, req gitserver.FollowBranchDeleteRequest, bare, tip string) (string, error) {
	before := req.DeletedSHA
	if gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-e", before+"^{commit}").Run() != nil {
		if !req.AllowFetch {
			return gitserver.BranchDeleteKeptUnverified, nil
		}
		if step, err := s.heldByGitHub(ctx, req.Repo); err != nil {
			return "", err
		} else if step != nil {
			return gitserver.BranchDeleteKeptUnverified, nil
		}
		remote, err := s.remote(ctx, req.Repo)
		if err != nil {
			return "", err
		}
		if err := mirrorgit.FetchCommit(ctx, bare, remote, before); err != nil {
			return "", err
		}
	}
	behind, err := isAncestor(ctx, bare, tip, before)
	if err != nil {
		return "", err
	}
	if !behind {
		return gitserver.BranchDeleteKeptTipMoved, nil
	}
	return "", nil
}

// isAncestor reports whether ancestor is an ancestor of descendant,
// telling git's "no" (exit 1) from a failure.
func isAncestor(ctx context.Context, bare, ancestor, descendant string) (bool, error) {
	err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "merge-base", "--is-ancestor", ancestor, descendant).Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w", err)
}
