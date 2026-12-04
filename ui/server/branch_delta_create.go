package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var (
	errSameBranch        = errors.New("base and compare branches must differ")
	errBranchNotFound    = errors.New("branch not found")
	errNoDeltaCommits    = errors.New("no commits between branches")
	errCompareHasReviews = errors.New("compare branch already has reviews")
)

// baseRefusedError is a pair the stack-base rules refuse (store.BaseError):
// the base is unusable, or the compare branch is what other stacks land
// into. Msg is the web copy for the rule that refused it.
type baseRefusedError struct {
	Code string
	Msg  string
}

func (e *baseRefusedError) Error() string { return e.Msg }

// webBaseRefusal maps a store.BaseError to its web copy; any other error
// passes through.
func webBaseRefusal(err error, compare string) error {
	var be *store.BaseError
	if !errors.As(err, &be) {
		return err
	}
	msg := be.Msg
	switch be.Code {
	case store.BaseStacked:
		msg = "That base has open reviews of its own. Pick another base."
	case store.BaseMissing:
		msg = "That base branch no longer exists."
	case store.BaseSelf:
		msg = "Pick two different branches."
	case store.BaseInvalid:
		msg = "That base is not a valid branch name."
	case store.BaseOfStack:
		msg = "Other reviews land into " + compare + ", so it cannot carry a stack of its own. Land or retarget them first."
	}
	return &baseRefusedError{Code: be.Code, Msg: msg}
}

// stackCreateErr maps a gitserver.Stacks.CreateReview refusal (or a
// Diffs.PreviewBranchDelta one, which refuses alike) back to the form's
// errors, which the create handlers and the preview word for the browser.
// compare is the compare branch a refused base names.
func stackCreateErr(err error, compare string) error {
	var se *gitserver.StackError
	if !errors.As(err, &se) {
		return err
	}
	switch se.Code {
	case "same_branch":
		return errSameBranch
	case "branch_not_found":
		return errBranchNotFound
	case "compare_has_reviews":
		return errCompareHasReviews
	case "no_delta_commits":
		return errNoDeltaCommits
	case "bad_base":
		code, _ := se.Details["base_code"].(string)
		return webBaseRefusal(&store.BaseError{Code: code, Msg: se.Message}, compare)
	case "no_uncovered_commits":
		return errNoUncoveredCommits
	case "top_review_not_found":
		return store.ErrNotFound
	case "manifest_contention":
		return socket.ErrManifestContention
	}
	return err
}

// createReview opens a review through the git side and maps a refusal to
// the form's errors. With base "" it covers branch's uncovered commits;
// otherwise the commits branch has and base lacks (a branch-delta review).
func (s *Server) createReview(ctx context.Context, ns, name, base, branch, title, description string, author *users.User) (string, error) {
	authorULID := ""
	if author != nil {
		authorULID = author.ULID
	}
	change, err := s.opts.Stacks.CreateReview(ctx, gitserver.CreateReviewRequest{
		Repo:          s.repoID(ctx, ns, name),
		Branch:        branch,
		CompareTo:     base,
		DefaultBranch: s.repoDefaultBranch(ctx, ns, name),
		Title:         title,
		Description:   description,
		AuthorULID:    authorULID,
	})
	if err != nil {
		return "", stackCreateErr(err, branch)
	}
	return change.Reviews[0].Review.ReviewID, nil
}

// handleBranchDeltaReviewCreate serves POST /{ns}/{name}/reviews/from-branches:
// it creates a native, landable review for the delta between two branches.
func (s *Server) handleBranchDeltaReviewCreate(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")

	user, _, ok := s.requireWritableRepo(w, r, ns, name)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		http.NotFound(w, r)
		return
	}
	base := strings.TrimSpace(r.FormValue("base"))
	compare := strings.TrimSpace(r.FormValue("compare"))
	title := strings.TrimSpace(r.FormValue("title"))
	if err := ops.CheckString("title", title); err != nil {
		http.Error(w, ops.TextRefusal(err), http.StatusBadRequest)
		return
	}

	// An empty base would ask the git side for an uncovered-commits review
	// instead: refuse it as the pair rules always have.
	var reviewID string
	err := errSameBranch
	if base != "" && compare != "" {
		reviewID, err = s.createReview(r.Context(), ns, name, base, compare, title, "", user)
	}
	switch {
	case errors.Is(err, errSameBranch):
		http.Error(w, "pick two different branches", http.StatusBadRequest)
		return
	case errors.Is(err, errBranchNotFound):
		http.Error(w, "branch not found", http.StatusNotFound)
		return
	case errors.Is(err, errCompareHasReviews):
		http.Error(w, "compare branch already has reviews; use its stack", http.StatusConflict)
		return
	case errors.As(err, new(*baseRefusedError)):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, errNoDeltaCommits):
		http.Error(w, "no commits between the selected branches", http.StatusConflict)
		return
	case errors.Is(err, socket.ErrManifestContention):
		http.Error(w, "the branch's reviews changed concurrently; retry in a moment", http.StatusConflict)
		return
	case err != nil:
		s.serverError(w, r, "create review failed", err)
		return
	}

	s.publishBranchDeltaCreated(s.repoID(r.Context(), ns, name).ID, compare, reviewID)
	target := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(reviewID)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) publishBranchDeltaCreated(repoID, branch, reviewID string) {
	if s.opts.Bus == nil || repoID == "" || branch == "" {
		return
	}
	payload, err := json.Marshal(map[string]any{"branch": branch, "review_id": reviewID})
	if err != nil {
		return
	}
	s.opts.Bus.Publish(
		events.Event{Name: "review.stack_changed", Payload: payload},
		events.BranchTopic(repoID, branch),
		events.ReviewTopic(repoID, reviewID),
		events.RepoTopic(repoID),
	)
}

// repoDefaultBranch is the repo's default branch as the registry records it
// ("main" when the repo is unknown, the registry's own default).
func (s *Server) repoDefaultBranch(ctx context.Context, ns, name string) string {
	if s.opts.Repos != nil {
		if rec, ok := s.opts.Repos.Get(ctx, ns, name); ok && rec != nil {
			return rec.BaseBranch()
		}
	}
	return "main"
}
