package server

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

func (s *Server) handleUncoveredDiffView(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	branch := urlPathParam(r, "branch")

	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.serverError(w, r, "invalid repo path", err)
		return
	}
	repo := s.repoID(r.Context(), ns, name)
	stack, sv, err := loadBranchStack(r.Context(), s.reviews(), s.diffs(), repo, branch)
	if err != nil {
		s.serverError(w, r, "ui uncovered stack", err, "ns", ns, "name", name, "branch", branch)
		return
	}
	target, found, err := uncoveredTargetFromStack(r.Context(), s.diffs(), repo, sv)
	if err != nil {
		s.serverError(w, r, "ui uncovered target", err, "ns", ns, "name", name, "branch", branch)
		return
	}
	if !found {
		s.renderNotFound(w, r)
		return
	}

	rows, err := computeFileList(r.Context(), s.diffs(), repo, target.Segment.BaseSHA, target.Segment.TipSHA, "", nil)
	if err != nil {
		s.serverError(w, r, "ui uncovered file list", err, "ns", ns, "name", name, "branch", branch)
		return
	}
	// The create form offers a stack description only while the stack has
	// none; a read failure just leaves the field out.
	offerDescription := sv.DescriptionErr == nil && sv.Description == ""
	baseLabel := target.BaseReview
	if baseLabel == "" {
		baseLabel = "parent"
	}

	data := views.ReviewPageData{
		IsUncovered:           true,
		HideComments:          true,
		HideDetails:           true,
		Title:                 "Uncovered commits",
		Repo:                  ns + "/" + name,
		Namespace:             ns,
		Name:                  name,
		ReviewID:              "uncovered",
		Status:                "uncovered",
		BranchName:            branch,
		BaseBranch:            stack.BaseBranch,
		BaseLabel:             baseLabel,
		BaseDetail:            "top review",
		BaseKey:               "parent",
		CSRFToken:             csrf,
		TipSHA:                target.Segment.TipSHA,
		BaseSHA:               target.Segment.BaseSHA,
		CommitCount:           target.Segment.CommitCount,
		DiffSummary:           allReviewLineSummary(rows),
		CodeDiffSummary:       codeReviewLineSummary(rows),
		NoiseFiles:            noiseFiles(rows),
		FileRows:              rows,
		StackRows:             stack.Reviews,
		Uncovered:             target.Segment,
		CanCreateReview:       authz.CanWrite(user, rec),
		OfferStackDescription: offerDescription,
		DiffViewerSrc:         s.widgetSrc("diff-viewer"),
		DiffViewerProps: views.DiffViewerProps{
			ReviewID:         "uncovered",
			PatchsetNum:      0,
			Repo:             ns + "/" + name,
			TipSha:           target.Segment.TipSHA,
			Base:             "parent",
			Files:            diffViewerFiles(rows),
			Comments:         []aggregate.Comment{},
			CommentsDisabled: true,
			DiffUrl:          uncoveredDiffURL(ns, name, branch, target.Segment.TipSHA, target.Segment.BaseSHA),
		},
		BootstrapSrc: s.bootstrapSrc(),
	}
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc, data.DiffViewerSrc)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Its create form redirects to the new review; Back must refetch rather
	// than show the cached page offering commits that now have a review.
	w.Header().Set("Cache-Control", "no-store")
	if err := views.Review(data).Render(r.Context(), w); err != nil {
		s.serverError(w, r, "ui uncovered render", err, "ns", ns, "name", name, "branch", branch)
	}
}

// uncoveredDiffURL is the per-file diff API for a branch's uncovered
// commits. The branch moves under the same path, so the URL names the
// segment the page shows (and the render version): the browser caches each
// file's diff for good while the server resolves the same segment.
func uncoveredDiffURL(ns, name, branch, tip, base string) string {
	return fmt.Sprintf(
		"/api/v1/repos/%s/%s/branches/%s/uncovered/diff?%s",
		url.PathEscape(ns),
		url.PathEscape(name),
		url.PathEscape(branch),
		url.Values{"tip": {tip}, "base_sha": {base}, "rv": {DiffRenderVersion()}}.Encode(),
	)
}
