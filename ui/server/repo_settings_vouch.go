package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/ui/views"
)

// RepoVouch is what the review page and the repo settings page need from
// the JSON API's vouch gate (httpapi.Server's VouchState, VouchStandingOf,
// VouchAct, VouchOn and VouchCandidates), adapted in the httpserver node.
// docs/design/2026-11-24-vouch.md.
type RepoVouch interface {
	// Settings is the Vouch section's list, reviews and state; the forms'
	// outcome and the switch-on candidates are the page's to fill.
	Settings(ctx context.Context, rec *registry.Repo) (*views.RepoSettingsVouch, error)
	// Candidates are the accounts without write that have an open lane
	// stack or a landed lane review.
	Candidates(ctx context.Context, rec *registry.Repo) ([]views.RepoSettingsVouchCandidate, error)
	// Standing is where u stands in the trust list; its Status is ""
	// when the repo's policy has no [vouch] table.
	Standing(ctx context.Context, rec *registry.Repo, u *users.User) (VouchStanding, error)
	// Act has actor vouch for, denounce or remove user (a handle or
	// platform:name), opening or adding to their vouch review. A refusal
	// to show is a *VouchRefusal.
	Act(ctx context.Context, rec *registry.Repo, actor *users.User, user, action, reason string, automerge bool) (reviewID string, err error)
	// TurnOn proposes the [vouch] table with a vouch for each of seed
	// (handles), in one review. A refusal to show is a *VouchRefusal.
	TurnOn(ctx context.Context, rec *registry.Repo, actor *users.User, require []string, request string, seed []string) (reviewID string, err error)
}

// VouchStanding is where someone stands in a repo's trust list, for the
// review page's vouch strip.
type VouchStanding struct {
	// Status is "vouched", "unvouched" or "denounced"; "" when the repo's
	// policy has no [vouch] table.
	Status string
	// Details is the deciding entry's details or reason; Source, the
	// denounce_from repo that denounced them ("" for this repo's list).
	Details string
	Source  string
	// File is the trust list's path; FileExists, whether the base branch
	// has it.
	File       string
	FileExists bool
	// Pending is an open vouch review that would vouch for them.
	Pending string
	// RequireLanes: lane stacks need a vouch. Request is where to ask as
	// written and RequestURL its link.
	RequireLanes bool
	Request      string
	RequestURL   string
}

// VouchRefusal is a vouch action refused for a reason the person reads.
type VouchRefusal struct{ Message string }

func (e *VouchRefusal) Error() string { return e.Message }

// vouchSection is the ?section= value and anchor of the Vouch section.
const vouchSection = "vouch"

// fillRepoVouch adds the Vouch section for a viewer who manages access.
// Best effort: a list that can't be read says so in the section.
func (s *Server) fillRepoVouch(ctx context.Context, data *views.RepoSettingsData, rec *registry.Repo, q url.Values) {
	if s.opts.Vouch == nil || !data.CanManageAccess || data.EmptyRepo {
		return
	}
	v, err := s.opts.Vouch.Settings(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings vouch", "repo", rec.QualifiedName(), "err", err)
		var refusal *VouchRefusal
		if !errors.As(err, &refusal) {
			return
		}
		v = &views.RepoSettingsVouch{Enabled: true, Unreadable: refusal.Message}
	}
	for i, rv := range v.Reviews {
		if rv.TurnsOn {
			v.TurningOn = &v.Reviews[i]
			break
		}
	}
	if !v.Enabled && v.TurningOn == nil {
		v.CanTurnOn = true
		if c, err := s.opts.Vouch.Candidates(ctx, rec); err == nil {
			v.Candidates = c
		} else {
			log.WarnContext(ctx, "repo settings vouch candidates", "repo", rec.QualifiedName(), "err", err)
		}
	}
	if q.Get("section") == vouchSection {
		if id := q.Get("opened"); reviewIDRe.MatchString(id) {
			v.Opened, v.OpenedURL = id, repoReviewURL(rec.Namespace, rec.Name, id)
		}
		v.Error = q.Get("vouch_err")
	}
	data.Vouch = v
}

