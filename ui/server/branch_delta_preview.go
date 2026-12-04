package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// previewBranchDelta sizes the review a base/compare pair would become, or
// explains why it can't become one. The git side applies the create's own
// rules, so a pair the preview accepts only fails the create if the
// branches move in between. Rule failures come back as Problem; err is
// reserved for git or store faults.
func previewBranchDelta(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, defaultBranch, base, compare string) (views.BranchDeltaPreview, error) {
	p, err := diffs.PreviewBranchDelta(ctx, gitserver.BranchDeltaRequest{
		Repo: repo, Base: base, Compare: compare, DefaultBranch: defaultBranch,
	})
	err = stackCreateErr(err, strings.TrimSpace(compare))
	switch {
	case errors.Is(err, errSameBranch):
		return views.BranchDeltaPreview{Problem: "Pick two different branches."}, nil
	case errors.Is(err, errBranchNotFound):
		return views.BranchDeltaPreview{Problem: "That branch no longer exists."}, nil
	case errors.Is(err, errCompareHasReviews):
		return views.BranchDeltaPreview{Problem: "This branch already has a stack. Add to it with gs push."}, nil
	case errors.As(err, new(*baseRefusedError)):
		return views.BranchDeltaPreview{Problem: err.Error()}, nil
	case errors.Is(err, errNoDeltaCommits):
		return views.BranchDeltaPreview{Problem: "No commits to review against this base."}, nil
	case err != nil:
		return views.BranchDeltaPreview{}, err
	}
	return views.BranchDeltaPreview{
		HasStats:     true,
		Commits:      p.Commits,
		DefaultTitle: p.DefaultTitle,
		Files:        p.Files,
		Added:        p.Added,
		Removed:      p.Removed,
	}, nil
}

// handleBranchDeltaPreview serves GET /{ns}/{name}/reviews/from-branches/preview,
// the fragment the repo-home new-review popover swaps in whenever the picked
// branch or base changes. Writers only, like the create it previews.
func (s *Server) handleBranchDeltaPreview(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	if _, _, ok := s.requireWritableRepo(w, r, ns, name); !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	preview, err := previewBranchDelta(r.Context(), s.diffs(), s.repoID(r.Context(), ns, name), s.repoDefaultBranch(r.Context(), ns, name), q.Get("base"), q.Get("compare"))
	if err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "branch delta preview", err, "repo", ns+"/"+name)
		return
	}
	preview.Namespace = ns
	preview.Name = name
	preview.Title = strings.TrimSpace(q.Get("title"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.BranchDeltaPreviewFragment(preview).Render(r.Context(), w)
}
