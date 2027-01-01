package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The pages of a history rewrite (docs/design/2026-12-26-rewrite-landed-history.md).
// Applying one, and letting a removed file back in, happen only here: in a
// browser, by someone who signed in within the last few minutes. A token
// proves who made it, not who is using it.

const rewritesSection = "history-rewrites"

func repoRewritePath(rec *registry.Repo, id string) string {
	return repoSettingsPath(rec.Namespace, rec.Name) + "/rewrites/" + url.PathEscape(id)
}

// rewriteOwner admits a repo admin who signed in recently, and otherwise
// answers: a stale session goes to sign in again and comes back to page.
func (s *Server) rewriteOwner(w http.ResponseWriter, r *http.Request, page func(*registry.Repo) string) (*registry.Repo, *users.User, string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	rec, viewer, perms, csrf, ok := s.repoSettingsAccess(w, r)
	if !ok {
		return nil, nil, "", false
	}
	if s.opts.Rewrites == nil || !perms.ManageAccess {
		s.renderNotFound(w, r)
		return nil, nil, "", false
	}
	if _, sess, ok := s.currentSession(r); !ok || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		redirectTo(w, r, reauthURL(page(rec)))
		return nil, nil, "", false
	}
	return rec, viewer, csrf, true
}

// ownsRepo is whether viewer administers rec without being a site admin.
func ownsRepo(viewer *users.User, rec *registry.Repo) bool {
	plain := *viewer
	plain.IsAdmin = false
	return authz.CanAdmin(&plain, rec)
}

// repoRewrite is the request's rewrite, nil after it answered.
func (s *Server) repoRewrite(w http.ResponseWriter, r *http.Request, rec *registry.Repo) *gitserver.Rewrite {
	all, err := s.opts.Rewrites.ListRewrites(r.Context(), rec.RepoID())
	if err != nil {
		s.serverError(w, r, "read the repo's history rewrites", err)
		return nil
	}
	for i := range all {
		if all[i].ID == chi.URLParam(r, "id") {
			return &all[i]
		}
	}
	s.renderNotFound(w, r)
	return nil
}

func rewritePage(r *http.Request) func(*registry.Repo) string {
	return func(rec *registry.Repo) string { return repoRewritePath(rec, chi.URLParam(r, "id")) }
}

// handleRepoRewrite serves GET /{ns}/{name}/settings/rewrites/{id}.
func (s *Server) handleRepoRewrite(w http.ResponseWriter, r *http.Request) {
	rec, viewer, csrf, ok := s.rewriteOwner(w, r, rewritePage(r))
	if !ok {
		return
	}
	rw := s.repoRewrite(w, r, rec)
	if rw == nil {
		return
	}
	d := s.repoRewriteData(r.Context(), rec, *rw, time.Now())
	d.CSRF, d.NeedReason = csrf, !ownsRepo(viewer, rec)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoRewritePage(d).Render(r.Context(), w)
}

func (s *Server) repoRewriteData(ctx context.Context, rec *registry.Repo, rw gitserver.Rewrite, now time.Time) views.RepoRewriteData {
	by := func(ulid string, at time.Time) *views.RepoRewriteBy {
		if at.IsZero() {
			return nil
		}
		return &views.RepoRewriteBy{Handle: s.handleFor(ctx, ulid), At: settingsDate(at, now)}
	}
	d := views.RepoRewriteData{
		Namespace: rec.Namespace, Name: rec.Name, Base: repoRewritePath(rec, rw.ID), Report: rw.Report, Reason: rw.Reason,
		State: rewriteState(rw, now), Made: *by(rw.CreatedBy, rw.CreatedAt), Done: by(rw.AppliedBy, rw.AppliedAt), Undone: by(rw.UndoneBy, rw.UndoneAt),
		Waiting: rw.State == gitserver.RewriteVerified && !rewriteExpired(rw, now),
		Applied: rw.State == gitserver.RewriteSwitched || rw.State == gitserver.RewriteDone,
		Deletes: s.opts.StorageDeletes,
	}
	open := rw.State == gitserver.RewriteSwitched || rw.State == gitserver.RewriteUndoing
	if open || rw.State == gitserver.RewriteDone {
		for _, name := range gitserver.RewriteStepOrder {
			st, ran := rw.Steps[name]
			switch {
			case open && name == gitserver.RewriteStepGitHub && rw.Report.GitHub == nil && st.Error == "":
				continue // no mirror, so nothing to do there
			case !open && (!ran || st.SkippedBy == ""):
				continue // done, but one an operator gave up stays on record
			}
			d.Steps = append(d.Steps, rewriteStepView(name, st))
			d.CanRetry = d.CanRetry || open && !st.Finished()
			d.GitHubOpen = d.GitHubOpen || open && name == gitserver.RewriteStepGitHub && !st.Finished()
		}
	}
	d.OldFiles = oldFiles(rw, d, now)
	return d
}