// vouchRailItem is the Vouch section's rail line.
func vouchRailItem(v *views.RepoSettingsVouch) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: vouchSection, Label: "Vouch", Tone: views.ToneGray, Status: "Off"}
	switch {
	case v.Invalid != "" || v.Unreadable != "":
		it.Status, it.Tone = "Needs attention", views.ToneAmber
	case v.TurningOn != nil:
		it.Status, it.Tone = "Turning on", views.ToneBlue
	case v.Enabled:
		n := len(v.Entries)
		it.Status, it.Tone = strconv.Itoa(n)+" entries", views.ToneGreen
		if n == 1 {
			it.Status = "1 entry"
		}
	}
	return it
}

// handleRepoVouch serves POST /{ns}/{name}/settings/vouch: vouch for,
// denounce or remove someone, opening or adding to the viewer's vouch
// review.
func (s *Server) handleRepoVouch(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.Vouch == nil || r.ParseForm() != nil {
		s.redirectVouch(w, r, rec, url.Values{"vouch_err": {"Invalid form submission."}})
		return
	}
	// A vouch review lands as soon as it meets the repo's approval rules.
	id, err := s.opts.Vouch.Act(r.Context(), rec, viewer, r.FormValue("user"), r.FormValue("action"), r.FormValue("reason"), true)
	s.redirectVouch(w, r, rec, vouchOutcome(r.Context(), rec, id, err))
}

// handleRepoVouchOn serves POST /{ns}/{name}/settings/vouch/on: propose the
// [vouch] table and the vouches the form kept checked, in one review.
func (s *Server) handleRepoVouchOn(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.Vouch == nil || r.ParseForm() != nil {
		s.redirectVouch(w, r, rec, url.Values{"vouch_err": {"Invalid form submission."}})
		return
	}
	id, err := s.opts.Vouch.TurnOn(r.Context(), rec, viewer, r.Form["require"], strings.TrimSpace(r.FormValue("request")), r.Form["seed"])
	if err == nil {
		s.auditRepoSettings(r, viewer, "repo.vouch.propose", rec, map[string]any{"review_id": id, "require": r.Form["require"], "seed": r.Form["seed"]})
	}
	s.redirectVouch(w, r, rec, vouchOutcome(r.Context(), rec, id, err))
}

// vouchOutcome is the query a vouch form's redirect carries.
func vouchOutcome(ctx context.Context, rec *registry.Repo, id string, err error) url.Values {
	var refusal *VouchRefusal
	switch {
	case err == nil:
		return url.Values{"opened": {id}}
	case errors.As(err, &refusal):
		return url.Values{"vouch_err": {refusal.Message}}
	}
	log.WarnContext(ctx, "vouch", "repo", rec.QualifiedName(), "err", err)
	return url.Values{"vouch_err": {"Something went wrong. Try again."}}
}

func (s *Server) redirectVouch(w http.ResponseWriter, r *http.Request, rec *registry.Repo, q url.Values) {
	q.Set("section", vouchSection)
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), vouchSection)
}

// reviewVouch is a lane review's vouch strip: for a writer, on a repo with
// a [vouch] policy, when the lane's author has no write. Nil otherwise.
func (s *Server) reviewVouch(ctx context.Context, rec *registry.Repo, branch, reviewID string, viewer *users.User, q url.Values) *views.ReviewVouch {
	if s.opts.Vouch == nil || rec == nil || viewer == nil || !authz.CanWrite(viewer, rec) {
		return nil
	}
	st, err := refs.ParseStackKey(branch)
	if err != nil || !st.IsLane() {
		return nil
	}
	author, ok := s.opts.Users.ByULID(ctx, st.Lane)
	if !ok || author == nil || authz.CanWrite(author, rec) {
		return nil
	}
	standing, err := s.opts.Vouch.Standing(ctx, rec, author)
	if err != nil {
		log.WarnContext(ctx, "review vouch standing", "repo", rec.QualifiedName(), "review", reviewID, "err", err)
		return nil
	}
	if standing.Status == "" {
		return nil
	}
	page := "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + url.PathEscape(reviewID)
	v := &views.ReviewVouch{Author: author.Handle, Status: standing.Status, Details: standing.Details, File: standing.File,
		Action: page + "/vouch", PageURL: page}
	if standing.FileExists {
		v.FileURL = repoBlobURL(rec.Namespace, rec.Name, rec.BaseBranch(), standing.File)
	}
	if standing.Source != "" {
		v.Source, v.SourceURL = standing.Source, "/"+standing.Source
	}
	if standing.Pending != "" {
		v.Pending, v.PendingURL, v.PendingWhat = standing.Pending, repoReviewURL(rec.Namespace, rec.Name, standing.Pending), "vouch"
	}
	// The review an action just opened, when it is not the pending vouch
	// (a denounce, a removal, or one automerge has not landed yet).
	if id := q.Get("vouch_opened"); reviewIDRe.MatchString(id) && v.Pending == "" {
		what := map[string]string{"vouch": "vouch", "denounce": "denounce", "remove": "removal"}[q.Get("vouch_did")]
		if what != "" {
			v.Pending, v.PendingURL, v.PendingWhat = id, repoReviewURL(rec.Namespace, rec.Name, id), what
		}
	}
	switch f := q.Get("vouch"); {
	case v.Pending != "" || v.Source != "":
	case f == "vouch" && v.Status != "vouched", f == "denounce" && v.Status != "denounced":
		v.Open = f
	}
	v.Error = q.Get("vouch_err")
	return v
}

