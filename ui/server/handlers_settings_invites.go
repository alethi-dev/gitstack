package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Invites section of /settings (#170): a user's invite quota, the create
// form, and their pending/accepted invites. The create response renders the invite
// link inline exactly once — only the token's hash is stored, so there is
// no later page that could show it again. The flow is link-first (#176):
// the email/label field is optional record-keeping — an email address also
// fires the invite email asynchronously (#171, see invites_email.go), any
// other string is kept as a plain label; the copyable link is the primary
// delivery mechanism either way.

// inviteEmailLimitMessage refuses an invite email past invites.EmailsPerDay.
// A link-only invite still works, so it says so.
var inviteEmailLimitMessage = fmt.Sprintf("You've emailed %d invites in the last day. Try again tomorrow, or leave the email blank to get a link you can share.", invites.EmailsPerDay)

// handleSettingsInviteCreate serves POST /settings/invites. On success the
// re-rendered section carries the one-time invite link; on failure it
// carries an error banner. htmx swaps the section fragment in place.
func (s *Server) handleSettingsInviteCreate(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.Invites == nil {
		http.NotFound(w, r)
		return
	}
	var createdLink, createdEmail, errMsg string
	if err := r.ParseForm(); err != nil {
		errMsg = "Invalid form submission."
	} else {
		base, baseErr := s.trustedBaseURL(r)
		if baseErr != nil {
			log.ErrorContext(r.Context(), "ui invite trusted URL", "err", baseErr)
			errMsg = "Invite links are unavailable. Contact the server administrator."
		} else {
			email := strings.TrimSpace(r.FormValue("email"))
			inv, raw, err := s.opts.Invites.Create(r.Context(), user, email)
			switch {
			case err == nil:
				createdLink = inviteLink(base, raw)
				createdEmail = inv.Email
				// Fire-and-forget email delivery (#171). The invite row is
				// already committed; the send can neither fail nor block
				// creation, and delivery state is tracked on the row.
				s.sendInviteEmail(r.Context(), user, inv, createdLink)
			case errors.Is(err, invites.ErrQuotaExhausted):
				errMsg = "You're out of invites. Contact us if you need more."
			case errors.Is(err, invites.ErrLabelTooLong):
				errMsg = "That email or label is too long."
			case errors.Is(err, invites.ErrDuplicatePending):
				errMsg = "You already have a pending invite for this email address. Revoke it first if you want a fresh link."
			case errors.Is(err, invites.ErrInviterDisabled):
				errMsg = "Disabled accounts cannot send invites."
			case errors.Is(err, invites.ErrEmailLimit):
				errMsg = inviteEmailLimitMessage
			default:
				log.ErrorContext(r.Context(), "ui invite create", "err", err)
				errMsg = "Creating the invite failed; please retry."
			}
		}
	}
	s.renderInvitesResult(w, r, user, createdLink, createdEmail, errMsg, false)
}

// handleSettingsInviteResend serves POST /settings/invites/{id}/resend for
// pending invites whose email delivery failed. Only the token's HASH is
// stored, so the original link cannot be re-emailed: re-send rotates the
// token (same row, same quota slot, same expiry) — the old link stops
// working the moment the rotation commits — and fires the email with the
// fresh link. The fresh link is also rendered in the one-time banner so the
// inviter can still copy it if delivery fails again. The route is always
// mounted; the handler 404s when no email client is wired (production
// wiring always passes one). Users can only re-send their own invites.
func (s *Server) handleSettingsInviteResend(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.Invites == nil || s.opts.InviteEmail == nil {
		http.NotFound(w, r)
		return
	}
	var createdLink, createdEmail, errMsg string
	resent := false
	base, baseErr := s.trustedBaseURL(r)
	if baseErr != nil {
		log.ErrorContext(r.Context(), "ui invite trusted URL", "err", baseErr)
		errMsg = "Invite links are unavailable. Contact the server administrator."
	} else {
		inv, raw, err := s.opts.Invites.RotateToken(r.Context(), user, chi.URLParam(r, "id"))
		switch {
		case err == nil:
			createdLink = inviteLink(base, raw)
			createdEmail = inv.Email
			resent = true
			s.sendInviteEmail(r.Context(), user, inv, createdLink)
		case errors.Is(err, invites.ErrNotFound):
			errMsg = "No such invite."
		case errors.Is(err, invites.ErrLinkOnly):
			errMsg = "Link-only invites can't be re-sent. Revoke it and create a new invite link instead."
		case errors.Is(err, invites.ErrNotPending):
			errMsg = "That invite can no longer be re-sent."
		case errors.Is(err, invites.ErrEmailLimit):
			errMsg = inviteEmailLimitMessage
		default:
			log.ErrorContext(r.Context(), "ui invite resend", "err", err)
			errMsg = "Re-sending the invite failed; please retry."
		}
	}
	s.renderInvitesResult(w, r, user, createdLink, createdEmail, errMsg, resent)
}

// handleSettingsInviteRevoke serves POST /settings/invites/{id}/revoke.
// Users can only revoke their own pending invites; revoking refunds the
// quota slot.
func (s *Server) handleSettingsInviteRevoke(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.Invites == nil {
		http.NotFound(w, r)
		return
	}
	var errMsg string
	err := s.opts.Invites.Revoke(r.Context(), user.ULID, chi.URLParam(r, "id"))
	switch {
	case err == nil:
	case errors.Is(err, invites.ErrNotFound):
		errMsg = "No such invite."
	case errors.Is(err, invites.ErrNotPending):
		errMsg = "That invite has already been used or revoked."
	default:
		log.ErrorContext(r.Context(), "ui invite revoke", "err", err)
		errMsg = "Revoking the invite failed; please retry."
	}
	s.renderInvitesResult(w, r, user, "", "", errMsg, false)
}

// renderInvitesResult re-renders the Invites section after a mutation: the
// fragment (section plus its rail entry) for htmx requests. A plain form post
// cannot get here in practice (the CSRF check wants htmx's header), so a
// non-htmx caller is simply sent back to the section. resent switches the
// one-time link banner to re-send wording.
func (s *Server) renderInvitesResult(w http.ResponseWriter, r *http.Request, user *users.User, createdLink, createdEmail, errMsg string, resent bool) {
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#invites", http.StatusSeeOther)
		return
	}
	d, err := s.settingsInvitesData(r.Context(), user, time.Now())
	if err != nil {
		s.serverError(w, r, "ui settings invites", err)
		return
	}
	d.CreatedLink = createdLink
	d.CreatedEmail = createdEmail
	d.CreatedEmailed = createdLink != "" && !resent && d.EmailEnabled && invites.IsEmail(createdEmail)
	d.Resent = resent
	d.Error = errMsg
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsInvitesFragment(d).Render(r.Context(), w)
}

