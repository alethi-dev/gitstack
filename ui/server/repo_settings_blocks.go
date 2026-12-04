package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// RepoModeration is what the repo settings page's Blocked section needs
// from the JSON API's moderation (httpapi.Server's BlockUser, UnblockUser
// and BlockedUsers, adapted in the httpserver node).
type RepoModeration interface {
	// Blocked lists the users blocked on rec, oldest first.
	Blocked(ctx context.Context, rec *registry.Repo) ([]views.RepoSettingsBlocked, error)
	// Block blocks handle on rec for actor and drops their lanes there.
	// It refuses ErrBlockUnknownUser and ErrCannotBlock.
	Block(ctx context.Context, rec *registry.Repo, actor *users.User, handle string) error
	// Unblock lifts handle's block on rec.
	Unblock(ctx context.Context, rec *registry.Repo, handle string) error
}

// Refusals a RepoModeration answers with, which the Blocked section words.
var (
	ErrBlockUnknownUser = errors.New("unknown user")
	ErrCannotBlock      = errors.New("cannot block")
)

// blockedSection is the ?section= value and anchor of the Blocked
// section, which routes a block's refusal there.
const blockedSection = "blocked"

// fillRepoBlocked adds the Blocked section to a public repo's settings
// for a viewer who manages access. Best-effort: a read failure leaves it
// out.
func (s *Server) fillRepoBlocked(ctx context.Context, data *views.RepoSettingsData, rec *registry.Repo, q url.Values) {
	if s.opts.Moderation == nil || rec.Visibility != registry.VisibilityPublic || !data.CanManageAccess {
		return
	}
	list, err := s.opts.Moderation.Blocked(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings blocked users", "repo", rec.QualifiedName(), "err", err)
		return
	}
	for i := range list {
		if u, found := s.opts.Users.ByHandle(ctx, list[i].Handle); found {
			list[i].AvatarURL = u.GitHubAvatarURL
		}
	}
	b := &views.RepoSettingsBlocks{Users: list}
	if q.Get("section") == blockedSection {
		b.Error = blockErrMessage(q.Get("err"))
		b.Notice = q.Get("blocked")
		if u := q.Get("unblocked"); u != "" {
			b.Notice, b.Unblocked = u, true
		}
	}
	data.Blocks = b
}

func blockErrMessage(code string) string {
	switch code {
	case "":
		return ""
	case "user_not_found":
		return "No GitStack user with that handle."
	case "cannot_block":
		return "You cannot block yourself or someone with write access. Remove their access first."
	default:
		return "Something went wrong. Try again."
	}
}

// handleRepoBlock serves POST /{ns}/{name}/settings/blocks: block a user
// by handle.
func (s *Server) handleRepoBlock(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.Moderation == nil || r.ParseForm() != nil {
		s.redirectBlocked(w, r, rec, url.Values{"err": {"bad_form"}})
		return
	}
	handle := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(r.FormValue("handle"))), "@")
	err := s.opts.Moderation.Block(r.Context(), rec, viewer, handle)
	switch {
	case errors.Is(err, ErrBlockUnknownUser):
		s.redirectBlocked(w, r, rec, url.Values{"err": {"user_not_found"}})
	case errors.Is(err, ErrCannotBlock):
		s.redirectBlocked(w, r, rec, url.Values{"err": {"cannot_block"}})
	case err != nil:
		log.WarnContext(r.Context(), "repo settings block", "repo", rec.QualifiedName(), "err", err)
		s.redirectBlocked(w, r, rec, url.Values{"err": {"failed"}})
	default:
		s.redirectBlocked(w, r, rec, url.Values{"blocked": {handle}})
	}
}

// handleRepoUnblock serves POST /{ns}/{name}/settings/blocks/{handle}/unblock.
func (s *Server) handleRepoUnblock(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	if s.opts.Moderation == nil {
		s.redirectBlocked(w, r, rec, url.Values{"err": {"failed"}})
		return
	}
	if err := s.opts.Moderation.Unblock(r.Context(), rec, handle); err != nil {
		log.WarnContext(r.Context(), "repo settings unblock", "repo", rec.QualifiedName(), "err", err)
		s.redirectBlocked(w, r, rec, url.Values{"err": {"failed"}})
		return
	}
	s.redirectBlocked(w, r, rec, url.Values{"unblocked": {handle}})
}

func (s *Server) redirectBlocked(w http.ResponseWriter, r *http.Request, rec *registry.Repo, q url.Values) {
	q.Set("section", blockedSection)
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), blockedSection)
}
