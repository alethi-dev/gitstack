package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// repoPruneResponse is the JSON returned by the prune-merged endpoint: the
// per-branch plan (dry-run) or outcome (apply). The action shape matches
// githubapp.PruneAction exactly, so the engine's report needs no remapping.
type repoPruneResponse struct {
	DryRun  bool                    `json:"dry_run"`
	Actions []githubapp.PruneAction `json:"actions"`
}

// handleRepoPruneMerged deletes branches merged into the default branch from
// both the bare repo and GitHub (the "local + remote, for everyone" cleanup).
// Merged covers squash-merged branches too: their changes landed by content,
// or the branch is a stale copy of a merged PR whose head did
// (githubapp.PruneMerged).
// It backs `gs repo prune`, so it is PermWrite-gated — any collaborator who can
// push can tidy up merged branches. Dry-run unless apply=true. Never touches the
// default branch, a branch backing an open review, a branch matching a keep
// glob from the request, or one matching the [prune] keep globs of
// .gitstack/policy.toml on the default branch. An invalid policy.toml refuses
// the prune, since the branches it means to keep are unknown.
func (s *Server) handleRepoPruneMerged(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	var req struct {
		Keep  []string `json:"keep"`
		Apply bool     `json:"apply"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if !repoRec.GitHubLink.Configured() {
		writeErr(w, 400, "not_github_linked", "repo is not linked to GitHub")
		return
	}
	if s.ghAppProvider == nil {
		writeErr(w, 409, "github_disabled", "GitHub App is not configured on this server")
		return
	}
	// Merged GitHub PRs nominate stale branch copies (the mirror missed the
	// PR's last pushes) for githubapp's PR-head check.
	var mergedPRs map[string][]int
	if s.ghInbound != nil {
		prs, err := s.ghInbound.ListPullRequests(r.Context(), repoRec.Namespace, repoRec.Name, "")
		if err != nil {
			writeInternalErr(r.Context(), w, "list_pull_requests", err)
			return
		}
		mergedPRs = mergedPullRequestsByBranch(prs)
	}
	// The git side reads the [prune] keep globs and prunes under its repo
	// lock, never deleting the default branch, a branch that backs an open
	// review (native or PR-synced), one the caller explicitly keeps, or one
	// the policy keeps; an invalid policy.toml refuses (policy_invalid).
	res, err := s.github.PruneMerged(r.Context(), gitserver.PruneRequest{
		Repo:               repoRec.RepoID(),
		BaseBranch:         repoRec.BaseBranch(),
		Keep:               req.Keep,
		MergedPullRequests: mergedPRs,
		DryRun:             !req.Apply,
	})
	var refusal *gitserver.Refusal
	switch {
	case errors.Is(err, gitserver.ErrRepoNotFound):
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	case errors.As(err, &refusal):
		writeErr(w, 409, refusal.Code, refusal.Message)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, stepCode(err, "prune"), stepCause(err))
		return
	}
	out := make([]githubapp.PruneAction, len(res.Actions))
	for i, a := range res.Actions {
		out[i] = githubapp.PruneAction{
			Branch: a.Branch, Merged: a.Merged, OnGitHub: a.OnGitHub, Protected: a.Protected,
			MergedBy: a.MergedBy, LandedAt: a.LandedAt, PullRequest: a.PullRequest,
			Action: a.Action, Error: a.Error,
		}
	}

	if req.Apply {
		s.recordAudit(r.Context(), "repo.prune_merged", "repo", repoRec.Namespace+"/"+repoRec.Name,
			map[string]any{"keep": req.Keep, "policy_keep": res.PolicyKeep})
	}
	writeJSON(w, 200, repoPruneResponse{DryRun: !req.Apply, Actions: out})
}

// mergedPullRequestsByBranch maps each head branch name to the merged PRs
// that came from it. Fork PRs are included: a name that happens to match a
// local branch only costs a fetch, since githubapp proves ancestry before
// deleting anything.
func mergedPullRequestsByBranch(prs []githubinbound.PullRequest) map[string][]int {
	out := map[string][]int{}
	for _, pr := range prs {
		if pr.Merged && pr.HeadRef != "" {
			out[pr.HeadRef] = append(out[pr.HeadRef], pr.Number)
		}
	}
	return out
}
