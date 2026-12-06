// Package proposal materializes server-initiated reviews: reviews that come
// into existence without a client push, mirroring the shape of
// githubinbound.Materializer. Its use is repo-settings edits to owner-
// controlled .gitstack files (the landing policy): instead of the server
// committing straight to the default branch (which would bypass the
// owner-LGTM protection on those files), the edit becomes an ordinary
// review on a reserved branch that an owner LGTMs and lands. Each file
// family has its own reserved branch and one open review at a time.
//
// This package renders the files; the git side (gitserver.Settings) reads
// what an edit starts from and commits the proposal under its repo lock,
// refusing an edit rendered from a state that has since moved, which this
// package then renders again.
package proposal

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Origin marks reviews materialized from repo settings (Review.Origin).
const Origin = "repo-settings"

// ErrNoBaseCommit reports that the repo's default branch has no commits yet,
// so there is nowhere to base a settings edit.
var ErrNoBaseCommit = gitserver.ErrNoBaseCommit

// ErrNoChange reports that an edit would not change what the files mean.
var ErrNoChange = errors.New("proposal: edit is a no-op")

// proposeAttempts bounds how many times an edit is rendered again after the
// git side refused it as stale (another edit to the same proposal, or a
// land on the base branch, landed between the read and the commit).
const proposeAttempts = 5

// Result reports the materialized review. OldBranchTip/NewBranchTip are the
// endpoints of the refs/heads/<Branch> move this proposal performed
// (OldBranchTip is "" when the branch was created): the move happens entirely
// server-side — no client push, no hook — so callers on GitHub-mirrored repos
// must enqueue it to the mirror themselves (issue #243).
type Result struct {
	ReviewID string
	Created  bool // false when an existing open proposal was updated
	// Branch is the reserved branch the proposal lives on, e.g.
	// VouchBranch(handle).
	Branch       string
	OldBranchTip string
	NewBranchTip string
}

// FileChange is one path a proposal commit writes (Body) or deletes.
type FileChange struct {
	Path   string
	Body   []byte
	Delete bool
}

// PendingReview returns the open proposal review on the reserved branch, if
// any.
func PendingReview(ctx context.Context, git gitserver.Settings, rec *registry.Repo, branch string) (*store.Review, bool, error) {
	p, err := git.PendingProposal(ctx, repoID(rec), branch, rec.BaseBranch())
	if err != nil {
		return nil, false, err
	}
	return p.Review, p.Review != nil, nil
}

func repoID(rec *registry.Repo) gitserver.RepoID {
	return rec.RepoID()
}

// buildFunc computes a proposal's file changes and commit message. sourceRev
// is where the edit starts from: the pending proposal's tip when one is
// open (so edits accumulate), else baseTip. It may return
// ErrNoChange.
type buildFunc func(sourceRev, baseTip string) ([]FileChange, string, error)

// propose is the driver behind every settings proposal: it reads where the
// edit starts from, renders it with build, and has the git side commit it
// on the current base tip, moving refs/heads/<branch> and creating the
// branch's review or appending a force-push patchset to the open one.
// retitle sets an updated review's title to the new commit subject, for
// proposals whose subject describes the whole pending change. A change set
// that leaves every touched path as it is at the source returns
// ErrNoChange. An edit the git side refuses as stale is rendered
// again from the new state.
func propose(ctx context.Context, git gitserver.Settings, rec *registry.Repo, branch string, retitle bool, build buildFunc) (Result, error) {
	return proposeAs(ctx, git, rec, branch, "", retitle, build)
}

// proposeAs is propose with the review authored by authorULID ("" for the
// system user).
func proposeAs(ctx context.Context, git gitserver.Settings, rec *registry.Repo, branch, authorULID string, retitle bool, build buildFunc) (Result, error) {
	repo := repoID(rec)
	for attempt := 1; ; attempt++ {
		p, err := git.PendingProposal(ctx, repo, branch, rec.BaseBranch())
		if err != nil {
			return Result{}, err
		}
		if p.Base == "" {
			return Result{}, ErrNoBaseCommit
		}
		changes, msg, err := build(p.Source, p.Base)
		if err != nil {
			return Result{}, err
		}
		files := gitserver.ConfigFiles{}
		for _, c := range changes {
			switch {
			case c.Delete:
				files[c.Path] = nil
			case c.Body == nil:
				files[c.Path] = []byte{}
			default:
				files[c.Path] = c.Body
			}
		}
		res, err := git.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{
			Repo:         repo,
			Branch:       branch,
			BaseBranch:   rec.BaseBranch(),
			ExpectBase:   p.Base,
			ExpectSource: p.Source,
			Files:        files,
			Message:      msg,
			Retitle:      retitle,
			AuthorULID:   authorULID,
		})
		switch {
		case errors.Is(err, gitserver.ErrStale) && attempt < proposeAttempts:
			continue
		case errors.Is(err, gitserver.ErrNoChange):
			return Result{}, ErrNoChange
		case err != nil:
			return Result{}, err
		}
		return Result{
			ReviewID:     res.ReviewID,
			Created:      res.Created,
			Branch:       branch,
			OldBranchTip: res.Move.Old,
			NewBranchTip: res.Move.New,
		}, nil
	}
}