// oldFiles says what becomes of the files the rewrite replaced.
func oldFiles(rw gitserver.Rewrite, d views.RepoRewriteData, now time.Time) string {
	switch {
	case d.Undone != nil:
		return "In use again."
	case !d.Waiting && !d.Applied:
		return "Never replaced."
	case !d.Deletes:
		return "No longer served. This server does not delete old files, so they stay in its storage."
	case d.Waiting:
		return "No longer served once you confirm, and deleted 7 days later."
	case rw.DeleteNow:
		return "No longer served. Deleted once every step is done."
	default:
		return "No longer served. Deleted after " + settingsDate(rw.AppliedAt.Add(gitserver.RewriteWait), now).Text + "."
	}
}

func rewriteExpired(rw gitserver.Rewrite, now time.Time) bool {
	return now.Sub(rw.CreatedAt) > gitserver.RewriteWait
}

func rewriteState(rw gitserver.Rewrite, now time.Time) views.RepoRewriteState {
	switch rw.State {
	case gitserver.RewriteVerified:
		if rewriteExpired(rw, now) {
			return views.RepoRewriteState{Label: "expired", Tone: views.ToneGray}
		}
		return views.RepoRewriteState{Label: "waiting", Tone: views.ToneAmber}
	case gitserver.RewriteSwitched, gitserver.RewriteUndoing:
		return views.RepoRewriteState{Label: "finishing", Tone: views.ToneBlue}
	case gitserver.RewriteDone:
		return views.RepoRewriteState{Label: "applied", Tone: views.ToneGreen}
	case gitserver.RewriteUndone:
		return views.RepoRewriteState{Label: "undone", Tone: views.ToneGray}
	default:
		return views.RepoRewriteState{Label: "discarded", Tone: views.ToneGray}
	}
}

var rewriteStepLabels = map[string]string{
	gitserver.RewriteStepMarker: "Old history closed off in storage",
	gitserver.RewriteStepApp:    "Pages and checks updated",
	gitserver.RewriteStepGitHub: "GitHub updated",
	gitserver.RewriteStepFiles:  "Old files released",
}

func rewriteStepView(name string, st gitserver.RewriteStep) views.RepoRewriteStep {
	v := views.RepoRewriteStep{Key: name, Label: rewriteStepLabels[name], State: views.RepoRewriteState{Label: "waiting", Tone: views.ToneGray}}
	switch {
	case st.SkippedBy != "":
		v.State.Label = "skipped"
	case st.Finished():
		v.State = views.RepoRewriteState{Label: "done", Tone: views.ToneGreen}
	case st.Error != "":
		v.State, v.Error = views.RepoRewriteState{Label: "retrying", Tone: views.ToneAmber}, st.Error
	}
	return v
}

// rewriteRefused answers a confirm form with why it was refused.
func (s *Server) rewriteRefused(w http.ResponseWriter, r *http.Request, msg string, items ...string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoRewriteError(msg, items).Render(r.Context(), w)
}

