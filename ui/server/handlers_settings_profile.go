package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Profile section of /settings: the mode the viewer's profile
// contribution chart opens on for everyone (activity.Recorder.ChartMode).
// One POST saves a choice and answers with the section fragment plus its
// rail entry out of band, like the Queue section.

// settingsProfileData builds the Profile section for user; ok is false
// when the chart is not wired or the stored mode cannot be read, and the
// section is left off the page.
func (s *Server) settingsProfileData(ctx context.Context, user *users.User) (views.SettingsProfileData, bool) {
	if s.opts.Activity == nil {
		return views.SettingsProfileData{}, false
	}
	mode, err := s.opts.Activity.ChartMode(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings profile", "err", err)
		return views.SettingsProfileData{}, false
	}
	d := views.SettingsProfileData{ChartMode: mode}
	d.Rail = profileRailItem(d)
	return d, true
}

// handleSettingsProfile serves POST /settings/profile: the radio group
// saves as soon as it changes. An unknown mode is refused with the section
// showing the stored choice and an error.
func (s *Server) handleSettingsProfile(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.Activity == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	err := s.opts.Activity.SetChartMode(ctx, user.ULID, r.FormValue("mode"))
	if err != nil && !errors.Is(err, activity.ErrInvalidMode) {
		log.ErrorContext(ctx, "ui settings profile", "err", err)
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#profile", http.StatusSeeOther)
		return
	}
	d, _ := s.settingsProfileData(ctx, user)
	d.Saved, d.SaveFailed = err == nil, err != nil
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsProfileFragment(d).Render(ctx, w)
}
