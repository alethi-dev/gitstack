package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Contact email rows of Settings, Account
// (docs/design/2026-11-21-transactional-email.md, "Where a user's mail
// goes"): the address security and billing notices go to, and Add email,
// which sends a confirm link to a new address. Both changes need a recent
// sign-in (sessions.RecentAuth), since they move where the account's
// security notices land; a session without one re-authenticates and comes
// back with the form as it was sent. A change of contact email is a
// security notice of its own, to the old address and the new one.
//
// The link opens /settings/contact-email/confirm, which needs the account
// that asked, signed in, and confirms only on a POST.

const (
	contactPath        = "/settings/contact-email"
	contactAddPath     = contactPath + "/add"
	contactConfirmPath = contactPath + "/confirm"
	// accountSection is the Account section's anchor.
	accountSection = "account"
	// contactSendTimeout bounds the confirm email's send, its retries
	// included.
	contactSendTimeout = 30 * time.Second
)

// Mailer sends one email now. *email.Client is one.
type Mailer interface {
	Send(ctx context.Context, msg email.Message) error
}

// contactOn reports whether the server has contact emails wired.
func (s *Server) contactOn() bool { return s.opts.ContactEmails != nil }

// settingsContactData builds the Contact email rows for user. A failed
// read is ok false: the rows are left off.
func (s *Server) settingsContactData(ctx context.Context, user *users.User) (views.SettingsContactData, bool) {
	choices, err := s.opts.ContactEmails.Choices(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings contact email", "err", err)
		return views.SettingsContactData{}, false
	}
	chosen, err := s.opts.ContactEmails.Chosen(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings contact email", "err", err)
		return views.SettingsContactData{}, false
	}
	d := views.SettingsContactData{Current: contactemail.Pick(user, choices, chosen)}
	for _, e := range choices {
		d.Choices = append(d.Choices, e.Address)
	}
	return d, true
}

// settingsContactPageData is the rows as the page shows them: q carries
// ?contact_email= (a choice sent before a re-authentication),
// ?contact_add= (an address typed before one), ?contact_err= and
// ?contact_confirmed=.
func (s *Server) settingsContactPageData(ctx context.Context, user *users.User, q url.Values) *views.SettingsContactData {
	if !s.contactOn() {
		return nil
	}
	d, ok := s.settingsContactData(ctx, user)
	if !ok {
		return nil
	}
	if e := users.NormalizeEmail(q.Get("contact_email")); e != "" {
		for _, c := range d.Choices {
			if c == e {
				d.Current = e
			}
		}
	}
	if add := q.Get("contact_add"); len(add) <= 254 {
		d.Add = add
	}
	d.Error = contactErrMessage(q.Get("contact_err"))
	if q.Get("contact_confirmed") == "1" && d.Error == "" {
		d.Confirmed = d.Current
	}
	return &d
}

// contactErrMessage is the rows' error line for a refusal, "" for an
// unknown code.
func contactErrMessage(code string) string {
	switch code {
	case "invalid_choice":
		return "Pick one of the listed emails."
	case "invalid_address":
		return "Enter an email address that can receive mail."
	case "rate_limited":
		return "Too many links sent. Try again later."
	case "send_failed":
		return "Couldn't send the link. Try again."
	case "taken":
		return "That email can't be added to this account."
	case "save_failed":
		return "Couldn't save that change. Try again."
	}
	return ""
}

// contactFragment answers an htmx form with the rows, with code's error or
// the outcome set by mut. A form posted without htmx goes back to the page.
func (s *Server) contactFragment(w http.ResponseWriter, r *http.Request, user *users.User, code string, mut func(*views.SettingsContactData)) {
	if !isHTMX(r) {
		target := "/settings"
		if code != "" {
			target += "?contact_err=" + code
		}
		http.Redirect(w, r, target+"#"+accountSection, http.StatusSeeOther)
		return
	}
	d, ok := s.settingsContactData(r.Context(), user)
	if !ok {
		s.serverError(w, r, "contact email", errors.New("emails unavailable"))
		return
	}
	d.Error = contactErrMessage(code)
	if mut != nil {
		mut(&d)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsContactFragment(d).Render(r.Context(), w)
}

// handleSettingsContactChoose serves POST /settings/contact-email: Save of
// the Contact email select.
func (s *Server) handleSettingsContactChoose(w http.ResponseWriter, r *http.Request) {
	if !s.contactOn() {
		http.NotFound(w, r)
		return
	}
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	ctx := r.Context()
	addr := users.NormalizeEmail(r.PostFormValue("email"))
	old := s.contactOf(ctx, user)
	if addr != old && !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		back := url.Values{"contact_email": {addr}}
		redirectTo(w, r, reauthURL("/settings?"+back.Encode()+"#"+accountSection))
		return
	}
	switch err := s.opts.ContactEmails.Choose(ctx, user.ULID, addr); {
	case errors.Is(err, contactemail.ErrNotChoice):
		s.contactFragment(w, r, user, "invalid_choice", nil)
		return
	case err != nil:
		log.ErrorContext(ctx, "ui settings contact email: choose", "err", err)
		s.contactFragment(w, r, user, "save_failed", nil)
		return
	}
	if addr != old && s.opts.Audit != nil {
		s.opts.Audit(ctx, user.ULID, "auth.contact_email", "user", user.ULID, map[string]any{"confirmed": false})
	}
	s.contactChanged(ctx, user, old, addr)
	s.contactFragment(w, r, user, "", func(d *views.SettingsContactData) { d.Saved = true })
}

