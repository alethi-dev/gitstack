package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The muted repositories card in the Queue section of /settings
// (queue_mutes.go says what a mute does).

// settingsQueueMutes builds the muted repositories card from the repos the
// queue walks for user (dashboardWorkRepos), split into the muted ones and
// the rest. A muted repo they no longer work in is not named. An archived
// repo is not offered: it is out of every queue already.
func (s *Server) settingsQueueMutes(ctx context.Context, user *users.User) *views.SettingsQueueMutes {
	if s.opts.QueueMutes == nil {
		return nil
	}
	muted := s.queueMutedRepos(ctx, user)
	all := s.sortedHydratedRepos(ctx)
	d := &views.SettingsQueueMutes{}
	for _, rec := range dashboardWorkRepos(all, user, s.dashboardNamespaces(ctx, user), s.contributedRepos(ctx, all, user)) {
		repo := views.SettingsQueueRepo{ID: rec.ID, Name: rec.QualifiedName()}
		switch {
		case muted[rec.ID]:
			d.Muted = append(d.Muted, repo)
		case !rec.Archived():
			d.Others = append(d.Others, repo)
		}
	}
	return d
}

// handleSettingsQueueMute serves POST /settings/queue/mute: form field repo
// is the id of a repo the card offers. Any other id is refused as a failed
// save, so the answer never says whether a repo exists.
func (s *Server) handleSettingsQueueMute(w http.ResponseWriter, r *http.Request) {
	s.changeQueueMute(w, r, func(user *users.User, id string) (bool, error) {
		offered := slices.ContainsFunc(s.settingsQueueMutes(r.Context(), user).Others, func(o views.SettingsQueueRepo) bool { return o.ID == id })
		if !offered {
			return false, nil
		}
		return true, s.opts.QueueMutes.Mute(r.Context(), user.ULID, id)
	})
}

// handleSettingsQueueUnmute serves POST /settings/queue/unmute, the same
// way.
func (s *Server) handleSettingsQueueUnmute(w http.ResponseWriter, r *http.Request) {
	s.changeQueueMute(w, r, func(user *users.User, id string) (bool, error) {
		return true, s.opts.QueueMutes.Unmute(r.Context(), user.ULID, id)
	})
}

// changeQueueMute runs one change for the signed-in user and answers with
// the Queue section. change reports whether it took the repo at all. A
// saved change drops the viewer's cached queue, so the top bar's badge
// follows it on the next page.
func (s *Server) changeQueueMute(w http.ResponseWriter, r *http.Request, change func(user *users.User, id string) (bool, error)) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.QueueMutes == nil {
		s.renderNotFound(w, r)
		return
	}
	took, err := change(user, r.FormValue("repo"))
	if err != nil {
		log.ErrorContext(r.Context(), "ui settings queue mute", "err", err)
	}
	saved := took && err == nil
	if saved {
		s.navQueue.drop(user.ULID)
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#queue", http.StatusSeeOther)
		return
	}
	d := s.settingsQueueData(r.Context(), user)
	d.Mutes.Failed = !saved
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsQueueFragment(d).Render(r.Context(), w)
}
