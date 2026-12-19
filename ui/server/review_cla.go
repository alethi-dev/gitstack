package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// reviewCLA is the review page's CLA strip, for the one person who must
// act: the contributor (a lane's owner, or the account linked to an
// imported pull request's author), on an open review, while they have not
// agreed to the repo's CLA (agg.CLA, from the live aggregate); nil for
// everyone else, who read the CLA check in the review bar. The owner gets
// the CLA rendered above Agree; changed says their last agree was to a
// CLA since edited.
func (s *Server) reviewCLA(ctx context.Context, ns, name string, agg *aggregate.Aggregate, viewerULID string, changed bool) *views.ReviewCLA {
	c := agg.CLA
	if c == nil || agg.Status != store.StatusOpen {
		return nil
	}
	// Anyone else who sees the review reads whom the land waits on, from
	// the same standing the bar's "Waiting on CLA" reads (the aggregate's
	// CLA status, which says whether the owner agreed whoever is looking).
	if !c.CanAgree {
		if c.Agreed {
			return nil
		}
		return &views.ReviewCLA{Path: c.Path, URL: c.URL, Owner: c.Owner}
	}
	// CanAgree says the viewer is the contributor: the lane's owner, or
	// the account linked to the pull request's author.
	out := &views.ReviewCLA{
		Path: c.Path, URL: c.URL, Owner: c.Owner, Agreed: c.Agreed, Mine: viewerULID != "",
		CanAgree: c.CanAgree && s.opts.AgreeCLA != nil, Changed: changed && c.CanAgree,
		UnknownAuthor: c.UnknownAuthor,
		AgreeURL:      "/" + ns + "/" + name + "/reviews/" + url.PathEscape(agg.ReviewID) + "/cla",
		Blob:          c.Blob, Base: agg.BaseBranch,
	}
	if out.CanAgree {
		out.HTML = s.renderCLA(ctx, ns, name, agg.BaseBranch, c)
	}
	return out
}

// renderCLA is the CLA file at blob, rendered as the repo renders
// markdown; "" when it cannot be read, and the strip links it instead.
func (s *Server) renderCLA(ctx context.Context, ns, name, base string, c *aggregate.CLAStatus) string {
	rec, ok := s.opts.Repos.Get(ctx, ns, name)
	if !ok || base == "" {
		return ""
	}
	rev, err := s.opts.Git.ResolveRev(ctx, rec.RepoID(), "refs/heads/"+base)
	if err != nil {
		return ""
	}
	_, rd, err := s.opts.Git.OpenBlob(ctx, gitserver.BlobRequest{Repo: rec.RepoID(), Commit: rev.SHA, Path: c.Path, MaxBytes: BlobMaxRenderSize})
	if err != nil {
		return ""
	}
	defer rd.Close()
	body, err := io.ReadAll(rd)
	if err != nil {
		return ""
	}
	ct := &codeTree{git: s.opts.Git, repo: rec.RepoID(), rev: base, resolvedSHA: rev.SHA, onBranch: true}
	html, err := renderReadmeHTML(ctx, ct, ns, name, c.Path, c.Blob, string(body))
	if err != nil {
		return ""
	}
	return html
}

// handleReviewCLAAgree serves POST /{ns}/{name}/reviews/{reviewId}/cla:
// the signed-in viewer agrees to the repo's CLA as the form's base has
// it, then goes back to the review. An agreement to a blob the base no
// longer has is refused, and the page shows the CLA again.
func (s *Server) handleReviewCLAAgree(w http.ResponseWriter, r *http.Request) {
	ns, name, reviewID := chi.URLParam(r, "ns"), chi.URLParam(r, "name"), chi.URLParam(r, "reviewId")
	user, _, ok := s.requireReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found || user == nil || !reviewid.Valid(reviewID) || s.opts.AgreeCLA == nil || r.ParseForm() != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	base := r.FormValue("base")
	if base != "" && refs.ValidBranchName(base) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	target := "/" + ns + "/" + name + "/reviews/" + url.PathEscape(reviewID)
	if err := s.opts.AgreeCLA(r.Context(), rec, base, user.ULID, r.FormValue("blob"), reviewID); errors.Is(err, ErrCLAChanged) {
		target += "?cla=changed"
	} else if err != nil {
		log.WarnContext(r.Context(), "review CLA agree", "repo", ns+"/"+name, "review", reviewID, "err", err)
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// ErrCLAChanged: the blob agreed to is no longer the base's CLA; the
// AgreeCLA option answers it.
var ErrCLAChanged = errors.New("the CLA changed since it was read")
