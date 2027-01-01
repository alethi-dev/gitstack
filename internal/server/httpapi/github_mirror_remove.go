package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// Removing a repo's GitHub mirror (docs/design/2026-10-03-connectors.md,
// Removing the mirror): an owner unlinks the GitHub repository, which
// stops mirror pushes and pulls, pull request and issue import, and every
// other GitHub call for the repo. Nothing on GitHub is touched. Two things
// depend on the link and refuse the removal until they are gone: branches
// the policy's [mirror] github_managed gives to GitHub, which would freeze,
// and open reviews made from pull requests, which merge only on GitHub.
// Neither does while GitHub refuses a rewritten history: that holds every
// land, the policy change included, and this is the owner's way out.
// Re-linking later works like linking any repo with none.
//
//	GET    /api/v1/repos/{ns}/{name}/mirror/github/removal  what removal meets
//	DELETE /api/v1/repos/{ns}/{name}/mirror/github          remove it

// GitHubMirrorRemoval reads what removing rec's GitHub mirror meets: the
// blockers and the GitHub-only required checks.
func (s *Server) GitHubMirrorRemoval(ctx context.Context, rec *registry.Repo) (uiserver.GitHubMirrorRemoval, error) {
	var out uiserver.GitHubMirrorRemoval
	files, err := s.settings.ReadConfig(ctx, repoID(rec), "refs/heads/"+rec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		return out, fmt.Errorf("read landing policy: %w", err)
	}
	// The [mirror] table as mirrorPolicy reads it; the policy.star only
	// decides where the required checks come from.
	f := reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], files[reviewpolicy.ChecksTomlPath], rec)
	out.ManagedBranches = append([]string(nil), f.GitHubManagedGlobs...)
	if s.reviews != nil {
		open, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Status: store.StatusOpen})
		if err != nil {
			return out, fmt.Errorf("list open reviews: %w", err)
		}
		for _, r := range open {
			if r.Review.Origin == "github-pr" {
				out.PullRequestReviews = append(out.PullRequestReviews, r.Review.ReviewID)
			}
		}
	}
	if s.rewrites != nil {
		if out.Rewritten, err = s.rewrites.GitHubOpen(ctx, rec.RepoID()); err != nil {
			return out, fmt.Errorf("read the repo's history rewrites: %w", err)
		}
	}
	required := f.ScriptChecks(nil)
	if full := reviewpolicy.FileFromConfig(files, rec); full.HasScript() {
		if required, err = s.recentLandChecks(ctx, rec, full); err != nil {
			return out, err
		}
	}
	if required.Enabled {
		ints, err := s.repoCIIntegrations(ctx, rec)
		if err != nil {
			return out, err
		}
		for _, name := range required.Required {
			kind, _ := checks.ParseName(name)
			if kind != "" && kind != checks.KindGitHub {
				continue
			}
			other := false
			for _, in := range ints {
				if ci, ok := s.ciConnector(in.Kind); ok && kind == "" && reports(ci, connectIntegration(*rec, in), name) {
					other = true
				}
			}
			if !other {
				out.GitHubOnlyChecks = append(out.GitHubOnlyChecks, name)
			}
		}
	}
	return out, nil
}

// mirrorRemovalLands is how many of the newest lands on the base branch
// recentLandChecks reads.
const mirrorRemovalLands = 20

// recentLandChecks is, under a policy.star (whose required checks are per
// review), the checks the newest lands on rec's base branch were held to
// (LandedChecks): the checks the script asks for in practice, read without
// running it on every open review each time the settings page renders.
func (s *Server) recentLandChecks(ctx context.Context, rec *registry.Repo, f reviewpolicy.File) (checkpolicy.Policy, error) {
	if s.reviews == nil {
		return f.ScriptChecks(nil), nil
	}
	landed, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{BaseBranch: rec.BaseBranch(), NewestLanded: mirrorRemovalLands, NoPatchsets: true})
	if err != nil {
		return checkpolicy.Policy{}, fmt.Errorf("list recent lands: %w", err)
	}
	var names []string
	for _, r := range landed {
		for _, name := range r.Review.LandedChecks {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return f.ScriptChecks(names), nil
}

// RemoveGitHubMirror unlinks rec's GitHub repository unless something
// blocks it (removed false, with the blockers), and audits the removal
// as actor. The link's fields, star count and per-branch mirror status are
// cleared; GitHub's checks, imported issues and reviews stay as history.
func (s *Server) RemoveGitHubMirror(ctx context.Context, actor *users.User, rec *registry.Repo) (uiserver.GitHubMirrorRemoval, bool, error) {
	m, err := s.GitHubMirrorRemoval(ctx, rec)
	if err != nil || m.Blocked() {
		return m, false, err
	}
	old := rec.GitHubLink
	if err := s.repos.SetGitHubLink(ctx, rec.Namespace, rec.Name, registry.GitHubLink{}); err != nil {
		return m, false, err
	}
	if err := s.repos.SetGitHubStats(ctx, rec.Namespace, rec.Name, 0, false, ""); err != nil {
		log.WarnContext(ctx, "github mirror removal: clear stats", "repo", rec.QualifiedName(), "err", err)
	}
	s.breakGitHubBuilders(ctx, rec)
	if refs, err := s.repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name); err == nil {
		for _, r := range refs {
			if err := s.repos.DeleteGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name, r.Ref); err != nil {
				log.WarnContext(ctx, "github mirror removal: clear a branch's status", "repo", rec.QualifiedName(), "ref", r.Ref, "err", err)
			}
		}
	}
	actorULID := ""
	if actor != nil {
		actorULID = actor.ULID
	}
	s.RecordAuditAs(ctx, actorULID, "repo.github_mirror.remove", "repo", rec.QualifiedName(), map[string]any{
		"owner": old.Owner, "repo": old.Repo, "repo_id": old.RepoID, "installation_id": old.InstallationID,
		"github_only_checks": m.GitHubOnlyChecks, "github_managed": m.ManagedBranches, "pull_request_reviews": m.PullRequestReviews,
	})
	return m, true, nil
}