// handleSettingsContactAdd serves POST /settings/contact-email/add: Send
// link. The link is emailed now, not queued: it carries the token, which
// is stored only as a hash.
func (s *Server) handleSettingsContactAdd(w http.ResponseWriter, r *http.Request) {
	if !s.contactOn() || s.opts.Mailer == nil {
		http.NotFound(w, r)
		return
	}
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	ctx := r.Context()
	typed := r.PostFormValue("email")
	keep := func(d *views.SettingsContactData) { d.Add = typed }
	if !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		back := url.Values{"contact_add": {typed}}
		redirectTo(w, r, reauthURL("/settings?"+back.Encode()+"#"+accountSection))
		return
	}
	addr, token, err := s.opts.ContactEmails.Start(ctx, user.ULID, typed)
	switch {
	case errors.Is(err, contactemail.ErrInvalidAddress):
		s.contactFragment(w, r, user, "invalid_address", keep)
		return
	case errors.Is(err, contactemail.ErrRateLimited):
		log.InfoContext(ctx, "contact email link rate limited", "handle", user.Handle)
		s.contactFragment(w, r, user, "rate_limited", keep)
		return
	case err != nil:
		log.ErrorContext(ctx, "ui settings contact email: start", "err", err)
		s.contactFragment(w, r, user, "send_failed", keep)
		return
	}
	link, err := s.absoluteURL(r, contactConfirmPath+"?token="+url.QueryEscape(token))
	if err != nil {
		log.ErrorContext(ctx, "ui settings contact email: link", "err", err)
		s.contactFragment(w, r, user, "send_failed", keep)
		return
	}
	host := r.Host
	if u, perr := url.Parse(link); perr == nil && u.Host != "" {
		host = u.Host
	}
	msg, err := email.RenderConfirm(addr, email.Confirm{
		Handle: user.Handle, Host: host, URL: link, ExpiresAt: time.Now().Add(contactemail.LinkTTL),
	})
	if err == nil {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), contactSendTimeout)
		err = s.opts.Mailer.Send(sctx, msg)
		cancel()
	}
	if err != nil {
		log.ErrorContext(ctx, "ui settings contact email: send link", "err", err)
		s.contactFragment(w, r, user, "send_failed", keep)
		return
	}
	s.contactFragment(w, r, user, "", func(d *views.SettingsContactData) { d.Sent = addr })
}

// handleContactConfirmPage serves GET /settings/contact-email/confirm
// ?token=: the page a confirm link opens. A signed-out browser signs in and
// comes back. It asks not to be cached or named in a Referer: the URL
// carries the token.
func (s *Server) handleContactConfirmPage(w http.ResponseWriter, r *http.Request) {
	if !s.contactOn() {
		http.NotFound(w, r)
		return
	}
	recoveryHeaders(w)
	user, csrf, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	ctx := r.Context()
	token := r.URL.Query().Get("token")
	d := views.ContactConfirmData{CSRF: csrf, Handle: user.Handle, Token: token}
	addr, err := s.opts.ContactEmails.Pending(ctx, user.ULID, token)
	switch {
	case errors.Is(err, contactemail.ErrLinkInvalid):
	case err != nil:
		s.serverError(w, r, "contact email confirm", err)
		return
	default:
		d.Address = addr
	}
	if r.URL.Query().Get("err") == "save_failed" {
		d.ErrMsg = contactErrMessage("save_failed")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.ContactConfirmPage(d).Render(ctx, w)
}

// handleContactConfirm serves POST /settings/contact-email/confirm: the
// confirm page's button. The address becomes a verified email of the
// user's and their contact email.
func (s *Server) handleContactConfirm(w http.ResponseWriter, r *http.Request) {
	if !s.contactOn() {
		http.NotFound(w, r)
		return
	}
	recoveryHeaders(w)
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	ctx := r.Context()
	token := r.PostFormValue("token")
	old := s.contactOf(ctx, user)
	addr, err := s.opts.ContactEmails.Confirm(ctx, user.ULID, token)
	switch {
	case errors.Is(err, contactemail.ErrLinkInvalid):
		redirectTo(w, r, contactConfirmPath+"?token="+url.QueryEscape(token))
		return
	case errors.Is(err, contactemail.ErrAddressTaken):
		log.InfoContext(ctx, "contact email confirm refused: address held by another account", "handle", user.Handle)
		redirectTo(w, r, "/settings?contact_err=taken#"+accountSection)
		return
	case err != nil:
		log.ErrorContext(ctx, "ui contact email confirm", "err", err)
		redirectTo(w, r, contactConfirmPath+"?err=save_failed&token="+url.QueryEscape(token))
		return
	}
	if s.opts.Audit != nil {
		s.opts.Audit(ctx, user.ULID, "auth.contact_email", "user", user.ULID, map[string]any{"confirmed": true})
	}
	s.contactChanged(ctx, user, old, addr)
	redirectTo(w, r, "/settings?contact_confirmed=1#"+accountSection)
}

// contactOf is user's contact email now, "" for none or a failed read
// (logged).
func (s *Server) contactOf(ctx context.Context, user *users.User) string {
	addr, err := s.opts.ContactEmails.Contact(ctx, user)
	if err != nil {
		log.ErrorContext(ctx, "ui contact email: read", "err", err)
		return ""
	}
	return addr
}

// contactChanged sends the notices of a contact email change from old to
// addr: to the old address, naming the new one masked (the old mailbox may
// be someone else's by now), and to the new one. Nothing when it did not
// change.
func (s *Server) contactChanged(ctx context.Context, user *users.User, old, addr string) {
	if old == addr {
		return
	}
	n := s.opts.Notices
	if n == nil {
		return
	}
	settings := n.URL(notices.AccountSettings)
	n.SecurityTo(ctx, old, user, email.Security{Kind: email.ContactEmailMoved, Detail: email.MaskEmail(addr), SettingsURL: settings})
	n.SecurityTo(ctx, addr, user, email.Security{Kind: email.ContactEmailSet, SettingsURL: settings})
}
