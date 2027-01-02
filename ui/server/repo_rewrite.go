package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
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

func rewritePage(r *http.Request) func(*registry.Repo) string {
	return func(rec *registry.Repo) string { return repoRewritePath(rec, chi.URLParam(r, "id")) }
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
		Repo: rec.RepoID(), ID: id, ActorULID: viewer.ULID, Reason: reason, DeleteNow: r.FormValue("delete_now") != "" && s.opts.StorageDeletes, Background: true,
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

// removedFiles are the ids of the files the request asks to let back in, at
// most gitserver.AllowFilesMax of them.
func removedFiles(r *http.Request) []string {
	_ = r.ParseForm()
	var out []string
	for _, id := range r.Form["file"] {
		id = strings.ToLower(strings.TrimSpace(id))
		if store.ValidSHA(id) && !slices.Contains(out, id) && len(out) < gitserver.AllowFilesMax {
			out = append(out, id)
		}
	}
	return out
}

// handleRepoRemovedFiles serves GET /{ns}/{name}/settings/removed-file?file=,
// the form that lets files a rewrite removed back in. A refused push prints
// its address. Files that are back in already lead to their rewrite's page,
// which lists them.
func (s *Server) handleRepoRemovedFiles(w http.ResponseWriter, r *http.Request) {
	ids := removedFiles(r)
	if _, _, authed := s.currentUser(r); !authed {
		redirectTo(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()))
		return
	}
	rec, _, csrf, ok := s.rewriteOwner(w, r, allowFilesPage(ids))
	if !ok {
		return
	}
	files, err := s.opts.Rewrites.RemovedFiles(r.Context(), rec.RepoID(), ids)
	if err != nil {
		s.serverError(w, r, "read the files a history rewrite removed", err)
		return
	}
	d := views.RepoRemovedFilesData{Namespace: rec.Namespace, Name: rec.Name, CSRF: csrf, Action: repoSettingsPath(rec.Namespace, rec.Name) + "/removed-file"}
	for _, f := range files {
		if f.AllowedAt.IsZero() {
			d.Files = append(d.Files, views.RepoRemovedFile{ID: f.ID, Path: f.Path})
		}
	}
	switch {
	case len(files) == 0:
		s.renderNotFound(w, r)
	case len(d.Files) == 0:
		redirectTo(w, r, repoRewritePath(rec, files[0].RewriteID))
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.RepoRemovedFilesPage(d).Render(r.Context(), w)
	}
}

func allowFilesPage(ids []string) func(*registry.Repo) string {
	return func(rec *registry.Repo) string { return gitserver.AllowFilesPath(rec.RepoID(), ids) }
}

// handleRepoRemovedFilesAllow serves the form's POST.
func (s *Server) handleRepoRemovedFilesAllow(w http.ResponseWriter, r *http.Request) {
	ids := removedFiles(r)
	rec, viewer, _, ok := s.rewriteOwner(w, r, allowFilesPage(ids))
	if !ok || !s.rewriteConfirmed(w, r, rec) {
		return
	}
	if err := s.opts.Rewrites.AllowRemovedFiles(r.Context(), rec.RepoID(), ids, viewer.ULID); err != nil {
		s.rewriteFailed(w, r, rec, "allow files", err)
		return
	}
	if s.opts.Audit != nil {
		s.opts.Audit(r.Context(), viewer.ULID, "repo.allow_removed_file", "repo", rec.ID, map[string]any{"files": ids})
	}
	to := repoSettingsPath(rec.Namespace, rec.Name) + "#" + rewritesSection
	if files, err := s.opts.Rewrites.RemovedFiles(r.Context(), rec.RepoID(), ids); err == nil && len(files) > 0 {
		to = repoRewritePath(rec, files[0].RewriteID)
	}
	redirectTo(w, r, to)
}

// repoSettingsRewrites is the settings page's list, nil for a repo with no
// rewrite worth a line: discarded ones are not.
func (s *Server) repoSettingsRewrites(ctx context.Context, rec *registry.Repo) *views.RepoSettingsRewrites {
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
	}
	if len(out.Rows) == 0 {
		return nil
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