// unlinkedDetail is a GitHub Actions builder's status detail once its
// repo's GitHub link is gone.
const unlinkedDetail = "the repository is no longer linked to GitHub"

// breakGitHubBuilders marks rec's GitHub Actions builders broken once its
// GitHub link is removed: the App can no longer dispatch their workflow,
// so nothing is asked of them and the checks policy.star names on them
// stay unmet. Saving the builder once the repo is linked again clears it
// (UpdateBuilder).
func (s *Server) breakGitHubBuilders(ctx context.Context, rec *registry.Repo) {
	if s.integrations == nil {
		return
	}
	builders, err := s.integrations.Builders(ctx, rec.ID)
	if err != nil {
		log.WarnContext(ctx, "github mirror removal: list builders", "repo", rec.QualifiedName(), "err", err)
		return
	}
	for _, in := range builders {
		if in.Kind != checks.KindGitHub || in.Status == integrations.StatusBroken {
			continue
		}
		if err := s.integrations.SetStatus(ctx, in.ID, integrations.StatusBroken, unlinkedDetail); err != nil {
			log.WarnContext(ctx, "github mirror removal: mark a builder broken", "repo", rec.QualifiedName(), "builder", in.Name, "err", err)
		}
	}
}

// MirrorRemovalRefusal is the plain refusal of a blocked removal: each
// blocker, and what to do about it.
func MirrorRemovalRefusal(m uiserver.GitHubMirrorRemoval) string {
	var parts []string
	if len(m.ManagedBranches) > 0 {
		parts = append(parts, "remove "+strings.Join(m.ManagedBranches, ", ")+" from [mirror] github_managed in .gitstack/policy.toml first")
	}
	if len(m.PullRequestReviews) > 0 {
		parts = append(parts, "merge or close the pull requests behind "+strings.Join(m.PullRequestReviews, ", ")+" on GitHub, or abandon them, first")
	}
	return "The GitHub mirror can't be removed yet: " + strings.Join(parts, "; and ") + "."
}

func removalDetails(m uiserver.GitHubMirrorRemoval) map[string]any {
	return map[string]any{
		"github_managed":       nonNil(m.ManagedBranches),
		"pull_request_reviews": nonNil(m.PullRequestReviews),
		"github_only_checks":   nonNil(m.GitHubOnlyChecks),
		"history_rewritten":    m.Rewritten,
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// handleGitHubMirrorRemoval serves GET .../mirror/github/removal.
func (s *Server) handleGitHubMirrorRemoval(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	if rec.GitHubLink.Owner == "" {
		writeErr(w, http.StatusNotFound, "not_mirrored", "this repository has no GitHub mirror")
		return
	}
	m, err := s.GitHubMirrorRemoval(r.Context(), rec)
	if err != nil {
		writeInternalErr(r.Context(), w, "mirror_removal", err)
		return
	}
	out := removalDetails(m)
	out["blocked"] = m.Blocked()
	writeJSON(w, http.StatusOK, out)
}

// handleGitHubMirrorRemove serves DELETE .../mirror/github.
func (s *Server) handleGitHubMirrorRemove(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	if rec.GitHubLink.Owner == "" {
		writeErr(w, http.StatusNotFound, "not_mirrored", "this repository has no GitHub mirror")
		return
	}
	m, removed, err := s.RemoveGitHubMirror(r.Context(), ctxUser(r), rec)
	switch {
	case err != nil:
		writeInternalErr(r.Context(), w, "mirror_removal", err)
	case !removed:
		writeErrDetails(w, http.StatusConflict, "mirror_removal_blocked", MirrorRemovalRefusal(m), removalDetails(m))
	default:
		out := removalDetails(m)
		out["removed"] = true
		writeJSON(w, http.StatusOK, out)
	}
}
