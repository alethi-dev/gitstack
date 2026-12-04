package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleRepoBranchMenu serves GET /{ns}/{name}/-/repo-branch-menu?branch=X:
// the repo home branch switcher's full list, for the "Show all" row that
// ends its capped list (views.RepoBranchMenuRows). The code browser's own
// switcher has a separate route.
func (s *Server) handleRepoBranchMenu(w http.ResponseWriter, r *http.Request) {
	src, ok := s.repoHomeFragmentSource(w, r)
	if !ok {
		return
	}
	branch := strings.TrimSpace(r.URL.Query().Get("branch"))
	st, err := loadRepoHomeBranchState(r.Context(), s.opts.Git, src.rec.RepoID(), branch, src.rec.BaseBranch(), src.agg,
		s.loadRepoHomeReviews(r.Context(), src.rec, src.agg))
	if err != nil {
		if errors.Is(err, errUnknownRepoBranch) {
			http.Error(w, "unknown branch", http.StatusNotFound)
			return
		}
		s.serverError(w, r, "load branches failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoBranchMenuRows(st.groups).Render(r.Context(), w)
}

// handleRepoStackCards serves GET /{ns}/{name}/-/stack-cards?b=<branch>...:
// the repo home's Open stacks cards for the branches the panel shows, as
// out-of-band swaps into each row's slot (views.RepoStackCards). The page
// loads them on the panel's first hover or focus instead of rendering a card
// per stack up front, and names its rows because it shows only the first
// few stacks.
func (s *Server) handleRepoStackCards(w http.ResponseWriter, r *http.Request) {
	src, ok := s.repoHomeFragmentSource(w, r)
	if !ok {
		return
	}
	groups, err := loadRepoHomeStackGroups(r.Context(), s.opts.Git, src.rec.RepoID(), src.agg,
		s.loadRepoHomeReviews(r.Context(), src.rec, src.agg))
	if err != nil {
		s.serverError(w, r, "load branches failed", err)
		return
	}
	groups = keepStackBranches(groups, r.URL.Query()["b"])
	s.applyRepoHomeStackChecks(r.Context(), src.rec, src.ns, src.name, groups)
	for i := range groups {
		groups[i] = s.withStackPRURL(r.Context(), src.ns, src.name, groups[i])
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoStackCards(src.ns, src.name, groups).Render(r.Context(), w)
}

// withStackPRURL returns g with the PR URL set on the review its stack card
// names a GitHub PR by (the topmost review synced from one), read from the
// GitHub inbound store as the review page reads it. Reviews is copied, since
// the caller's slice may be shared. A failed or empty lookup leaves the card
// naming the PR without a link.
func (s *Server) withStackPRURL(ctx context.Context, ns, name string, g views.RepoHomeBranchGroup) views.RepoHomeBranchGroup {
	if s.opts.Issues == nil {
		return g
	}
	for i := len(g.Reviews) - 1; i >= 0; i-- {
		if g.Reviews[i].PRNumber == "" {
			continue
		}
		pr, found, err := s.opts.Issues.GetPullRequestByReviewID(ctx, ns, name, g.Reviews[i].ReviewID)
		if err != nil {
			log.WarnContext(ctx, "stack card pr lookup", "repo", ns+"/"+name, "review", g.Reviews[i].ReviewID, "err", err)
		} else if found && pr.HTMLURL != "" {
			g.Reviews = slices.Clone(g.Reviews)
			g.Reviews[i].PRURL = pr.HTMLURL
		}
		break
	}
	return g
}

// repoHomeFragment is what every repo home fragment starts from.
type repoHomeFragment struct {
	ns, name string
	rec      *registry.Repo
	agg      *views.OpenReviewsByBranch
}

// repoHomeFragmentSource gates a repo home fragment like the page itself
// and loads the repo and its open reviews by branch. ok is false once it
// has written an error response.
func (s *Server) repoHomeFragmentSource(w http.ResponseWriter, r *http.Request) (repoHomeFragment, bool) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	if _, _, ok := s.gateRepoRead(w, r, rec); !ok {
		return repoHomeFragment{}, false
	}
	agg, err := LoadOpenReviewsByBranch(r.Context(), s.reviews(), rec.RepoID())
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		s.renderNotFound(w, r)
		return repoHomeFragment{}, false
	}
	if err != nil {
		s.serverError(w, r, "load open reviews failed", err)
		return repoHomeFragment{}, false
	}
	return repoHomeFragment{ns: ns, name: name, rec: rec, agg: agg}, true
}

// keepStackBranches narrows groups to the named branches.
func keepStackBranches(groups []views.RepoHomeBranchGroup, branches []string) []views.RepoHomeBranchGroup {
	keep := map[string]bool{}
	for _, b := range branches {
		keep[b] = true
	}
	var out []views.RepoHomeBranchGroup
	for _, g := range groups {
		if keep[g.BranchName] {
			out = append(out, g)
		}
	}
	return out
}
