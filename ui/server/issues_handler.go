package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// issuePageDeps is what the issues pages read from the server.
func (s *Server) issuePageDeps() issuePageDeps {
	return issuePageDeps{Trackers: s.opts.IssueTrackers, Stacks: s.opts.IssueStacks, Now: time.Now(), TagChoices: s.issueTagChoices,
		FilterChoices: s.issueFilterChoices, Avatars: s.issueAvatars, PublicURL: s.opts.PublicURL,
		History: s.issueHistory, People: s.issuePeople, Subscribed: s.issueSubscribed}
}

// issuePageDepsFor is issuePageDeps for viewer on rec: it also evaluates
// the open stacks that name the page's issues, as /stacks does for them.
func (s *Server) issuePageDepsFor(viewer *users.User, rec *registry.Repo) issuePageDeps {
	d := s.issuePageDeps()
	d.StackRows = func(ctx context.Context, branches []string) map[string]views.StacksRow {
		return s.issueStackRows(ctx, viewer, *rec, branches)
	}
	return d
}

// issueAvatars is the picture of each account among handles, by
// lower-cased handle.
func (s *Server) issueAvatars(ctx context.Context, handles []string) map[string]string {
	out := map[string]string{}
	if s.opts.Users == nil {
		return out
	}
	for _, h := range handles {
		if u, ok := s.opts.Users.ByHandle(ctx, h); ok && u != nil {
			out[strings.ToLower(h)] = u.GitHubAvatarURL
		}
	}
	return out
}

// issueViewerOf is the viewer as the issues pages judge them.
func issueViewerOf(u *users.User, rec *registry.Repo) issueViewer {
	v := issueViewer{CanWrite: authz.CanWrite(u, rec)}
	if u != nil {
		v.Handle, v.AvatarURL, v.ULID = u.Handle, u.GitHubAvatarURL, u.ULID
	}
	return v
}

// viewerSeesIssues reports whether viewer sees any issue tracker of rec.
func (s *Server) viewerSeesIssues(ctx context.Context, viewer *users.User, rec *registry.Repo) bool {
	if s.opts.IssueTrackers == nil || rec == nil {
		return false
	}
	srcs, err := visibleIssueSources(ctx, s.issuePageDeps(), *rec, issueViewerOf(viewer, rec))
	return err == nil && len(srcs) > 0
}

// hasIssues reports whether the viewer sees any issue tracker of rec: the
// Issues tab and its pages exist only then.
func (s *Server) hasIssues(r *http.Request, rec *registry.Repo, v issueViewer) bool {
	if s.opts.IssueTrackers == nil || rec == nil {
		return false
	}
	srcs, err := visibleIssueSources(r.Context(), s.issuePageDeps(), *rec, v)
	return err == nil && len(srcs) > 0
}

// handleIssuesList serves GET /{ns}/{name}/issues, the repo's issues from
// every tracker the viewer may see. It is gated by read access.
func (s *Server) handleIssuesList(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.opts.Repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	viewer := issueViewerOf(user, rec)
	if !s.hasIssues(r, rec, viewer) {
		s.renderNotFound(w, r)
		return
	}
	data, err := buildIssueListData(r.Context(), s.issuePageDepsFor(user, rec), *rec, csrf, r.URL.Query(), viewer)
	if err != nil {
		s.serverError(w, r, "load issues failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.IssuesList(data).Render(r.Context(), w)
}

// handleIssueDetail serves GET /{ns}/{name}/issues/{ref}, a single issue:
// I12, or a bare number for GitHub's #12 (issues.IssuePath).
func (s *Server) handleIssueDetail(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.opts.Repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if s.opts.IssueTrackers == nil {
		s.renderNotFound(w, r)
		return
	}
	data, err := buildIssueDetailData(r.Context(), s.issuePageDepsFor(user, rec), *rec, csrf, chi.URLParam(r, "ref"), issueViewerOf(user, rec))
	if errors.Is(err, errIssueNotFound) {
		s.renderNotFound(w, r)
		return
	}
	var down *issueSourceDownError
	if errors.As(err, &down) {
		http.Error(w, down.Label+" is unavailable. Try again in a moment.", http.StatusBadGateway)
		return
	}
	if err != nil {
		s.serverError(w, r, "load issue failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.IssueDetail(data).Render(r.Context(), w)
}