// settingsInvitesData assembles the section: quota numbers, the #172 invite
// tree count, and the pending and accepted invite rows (newest first, per
// the service). Privacy boundary: only the tree COUNT crosses into the view
// model; direct invitees are named via the accepted rows below, but nothing
// deeper in the invite subtree is ever loaded, so the template cannot leak
// names it never had.
func (s *Server) settingsInvitesData(ctx context.Context, user *users.User, now time.Time) (views.SettingsInvitesData, error) {
	remaining, unlimited, err := s.opts.Invites.Remaining(ctx, user)
	if err != nil {
		return views.SettingsInvitesData{}, err
	}
	stats, err := s.opts.Invites.StatsFor(ctx, user.ULID)
	if err != nil {
		return views.SettingsInvitesData{}, err
	}
	list, err := s.opts.Invites.ListByInviter(ctx, user.ULID)
	if err != nil {
		return views.SettingsInvitesData{}, err
	}
	d := views.SettingsInvitesData{
		Quota:           user.InviteQuota,
		Used:            user.InviteQuota - remaining,
		Remaining:       remaining,
		Unlimited:       unlimited,
		EmailEnabled:    s.opts.InviteEmail != nil && s.opts.InviteEmail.Enabled(),
		SignupMethods:   s.inviteSignupMethods(),
		TransitiveCount: stats.TransitiveAccepted,
	}
	for _, inv := range list {
		row := views.SettingsInviteRow{
			ULID:    inv.ULID,
			Email:   inv.Email,
			IsEmail: invites.IsEmail(inv.Email),
		}
		switch inv.Status {
		case invites.StatusPending:
			if t, ok := parseSettingsTime(inv.CreatedAt); ok {
				row.Sent = settingsAgo(t, now)
			}
			if t, ok := parseSettingsTime(inv.ExpiresAt); ok {
				row.ExpiresIn = inviteExpiresIn(t, now)
			}
			row.DeliveryStatus = inv.DeliveryStatus
			row.DeliveryError = inv.DeliveryError
			d.Pending = append(d.Pending, row)
		case invites.StatusAccepted:
			if t, ok := parseSettingsTime(inv.RedeemedAt); ok {
				row.Joined = settingsDate(t, now)
			}
			if u, ok := s.opts.Users.ByULID(ctx, inv.RedeemedBy); ok {
				row.RedeemedBy = u.Handle
			}
			d.Accepted = append(d.Accepted, row)
		}
		// Revoked and expired invites refunded their slot; listing them
		// would only be noise, so they are dropped here.
	}
	d.Rail = invitesRailItem(d)
	return d, nil
}

// inviteExpiresIn is a pending invite's remaining life: "expires in 28
// days", "expires tomorrow", "expires today". Partial days round up, so an
// invite with 27.5 days left reads "28 days".
func inviteExpiresIn(expires, now time.Time) string {
	d := expires.Sub(now)
	days := int(d / (24 * time.Hour))
	if d%(24*time.Hour) > 0 {
		days++
	}
	switch {
	case days <= 0:
		return "expires today"
	case days == 1:
		return "expires tomorrow"
	default:
		return "expires in " + countLabel(days, "day")
	}
}

func inviteLink(base, rawToken string) string {
	return base + "/invite/" + url.PathEscape(rawToken)
}

// inviteSignupMethods is how an invited person can create an account here,
// none when the server was given no answer.
func (s *Server) inviteSignupMethods() []string {
	if s.opts.InviteSignupMethods == nil {
		return nil
	}
	return s.opts.InviteSignupMethods()
}
