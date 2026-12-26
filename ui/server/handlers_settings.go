package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleSettings renders GET /settings: every personal settings area on one
// page, each section under its own #anchor, with a status rail beside them
// (settings_rail.go). Cookie-only posture like every other HTML route:
// anonymous callers go to /login and come back here.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/settings"), http.StatusFound)
		return
	}
	d := s.settingsPageData(r.Context(), user, csrf, time.Now(), r.URL.Query())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsPage(d, csrf).Render(r.Context(), w)
}

// settingsPageData assembles the whole page: each section's data, and the
// rail line computed from it. q is the page's query: ?err= is a notice the
// Account or the billing section shows, ?sign_in_err= the Sign-in methods
// section's, ?remove= the sign-in method whose removal confirm opens
// (with its device box ticked for ?devices=1), ?commit_err= the Commit
// identity section's, ?commit_name= and ?commit_email= that section's
// form as sent before a re-authentication, and ?token_repo= the repo the
// Tokens form starts on.
//
// A section whose data cannot be read is left off the page (and the rail)
// rather than shown half-empty; the failure is logged.
func (s *Server) settingsPageData(ctx context.Context, user *users.User, csrf string, now time.Time, q url.Values) views.SettingsPageData {
	errCode := q.Get("err")
	d := views.SettingsPageData{
		Handle:    user.Handle,
		AvatarURL: user.GitHubAvatarURL,
		OrgLinks:  s.settingsOrgLinks(ctx, user),
		Account:   s.settingsAccountData(ctx, user, errCode),
		Queue:     s.settingsQueueData(ctx, user),
		Devices:   s.settingsDevicesData(ctx, user, now),
	}
	d.Account.Contact = s.settingsContactPageData(ctx, user, q)
	d.Rail = append(d.Rail, accountRailItem(d.Account))
	if si, ok := s.settingsSignInData(ctx, user, now, q.Get("remove"), csrf); ok {
		si.Error = signInErrMessage(q.Get("sign_in_err"), user.GitHubLogin, s.oidcLabel())
		if name, err := users.CleanIdentityName(q.Get("passkey_name")); err == nil {
			// Add passkey's name, typed before a re-authentication.
			si.PasskeyName = name
		}
		for i := range si.Rows {
			si.Rows[i].DevicesChecked = si.Rows[i].Confirm && q.Get("devices") == "1"
		}
		d.SignIn = si
		d.Rail = append(d.Rail, si.Rail)
	}
	if c, ok := s.settingsCommitData(ctx, user, q); ok {
		if msg := commitErrMessage(q.Get("commit_err")); msg != "" {
			c.Error = msg
		}
		d.Commit = c
		d.Rail = append(d.Rail, c.Rail)
	}
	if p, ok := s.settingsProfileData(ctx, user); ok {
		d.Profile = p
		d.Rail = append(d.Rail, p.Rail)
	}
	d.Rail = append(d.Rail, d.Queue.Rail, d.Devices.Rail)
	if tk, ok := s.settingsTokensData(ctx, user, now); ok {
		// ?token_repo= picks the form's repo: the repo settings page's
		// Make a token link.
		if repo := q.Get("token_repo"); slices.Contains(tk.Repos, repo) {
			tk.Form.Repo = repo
		}
		d.Tokens = tk
		d.Rail = append(d.Rail, tk.Rail)
	}
	if s.opts.Invites != nil {
		inv, err := s.settingsInvitesData(ctx, user, now)
		if err != nil {
			log.ErrorContext(ctx, "ui settings invites", "err", err)
		} else {
			d.Invites = inv
			d.Rail = append(d.Rail, inv.Rail)
		}
	}
	d.Billing = s.settingsBillingData(ctx, user, now, errCode)
	d.Feedback = s.settingsFeedbackData(ctx, user, now)
	d.Rail = append(d.Rail, d.Billing.Rail, d.Feedback.Rail)
	return d
}

