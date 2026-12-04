package gitcallbacks

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// PRProjection is the part of the GitHub PR projection (githubinbound.Store)
// the PR callbacks read and write.
type PRProjection interface {
	GetPullRequest(ctx context.Context, ns, name string, number int) (githubinbound.PullRequest, bool, error)
	SetPullRequestReviewID(ctx context.Context, ns, name string, number int, reviewID string) error
}

// PullRequests answers gitserver.PullRequestCallbacks from the GitHub PR
// projection, the remote it was built with, and the fetch admission hooks
// the HTTP layer installs (SetFetchGate, SetFetchDone). The git side calls
// it with the repo lock held.
type PullRequests struct {
	projection PRProjection
	remote     func(ctx context.Context, ns, name string) (string, error)
	gate       func(ctx context.Context, ns, name string) error
	done       func(ns, name string)
	accounts   GitHubAccounts
	repos      registry.Store
}

// GitHubAccounts finds the GitStack accounts linked to GitHub users.
// users.Store satisfies it.
type GitHubAccounts interface {
	ByGitHubID(ctx context.Context, id int64) (*users.User, bool, error)
	All(ctx context.Context) ([]users.User, error)
}

// SetAccounts installs the account lookup that maps a PR's requested
// GitHub reviewers onto GitStack accounts; nil (the default) maps none, so
// a PR's review gets no reviewers from GitHub. Wiring-time only, like
// SetFetchGate.
func (p *PullRequests) SetAccounts(accounts GitHubAccounts) {
	p.accounts = accounts
}

var _ gitserver.PullRequestCallbacks = (*PullRequests)(nil)

// NewPullRequests answers the PR callbacks from projection. remote yields
// the linked GitHub repo's fetch URL (installation token embedded).
func NewPullRequests(projection PRProjection, remote func(ctx context.Context, ns, name string) (string, error)) *PullRequests {
	return &PullRequests{projection: projection, remote: remote}
}

// SetRepos installs the registry the callbacks read a repo's current name
// from (registry.CurrentName), so a call made with a RepoID from before a
// rename fetches the renamed repo's GitHub remote, never that of a repo at
// its old name. nil (the default) takes the name the RepoID carries.
// Wiring-time only, like SetFetchGate.
func (p *PullRequests) SetRepos(repos registry.Store) {
	p.repos = repos
}

// SetFetchGate installs the admission check a PR head fetch must pass (the
// size cap and free space checks every inbound fetch path applies); nil
// admits everything. Wiring-time only: not synchronized against
// concurrent materializes.
func (p *PullRequests) SetFetchGate(fn func(ctx context.Context, ns, name string) error) {
	p.gate = fn
}

// SetFetchDone installs the hook told after an admitted fetch was
// attempted (the HTTP layer drops its cached repo size). Wiring-time only,
// like SetFetchGate.
func (p *PullRequests) SetFetchDone(fn func(ns, name string)) {
	p.done = fn
}

// PullRequest implements gitserver.PullRequestCallbacks.
func (p *PullRequests) PullRequest(ctx context.Context, repo gitserver.RepoID, number int) (gitserver.PullRequestFacts, bool, error) {
	ns, name, err := p.splitRepo(ctx, repo)
	if err != nil {
		return gitserver.PullRequestFacts{}, false, err
	}
	pr, ok, err := p.projection.GetPullRequest(ctx, ns, name, number)
	if err != nil || !ok {
		return gitserver.PullRequestFacts{}, ok, err
	}
	var reviewers []gitserver.PullRequestReviewer
	if p.accounts != nil {
		// A failed account read fails this materialize (the poll retries)
		// rather than reading as "no account", which would drop reviewers.
		if reviewers, err = requestedReviewerAccounts(ctx, p.accounts, pr.RequestedReviewers); err != nil {
			return gitserver.PullRequestFacts{}, false, fmt.Errorf("pr %s/%s#%d reviewers: %w", ns, name, number, err)
		}
	}
	return gitserver.PullRequestFacts{
		Number:      pr.Number,
		State:       pr.State,
		Merged:      pr.Merged,
		Title:       pr.Title,
		HeadSHA:     pr.HeadSHA,
		BaseSHA:     pr.BaseSHA,
		BaseBranch:  pr.BaseRef,
		MergedAt:    pr.MergedAt,
		ClosedAt:    pr.ClosedAt,
		ReviewID:    pr.ReviewID,
		AuthorLogin: pr.AuthorLogin,
		AuthorID:    pr.AuthorID,
		Reviewers:   reviewers,
	}, true, nil
}

