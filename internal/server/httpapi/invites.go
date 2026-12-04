package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Invite redemption entry point (#170, onboarding page #176). GET
// /invite/<token> renders a welcoming page for a live token — stashing the
// raw token in a short-lived cookie so the "Continue with GitHub" link can
// enter the normal GitHub OAuth flow; the OAuth callback consumes the
// cookie and, for a NEW user with a valid pending invite, admits them
// regardless of signup mode.

// inviteCookieName carries the raw invite token from the /invite/<token>
// landing through the GitHub OAuth round-trip to the callback.
const inviteCookieName = "gs_invite"

// inviteCookieTTL bounds how long the stashed token survives. The OAuth
// round-trip takes seconds; an hour of slack covers a slow GitHub authorize
// page without leaving redeemable tokens in abandoned browsers for days.
const inviteCookieTTL = time.Hour

// handleInviteLanding serves GET /invite/{token}. A currently claimable
// token renders the onboarding page (#176): who invited you, what GitStack
// is, the expiry, and a "Continue with GitHub" link into /auth/github/start.
// Anything else renders a clear dead-link page (404) instead of a bare
// redirect. The landing only peeks — the single-use claim happens in the
// OAuth callback, so reloading this page cannot burn the invite.
//
// The token stash deliberately stays HERE, at landing, rather than moving to
// the continue action: the landing is already side-effect-free from the
// invite's point of view (peek + an idempotent cookie write), which keeps
// reloads safe, and it lets the continue button be a plain same-origin link
// — no extra token-carrying endpoint, no redirect parameter to validate,
// and an OAuth state handoff identical to the pre-#176 flow.
func (s *Server) handleInviteLanding(w http.ResponseWriter, r *http.Request) {
	// Invite links are secret-bearing URLs; make sure a crawler that finds
	// one anyway does not index it.
	w.Header().Set("X-Robots-Tag", "noindex")
	// The URL bears a live token, the 200 sets the invite cookie, and the
	// invite's validity changes over time, so neither browsers nor any
	// fronting proxy may cache either landing state (defense-in-depth;
	// securityHeadersWith sets no cache policy).
	w.Header().Set("Cache-Control", "no-store")
	// Nor may the next page name it in a Referer: the signup page it
	// leads to sends its referrer to analytics.
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.invites == nil {
		s.renderInviteInvalid(w, r)
		return
	}
	token := chi.URLParam(r, "token")
	inv, err := s.invites.Peek(r.Context(), token)
	if err != nil {
		s.renderInviteInvalid(w, r)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     inviteCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(inviteCookieTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
	// The inviter's account can be gone (deleted) while the invite still
	// pends; the page then falls back to neutral copy.
	d := views.InviteLandingData{GitHubOAuth: s.oauthClient() != nil, CreateAccount: s.passkeySignupAdmitsToken(r.Context(), token) || s.oidcSignupAdmits(r.Context(), token)}
	if u, ok := s.users.ByULID(r.Context(), inv.InviterULID); ok {
		d.InviterHandle = u.Handle
		d.InviterName = u.DisplayName
		if d.InviterName == "" {
			d.InviterName = "@" + u.Handle
		}
	}
	if exp, err := time.Parse(time.RFC3339, inv.ExpiresAt); err == nil {
		d.ExpiresAt = exp.UTC().Format("January 2, 2006")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.InviteLanding(d).Render(r.Context(), w)
}

// InviteSignupMethods names the ways an invite admits a new account on
// this server, for Settings' Invites section: GitHub when its OAuth app is
// configured (an invite admits a GitHub signup in every mode), a passkey
// when passkey signup is on, and the OIDC provider when one is configured.
func (s *Server) InviteSignupMethods() []string {
	var out []string
	if s.oauthClient() != nil {
		out = append(out, "GitHub")
	}
	if s.passkeySignupOn() {
		out = append(out, "a passkey")
	}
	if s.oidc != nil {
		out = append(out, s.oidc.label)
	}
	return out
}

// renderInviteInvalid is the dead-link state for unknown, used, revoked, and
// expired tokens alike — deliberately indistinguishable, so the page cannot
// be used to probe which tokens ever existed.
func (s *Server) renderInviteInvalid(w http.ResponseWriter, r *http.Request) {
	// Set here as well as in handleInviteLanding so the dead-token page
	// stays uncacheable independent of the caller.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = views.InviteLandingInvalid().Render(r.Context(), w)
}

// inviteTokenFromRequest returns the stashed raw invite token, or "".
func inviteTokenFromRequest(r *http.Request) string {
	c, err := r.Cookie(inviteCookieName)
	if err != nil || c == nil || len(c.Value) > maxInviteTokenLen {
		return ""
	}
	return c.Value
}

// maxInviteTokenLen bounds the invite cookie read. A real token is 43
// characters (auth.NewToken); a longer cookie is no invite, so a
// hand-built one cannot park a large string in a pending signup.
const maxInviteTokenLen = 128

// clearInviteCookie expires the stashed token. Called by the OAuth callback
// once the token has been consumed (or found unusable) so a dead cookie
// never shadows a later, fresh invite link.
func clearInviteCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     inviteCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
}

// errInvitesDisabled signals the invites service is not wired. The JSON
// handler maps it to 503 invites_disabled; the admin UI hides the section.
var errInvitesDisabled = errors.New("invites are not available")

// AdminUserInvites assembles a user's invite posture (quota, impact stats,
// every issued invite): the one data source behind GET
// /api/v1/admin/users/{handle}/invites (which backs `gsadmin user invites`)
// and the admin UI's user detail page. Returns errInvitesDisabled when the
// service is unwired and adminstate.ErrUserNotFound for an unknown handle.
func (s *Server) AdminUserInvites(ctx context.Context, handle string) (*views.AdminUserInvites, error) {
	if s.invites == nil {
		return nil, errInvitesDisabled
	}
	target, ok := s.users.ByHandle(ctx, handle)
	if !ok {
		return nil, adminstate.ErrUserNotFound
	}
	remaining, unlimited, err := s.invites.Remaining(ctx, target)
	if err != nil {
		return nil, err
	}
	stats, err := s.invites.StatsFor(ctx, target.ULID)
	if err != nil {
		return nil, err
	}
	list, err := s.invites.ListByInviter(ctx, target.ULID)
	if err != nil {
		return nil, err
	}
	rep := &views.AdminUserInvites{
		Quota:              target.InviteQuota,
		Remaining:          remaining,
		Unlimited:          unlimited,
		Sent:               stats.Sent,
		Accepted:           stats.Accepted,
		TransitiveAccepted: stats.TransitiveAccepted,
	}
	for _, inv := range list {
		row := views.AdminInviteRow{
			ULID:      inv.ULID,
			Email:     inv.Email,
			Status:    inv.Status,
			CreatedAt: inv.CreatedAt,
			ExpiresAt: inv.ExpiresAt,
		}
		if inv.RedeemedBy != "" {
			row.RedeemedAt = inv.RedeemedAt
			row.RedeemedByULID = inv.RedeemedBy
			if u, ok := s.users.ByULID(ctx, inv.RedeemedBy); ok {
				row.RedeemedByHandle = u.Handle
			}
		}
		rep.Rows = append(rep.Rows, row)
	}
	return rep, nil
}

// handleAdminUserInvites serves GET /api/v1/admin/users/{handle}/invites —
// a user's invite quota and issued invites, for support conversations
// (backs `gsadmin user invites`). The payload keys are stable; gsadmin
// consumes them.
func (s *Server) handleAdminUserInvites(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	rep, err := s.AdminUserInvites(r.Context(), handle)
	if err != nil {
		switch {
		case errors.Is(err, errInvitesDisabled):
			writeErr(w, http.StatusServiceUnavailable, "invites_disabled", "invites are not available")
		case errors.Is(err, adminstate.ErrUserNotFound):
			writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		default:
			writeInternalErr(r.Context(), w, "admin_user_invites", err)
		}
		return
	}
	rows := make([]map[string]any, 0, len(rep.Rows))
	for _, inv := range rep.Rows {
		row := map[string]any{
			"ulid":       inv.ULID,
			"email":      inv.Email,
			"status":     inv.Status,
			"created_at": inv.CreatedAt,
			"expires_at": inv.ExpiresAt,
		}
		if inv.RedeemedByULID != "" {
			row["redeemed_at"] = inv.RedeemedAt
			row["redeemed_by"] = inv.RedeemedByULID
			if inv.RedeemedByHandle != "" {
				row["redeemed_by_handle"] = inv.RedeemedByHandle
			}
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"handle":       handle,
		"invite_quota": rep.Quota,
		"remaining":    rep.Remaining,
		"unlimited":    rep.Unlimited,
		// Impact stats (#172): sent/accepted are the direct numbers,
		// transitive_accepted the size of the whole invite subtree.
		"sent":                rep.Sent,
		"accepted":            rep.Accepted,
		"transitive_accepted": rep.TransitiveAccepted,
		"invites":             rows,
	})
}

// inviteTreeNode is one account in the admin invite-forest dump. Invited is
// the accounts this user's accepted invites admitted, recursively.
type inviteTreeNode struct {
	ULID      string            `json:"ulid"`
	Handle    string            `json:"handle"`
	CreatedAt string            `json:"created_at,omitempty"`
	Invited   []*inviteTreeNode `json:"invited,omitempty"`
}

// handleAdminInvitesTree serves GET /api/v1/admin/invites/tree — the whole
// invite forest for launch-growth analysis (backs `gsadmin invites tree`).
// Admin-only by mounting: this endpoint DOES enumerate accounts at every
// depth, which is exactly what the user-facing stats deliberately withhold.
// Built from the users store's invited_by edges, so only accounts that
// exist now appear; accounts whose inviter was since deleted surface as
// roots of their own subtree. Users with no invite relationship at all are
// omitted as noise. total_invited counts every invite-admitted account.
func (s *Server) handleAdminInvitesTree(w http.ResponseWriter, r *http.Request) {
	all, err := s.users.All(r.Context())
	if err != nil {
		writeInternalErr(r.Context(), w, "invites_tree", err)
		return
	}
	byULID := make(map[string]bool, len(all))
	for _, u := range all {
		byULID[u.ULID] = true
	}
	children := map[string][]users.User{}
	totalInvited := 0
	for _, u := range all {
		if u.InvitedBy == "" {
			continue
		}
		totalInvited++
		children[u.InvitedBy] = append(children[u.InvitedBy], u)
	}

	// build assembles a node's subtree. visited guards against a corrupted
	// invited_by cycle turning the walk into infinite recursion (the forest
	// is acyclic by construction; this is defense, not expectation).
	visited := map[string]bool{}
	var build func(u users.User) *inviteTreeNode
	build = func(u users.User) *inviteTreeNode {
		n := &inviteTreeNode{ULID: u.ULID, Handle: u.Handle, CreatedAt: u.CreatedAt}
		if visited[u.ULID] {
			return n
		}
		visited[u.ULID] = true
		kids := children[u.ULID]
		sort.Slice(kids, func(i, j int) bool { return kids[i].ULID < kids[j].ULID })
		for _, kid := range kids {
			n.Invited = append(n.Invited, build(kid))
		}
		return n
	}

	roots := make([]*inviteTreeNode, 0)
	for _, u := range all {
		isOrphan := u.InvitedBy != "" && !byULID[u.InvitedBy]
		isRootInviter := u.InvitedBy == "" && len(children[u.ULID]) > 0
		if isRootInviter || isOrphan {
			roots = append(roots, build(u))
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ULID < roots[j].ULID })
	writeJSON(w, http.StatusOK, map[string]any{
		"total_invited": totalInvited,
		"roots":         roots,
	})
}

// inviteRedeemer adapts *invites.Service to signup.InviteRedeemer
// (which wants bare ULIDs, not the row struct).
type inviteRedeemer struct {
	svc *invites.Service
}

func (a inviteRedeemer) Claim(ctx context.Context, rawToken string) (string, string, error) {
	inv, err := a.svc.Claim(ctx, rawToken)
	if err != nil {
		if errors.Is(err, invites.ErrNotFound) || errors.Is(err, invites.ErrNotPending) {
			return "", "", fmt.Errorf("%w: %v", signup.ErrInviteNotClaimable, err)
		}
		return "", "", err
	}
	return inv.ULID, inv.InviterULID, nil
}

func (a inviteRedeemer) CompleteRedemption(ctx context.Context, inviteULID, redeemedBy string) error {
	return a.svc.CompleteRedemption(ctx, inviteULID, redeemedBy)
}

func (a inviteRedeemer) Release(ctx context.Context, inviteULID string) error {
	return a.svc.Release(ctx, inviteULID)
}

func (a inviteRedeemer) Peek(ctx context.Context, rawToken string) (string, error) {
	inv, err := a.svc.Peek(ctx, rawToken)
	if err != nil {
		if errors.Is(err, invites.ErrNotFound) || errors.Is(err, invites.ErrNotPending) {
			return "", fmt.Errorf("%w: %v", signup.ErrInviteNotClaimable, err)
		}
		return "", err
	}
	return inv.InviterULID, nil
}