// settingsAccountData is the Account section. "Connected" means the viewer
// has a GitHub user-to-server token, which is what posting as themselves
// needs; a GitHub sign-in alone does not provide one. On a server without
// the GitHub App nothing can connect, so the section offers no Connect. The emails are the
// viewer's own: no other page shows them. A failed read leaves the emails
// row off and is logged. errCode is a refused Connect GitHub's ?err=.
func (s *Server) settingsAccountData(ctx context.Context, user *users.User, errCode string) views.SettingsAccountData {
	a := views.SettingsAccountData{
		Connected:   user.GitHubAppAccessToken != "",
		GitHubLogin: user.GitHubLogin,
		PostAsSelf:  user.PostAsSelf,
		IssueEmail:  user.IssueEmail,
		ConnectURL:  "/github/app/user/start?next=" + url.QueryEscape("/settings"),
		Error:       settingsAccountErrMessage(errCode, user.GitHubLogin),
		GitHubApp:   s.githubAppOn(),
		// GitHub sign-in is the description's business only.
		GitHubSignIn: s.githubSignInOn(),
	}
	if emails, err := s.opts.Users.Emails(ctx, user.ULID); err != nil {
		log.ErrorContext(ctx, "ui settings emails", "err", err)
	} else {
		for _, e := range emails {
			a.Emails = append(a.Emails, views.SettingsAccountEmail{Address: e.Address, Source: emailSourceLabel(e.Source)})
		}
	}
	on, off := a, a
	on.PostAsSelf, off.PostAsSelf = true, false
	a.StatusOn, a.StatusOff = accountRailItem(on), accountRailItem(off)
	return a
}

// settingsAccountErrMessage is the Account section's notice for a refused
// Connect GitHub (the callback's ?err=), "" for any other code. login is
// the viewer's connected GitHub login.
func settingsAccountErrMessage(code, login string) string {
	switch code {
	case "github_account_mismatch":
		if login == "" {
			return "GitHub authorized a different account from the one connected here. Sign in to GitHub with your connected account, then connect again."
		}
		return "GitHub authorized a different account from @" + login + ". Sign in to GitHub as @" + login + ", then connect again."
	case "github_account_taken":
		return "That GitHub account is connected to another GitStack account."
	}
	return ""
}

// emailSourceLabel is how the settings page names who verified an email.
func emailSourceLabel(source string) string {
	if source == users.EmailSourceGitHub {
		return "From GitHub"
	}
	if source == users.EmailSourceConfirmed {
		return "Confirmed"
	}
	if iss, ok := users.OIDCEmailIssuer(source); ok {
		if u, err := url.Parse(iss); err == nil && u.Host != "" {
			return "From " + u.Host
		}
		return "From single sign-on"
	}
	return source
}

// settingsOrgLinks lists the orgs whose settings page the viewer can open:
// the ones they own or administer (orgSettingsAccess admits the same roles).
func (s *Server) settingsOrgLinks(ctx context.Context, user *users.User) []views.SettingsOrgLink {
	var out []views.SettingsOrgLink
	for handle, role := range user.OrgMemberships {
		if role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin {
			out = append(out, views.SettingsOrgLink{Handle: handle, AvatarURL: s.orgAvatarURL(ctx, handle)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	return out
}

// redirectSettingsLogin bounces an unauthenticated (or expired-session)
// caller of a settings form to the login page. htmx posts get HX-Redirect so
// the login page is not swapped into the section.
func (s *Server) redirectSettingsLogin(w http.ResponseWriter, r *http.Request) {
	target := "/login?next=" + url.QueryEscape("/settings")
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// settingsSectionRedirect answers a retired per-tab settings URL
// (/settings/github and friends) by sending the browser to the matching
// section of the single page, keeping any query string (the billing page's
// ?err= notice rides through it).
func settingsSectionRedirect(section string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target := "/settings"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target+"#"+section, http.StatusFound)
	}
}