// requestedReviewerAccounts maps a PR's requested GitHub reviewers onto
// GitStack accounts through each account's linked GitHub identity.
//
// The match is on GitHub's numeric user id, which never changes; a login
// can be renamed and later taken by someone else, and a GitStack handle is
// fixed at signup, so neither is assumed to name the account. Only a
// reviewer that arrived with no id falls back to the account whose last
// seen GitHub login matches (case-insensitively), and only when exactly
// one account does. A GitHub user with no GitStack account, or a disabled
// one, is skipped. The result keeps GitHub's order with each account once.
func requestedReviewerAccounts(ctx context.Context, accounts GitHubAccounts, requested []githubinbound.PRReviewer) ([]gitserver.PullRequestReviewer, error) {
	var out []gitserver.PullRequestReviewer
	seen := map[string]bool{}
	var all []users.User
	loadedAll := false
	for _, r := range requested {
		var u *users.User
		switch {
		case r.ID != 0:
			found, ok, err := accounts.ByGitHubID(ctx, r.ID)
			if err != nil {
				return nil, err
			}
			if ok {
				u = found
			}
		case r.Login != "":
			if !loadedAll {
				var err error
				if all, err = accounts.All(ctx); err != nil {
					return nil, err
				}
				loadedAll = true
			}
			u = users.UniqueByGitHubLogin(all, r.Login)
		}
		if u == nil || u.ULID == "" || u.Disabled || seen[u.ULID] {
			continue
		}
		seen[u.ULID] = true
		out = append(out, gitserver.PullRequestReviewer{ULID: u.ULID, Handle: u.Handle})
	}
	return out, nil
}

// SetPullRequestReview implements gitserver.PullRequestCallbacks.
func (p *PullRequests) SetPullRequestReview(ctx context.Context, repo gitserver.RepoID, number int, reviewID string) error {
	ns, name, err := p.splitRepo(ctx, repo)
	if err != nil {
		return err
	}
	return p.projection.SetPullRequestReviewID(ctx, ns, name, number, reviewID)
}

// PullRequestRemote implements gitserver.PullRequestCallbacks.
func (p *PullRequests) PullRequestRemote(ctx context.Context, repo gitserver.RepoID) (string, error) {
	ns, name, err := p.splitRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.remote(ctx, ns, name)
}

// AdmitPullRequestFetch implements gitserver.PullRequestCallbacks.
func (p *PullRequests) AdmitPullRequestFetch(ctx context.Context, repo gitserver.RepoID) error {
	if p.gate == nil {
		return nil
	}
	ns, name, err := p.splitRepo(ctx, repo)
	if err != nil {
		return err
	}
	return p.gate(ctx, ns, name)
}

// PullRequestFetchDone implements gitserver.PullRequestCallbacks.
func (p *PullRequests) PullRequestFetchDone(ctx context.Context, repo gitserver.RepoID) {
	if p.done == nil {
		return
	}
	if ns, name, ok := registry.CurrentName(ctx, p.repos, repo); ok {
		p.done(ns, name)
	}
}

// PullRequestPusher implements gitserver.PullRequestCallbacks: the
// account linked to the GitHub user id, matched on the id alone (a login
// can be renamed and taken by someone else). With no account lookup
// installed (SetAccounts) it finds none.
func (p *PullRequests) PullRequestPusher(ctx context.Context, githubID int64) (string, error) {
	if p.accounts == nil || githubID == 0 {
		return "", nil
	}
	u, ok, err := p.accounts.ByGitHubID(ctx, githubID)
	if err != nil || !ok || u == nil {
		return "", err
	}
	return u.ULID, nil
}

func (p *PullRequests) splitRepo(ctx context.Context, repo gitserver.RepoID) (ns, name string, err error) {
	ns, name, ok := registry.CurrentName(ctx, p.repos, repo)
	if !ok {
		return "", "", fmt.Errorf("%w: %q", gitserver.ErrRepoNotFound, repo.String())
	}
	return ns, name, nil
}