// rewriteFailed is rewriteRefused for an error of the git side.
func (s *Server) rewriteFailed(w http.ResponseWriter, r *http.Request, rec *registry.Repo, what string, err error) {
	var refused *gitserver.RewriteRefusal
	switch {
	case errors.As(err, &refused):
		s.rewriteRefused(w, r, sentence(refused.Message), refused.Items...)
	case errors.Is(err, gitserver.ErrRepoBusy):
		s.rewriteRefused(w, r, "A push to this repository has not finished. Try again in a moment.")
	default:
		log.ErrorContext(r.Context(), "ui history rewrite", "op", what, "repo", rec.QualifiedName(), "err", err)
		s.rewriteRefused(w, r, "That did not work. Reload the page to see where the rewrite stands.")
	}
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
}

// rewriteConfirmed checks the form's typed repo name.
func (s *Server) rewriteConfirmed(w http.ResponseWriter, r *http.Request, rec *registry.Repo) bool {
	if strings.TrimSpace(r.FormValue("confirm")) == rec.QualifiedName() {
		return true
	}
	s.rewriteRefused(w, r, "Type "+rec.QualifiedName()+" to confirm.")
	return false
}

// handleRepoRewriteApply serves POST .../settings/rewrites/{id}/apply.
func (s *Server) handleRepoRewriteApply(w http.ResponseWriter, r *http.Request) {
	rec, viewer, _, ok := s.rewriteOwner(w, r, rewritePage(r))
	if !ok || !s.rewriteConfirmed(w, r, rec) {
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if reason == "" && !ownsRepo(viewer, rec) {
		s.rewriteRefused(w, r, "Say why. You do not own this repository.")
		return
	}
	id := chi.URLParam(r, "id")
	// A browser that goes away does not stop it halfway.
	_, err := s.opts.Rewrites.ApplyRewrite(context.WithoutCancel(r.Context()), gitserver.ApplyRewriteRequest{
		Repo: rec.RepoID(), ID: id, ActorULID: viewer.ULID, Reason: reason, DeleteNow: r.FormValue("delete_now") != "" && s.opts.StorageDeletes,
	})
	if err != nil {
		s.rewriteFailed(w, r, rec, "apply", err)
		return
	}
	redirectTo(w, r, repoRewritePath(rec, id))
}

// handleRepoRewriteCancel serves POST .../settings/rewrites/{id}/cancel.
func (s *Server) handleRepoRewriteCancel(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.Rewrites == nil {
		s.renderNotFound(w, r)
		return
	}
	var gone *gitserver.RewriteRefusal
	if err := s.opts.Rewrites.CancelRewrite(r.Context(), rec.RepoID(), chi.URLParam(r, "id")); err != nil && !errors.As(err, &gone) {
		s.serverError(w, r, "discard the history rewrite", err)
		return
	}
	redirectTo(w, r, repoRewritePath(rec, chi.URLParam(r, "id")))
}

// handleRepoRewriteRetry serves POST .../settings/rewrites/{id}/retry.
func (s *Server) handleRepoRewriteRetry(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.Rewrites == nil {
		s.renderNotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := s.opts.Rewrites.ResumeRewrite(r.Context(), gitserver.ResumeRewriteRequest{Repo: rec.RepoID(), ID: id, Background: true}); err != nil {
		s.serverError(w, r, "retry the history rewrite", err)
		return
	}
	redirectTo(w, r, repoRewritePath(rec, id))
}

func removedFilePath(rec *registry.Repo) string {
	return repoSettingsPath(rec.Namespace, rec.Name) + "/removed-file"
}

// handleRepoRemovedFile serves GET /{ns}/{name}/settings/removed-file, the
// form that lets a file a rewrite removed back in.
func (s *Server) handleRepoRemovedFile(w http.ResponseWriter, r *http.Request) {
	rec, _, csrf, ok := s.rewriteOwner(w, r, removedFilePath)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoRemovedFilePage(views.RepoRemovedFileData{Namespace: rec.Namespace, Name: rec.Name, CSRF: csrf,
		Action: removedFilePath(rec)}).Render(r.Context(), w)
}

// handleRepoRemovedFileAllow serves the form's POST.
func (s *Server) handleRepoRemovedFileAllow(w http.ResponseWriter, r *http.Request) {
	rec, viewer, _, ok := s.rewriteOwner(w, r, removedFilePath)
	if !ok || !s.rewriteConfirmed(w, r, rec) {
		return
	}
	file := strings.ToLower(strings.TrimSpace(r.FormValue("file")))
	if err := s.opts.Rewrites.AllowRemovedFile(r.Context(), rec.RepoID(), file, viewer.ULID); err != nil {
		s.rewriteFailed(w, r, rec, "allow a file", err)
		return
	}
	if s.opts.Audit != nil {
		s.opts.Audit(r.Context(), viewer.ULID, "repo.allow_removed_file", "repo", rec.ID, map[string]any{"file": file})
	}
	redirectTo(w, r, repoSettingsPath(rec.Namespace, rec.Name)+"?file_allowed=1#"+rewritesSection)
}

// repoSettingsRewrites is the settings page's list, nil for a repo with no
// rewrite worth a line: discarded ones are not.
func (s *Server) repoSettingsRewrites(ctx context.Context, rec *registry.Repo, q url.Values) *views.RepoSettingsRewrites {
	if s.opts.Rewrites == nil {
		return nil
	}
	all, err := s.opts.Rewrites.ListRewrites(ctx, rec.RepoID())
	if err != nil {
		log.WarnContext(ctx, "repo settings: read the history rewrites", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	now := time.Now()
	out := &views.RepoSettingsRewrites{}
	for _, rw := range all {
		if rw.State == gitserver.RewriteCancelled || rw.State == gitserver.RewriteVerified && rewriteExpired(rw, now) {
			continue
		}
		at, by := rw.CreatedAt, rw.CreatedBy
		if !rw.AppliedAt.IsZero() {
			at, by = rw.AppliedAt, rw.AppliedBy
		}
		out.Rows = append(out.Rows, views.RepoSettingsRewrite{URL: repoRewritePath(rec, rw.ID), State: rewriteState(rw, now),
			Commits: rw.Report.Rewritten, By: views.RepoRewriteBy{Handle: s.handleFor(ctx, by), At: settingsDate(at, now)}})
		if rw.State == gitserver.RewriteSwitched || rw.State == gitserver.RewriteDone {
			out.AllowURL = removedFilePath(rec)
		}
	}
	if len(out.Rows) == 0 {
		return nil
	}
	if q.Get("file_allowed") != "" {
		out.Notice = "The file can be pushed again."
	}
	return out
}

// rewritesRailItem is the section's rail line: the newest rewrite's state.
func rewritesRailItem(d *views.RepoSettingsRewrites) views.SettingsRailItem {
	st := d.Rows[0].State
	return views.SettingsRailItem{Key: rewritesSection, Label: "History rewrites", Status: strings.ToUpper(st.Label[:1]) + st.Label[1:], Tone: st.Tone}
}

// reviewRewritten is the notice on a patchset whose own diff the rewrite id
// changed, nil for "". A failed read still says so, without who and when.
func (s *Server) reviewRewritten(ctx context.Context, ns, name, id string) *views.ReviewRewritten {
	if id == "" || s.opts.Rewrites == nil {
		return nil
	}
	out := &views.ReviewRewritten{By: "An owner"}
	all, err := s.opts.Rewrites.ListRewrites(ctx, s.repoID(ctx, ns, name))
	if err != nil {
		log.WarnContext(ctx, "ui review rewritten", "repo", ns+"/"+name, "rewrite", id, "err", err)
		return out
	}
	for _, rw := range all {
		if rw.ID == id {
			out.By = s.handleFor(ctx, rw.AppliedBy)
			out.When, out.WhenTitle, out.At = historyStamp(rw.AppliedAt)
		}
	}
	return out
}
