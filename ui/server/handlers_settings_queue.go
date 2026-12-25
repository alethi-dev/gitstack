package server

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Queue section of /settings: how long a review imported from a GitHub
// pull request stays in the viewer's queue (users.PRQueueMode, decided in
// dashboard_queue_github.go), and the repos they keep out of it
// (queue_mutes.go). Each POST saves one change and answers with the section
// fragment plus its rail entry out of band.

// settingsQueueOptions is the section's copy, one entry per mode in
// users.PRQueueModes order.
var settingsQueueOptions = []views.SettingsQueueOption{
	{
		Value: string(users.PRQueueUntilApproved), Label: "Until I approve",
		Help: "Once you're asked to review a PR or have reviewed it, it stays until you approve it here or on GitHub.",
	},
	{
		Value: string(users.PRQueueAuthorResponds), Label: "When the author responds",
		Help: "After you review, it leaves your queue and comes back when the author pushes or comments.",
	},
	{
		Value: string(users.PRQueueWhileRequested), Label: "Only while requested",
		Help: "It stays only while GitHub lists you as a requested reviewer.",
	},
}

// settingsQueueData builds the Queue section for user.
func (s *Server) settingsQueueData(ctx context.Context, user *users.User) views.SettingsQueueData {
	d := views.SettingsQueueData{Mode: string(user.PRQueue()), Options: settingsQueueOptions, Mutes: s.settingsQueueMutes(ctx, user)}
	d.Rail = queueRailItem(d)
	return d
}

// handleSettingsQueue serves POST /settings/queue: the radio group saves as
// soon as it changes. An unknown mode is refused with the section showing
// the stored choice and an error. A saved change drops the viewer's cached
// queue so the top-bar badge follows it on the next evaluation instead of
// up to navQueueTTL later.
func (s *Server) handleSettingsQueue(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	mode := users.PRQueueMode(r.FormValue("mode"))
	saved, failed := false, false
	switch {
	case !mode.Valid():
		failed = true
	default:
		if err := s.opts.Users.SetGitHubPRQueue(r.Context(), user.ULID, mode); err != nil {
			log.ErrorContext(r.Context(), "ui settings queue", "err", err)
			failed = true
		} else {
			user.GitHubPRQueue = string(mode)
			s.navQueue.drop(user.ULID)
			saved = true
		}
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#queue", http.StatusSeeOther)
		return
	}
	d := s.settingsQueueData(r.Context(), user)
	d.Saved, d.SaveFailed = saved, failed
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsQueueFragment(d).Render(r.Context(), w)
}