// reviewVouchSelf is what a contributor without write sees about their own
// standing: denounced, on any review of the repo; unvouched, on their own
// lane when lane stacks need a vouch. Nil otherwise.
func (s *Server) reviewVouchSelf(ctx context.Context, rec *registry.Repo, branch string, viewer *users.User) *views.ReviewVouchSelf {
	if s.opts.Vouch == nil || rec == nil || viewer == nil || authz.CanWrite(viewer, rec) {
		return nil
	}
	standing, err := s.opts.Vouch.Standing(ctx, rec, viewer)
	if err != nil {
		log.WarnContext(ctx, "review vouch self", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	switch standing.Status {
	case "denounced":
		self := &views.ReviewVouchSelf{Denounced: true, Where: standing.File}
		if standing.FileExists {
			self.WhereURL = repoBlobURL(rec.Namespace, rec.Name, rec.BaseBranch(), standing.File)
		}
		if standing.Source != "" {
			self.Where, self.WhereURL = standing.Source, "/"+standing.Source
		}
		return self
	case "unvouched":
		st, err := refs.ParseStackKey(branch)
		if err != nil || !st.IsLane() || st.Lane != viewer.ULID || !standing.RequireLanes || standing.Pending != "" {
			return nil
		}
		return &views.ReviewVouchSelf{Request: standing.Request, RequestURL: standing.RequestURL}
	}
	return nil
}

// handleReviewVouch serves POST /{ns}/{name}/reviews/{reviewId}/vouch: a
// writer vouches for or denounces the review's lane author, from the
// review page.
func (s *Server) handleReviewVouch(w http.ResponseWriter, r *http.Request) {
	ns, name, reviewID := chi.URLParam(r, "ns"), chi.URLParam(r, "name"), chi.URLParam(r, "reviewId")
	user, _, ok := s.requireReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found || user == nil || !reviewid.Valid(reviewID) || s.opts.Vouch == nil || r.ParseForm() != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !authz.CanWrite(user, rec) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	target := "/" + ns + "/" + name + "/reviews/" + url.PathEscape(reviewID)
	q := url.Values{}
	record, err := s.opts.Reviews.Review(r.Context(), rec.RepoID(), reviewID)
	var author *users.User
	if err == nil {
		if st, perr := refs.ParseStackKey(record.Review.BranchName); perr == nil && st.IsLane() {
			author, _ = s.opts.Users.ByULID(r.Context(), st.Lane)
		}
	}
	switch {
	case err != nil:
		log.WarnContext(r.Context(), "review vouch: load review", "repo", ns+"/"+name, "review", reviewID, "err", err)
		q.Set("vouch_err", "Something went wrong. Try again.")
	case author == nil:
		q.Set("vouch_err", "This review is not in a contributor's lane.")
	default:
		id, err := s.opts.Vouch.Act(r.Context(), rec, user, author.Handle, r.FormValue("action"), r.FormValue("reason"), true)
		if out := vouchOutcome(r.Context(), rec, id, err); out.Get("opened") != "" {
			q.Set("vouch_opened", out.Get("opened"))
			q.Set("vouch_did", r.FormValue("action"))
		} else {
			q.Set("vouch_err", out.Get("vouch_err"))
		}
	}
	target += "?" + q.Encode()
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
