package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Commit identity section of /settings (docs/design/2026-11-01-sign-in.md,
// "Commit identity"): the name and email the commits GitStack writes for
// the viewer are authored as (users.CommitIdentity). The email is one of
// users.CommitEmailChoices, never a typed address. Changing the email
// needs a recent sign-in (sessions.RecentAuth); a session without one goes
// through /login/reauth and comes back with the form as it was sent, to
// save again. The name needs none.

// commitSection is the section's key: its anchor and rail entry.
const commitSection = "commit-identity"

// noreplyHost is the host of the viewer's GitStack noreply address.
func (s *Server) noreplyHost() string {
	if s.opts.NoreplyHost == "" {
		return "localhost"
	}
	return s.opts.NoreplyHost
}

// commitDefaultName is the name the viewer's commits carry when they chose
// none: their display name, else their handle.
func commitDefaultName(u *users.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Handle
}

// settingsCommitData builds the section for user. q is the page's query:
// ?commit_name= and ?commit_email= are the form as it was sent before a
// re-authentication, shown again unsaved. A failed read of the viewer's
// emails is ok false: the page leaves the section off.
func (s *Server) settingsCommitData(ctx context.Context, user *users.User, q url.Values) (views.SettingsCommitData, bool) {
	verified, err := users.CommitEmails(ctx, s.opts.Users, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings commit identity", "err", err)
		return views.SettingsCommitData{}, false
	}
	host := s.noreplyHost()
	_, email := users.CommitIdentity(user, verified, host)
	d := views.SettingsCommitData{Name: user.CommitName, DefaultName: commitDefaultName(user), Email: email}
	choices := users.CommitEmailChoices(user, verified, host)
	for _, c := range choices {
		d.Choices = append(d.Choices, views.SettingsCommitChoice{Address: c, Kind: commitEmailKind(user, c)})
	}
	if q.Has("commit_email") {
		if name, err := users.CleanCommitName(q.Get("commit_name")); err == nil {
			d.Name = name
		}
		if e := users.NormalizeEmail(q.Get("commit_email")); slices.Contains(choices, e) {
			d.Email = e
		}
	}
	d.Rail = commitRailItem(d)
	return d, true
}

// commitEmailKind names what a commit email choice is, for its tag.
func commitEmailKind(u *users.User, email string) string {
	if email == users.NormalizeEmail(u.GitHubNoreply()) {
		return views.CommitKindGitHub
	}
	if _, ok := users.GitStackNoreplyHandle(email); ok {
		return views.CommitKindGitStack
	}
	return views.CommitKindVerified
}

// handleSettingsCommitIdentity serves POST /settings/commit-identity: the
// section's Save. The name is cleaned (users.CleanCommitName) and the
// email must be one of the viewer's choices. Either one equal to the
// default is stored as the default, so it follows a later change (a
// display name, a GitHub connect). A new email from a session that has not
// signed in recently goes to re-authenticate first.
func (s *Server) handleSettingsCommitIdentity(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	ctx := r.Context()
	host := s.noreplyHost()
	code := ""
	verified, err := users.CommitEmails(ctx, s.opts.Users, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings commit identity", "err", err)
		code = "save_failed"
	}
	name, nameErr := users.CleanCommitName(r.PostFormValue("name"))
	email := users.NormalizeEmail(r.PostFormValue("email"))
	_, current := users.CommitIdentity(user, verified, host)
	switch {
	case code != "":
	case nameErr != nil:
		code = "invalid_name"
	case !slices.Contains(users.CommitEmailChoices(user, verified, host), email):
		code = "invalid_email"
	case email != current && !sess.AuthedWithin(time.Now(), sessions.RecentAuth):
		back := url.Values{"commit_name": {name}, "commit_email": {email}}
		redirectTo(w, r, reauthURL("/settings?"+back.Encode()+"#"+commitSection))
		return
	default:
		storedName, storedEmail := name, email
		if storedName == commitDefaultName(user) {
			storedName = ""
		}
		if storedEmail == users.DefaultCommitEmail(user, host) {
			storedEmail = ""
		}
		switch err := s.opts.Users.SetCommitIdentity(ctx, user.ULID, storedName, storedEmail); {
		case errors.Is(err, users.ErrCommitName):
			code = "invalid_name"
		case err != nil:
			log.ErrorContext(ctx, "ui settings commit identity: save", "err", err)
			code = "save_failed"
		default:
			if email != current && s.opts.Audit != nil {
				s.opts.Audit(ctx, user.ULID, "auth.commit_email", "user", user.ULID, map[string]any{
					"email": email, "default": storedEmail == "",
				})
			}
			saved := *user
			saved.CommitName, saved.CommitEmail = storedName, storedEmail
			user = &saved
		}
	}
	if !isHTMX(r) {
		target := "/settings"
		if code != "" {
			target += "?commit_err=" + code
		}
		http.Redirect(w, r, target+"#"+commitSection, http.StatusSeeOther)
		return
	}
	d, ok := s.settingsCommitData(ctx, user, url.Values{})
	if !ok {
		s.serverError(w, r, "commit identity", errors.New("emails unavailable"))
		return
	}
	if code != "" {
		// The form as it was sent, with why it was not saved.
		d.Name = r.PostFormValue("name")
		d.Error = commitErrMessage(code)
	} else {
		d.Saved = true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsCommitFragment(d).Render(ctx, w)
}

// commitErrMessage is the section's error line for a refused save (the
// page's ?commit_err=), "" for an unknown code.
func commitErrMessage(code string) string {
	switch code {
	case "invalid_name":
		return "Use a name of up to 100 characters, without < or >."
	case "invalid_email":
		return "Pick one of the listed emails."
	case "save_failed":
		return "Couldn't save that change. Try again."
	}
	return ""
}
