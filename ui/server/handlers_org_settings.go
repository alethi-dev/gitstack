package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// orgSettingsAccess resolves /{ns}/-/settings requests: the namespace must be
// an org, the caller must be signed in, and their effective role must be
// owner or admin (site admins act as owner, matching the admin API surface).
// Everyone else gets a 404 — the page's existence is not revealed to
// non-managers, the same posture as /admin. Writes the response and returns
// ok=false on any failure.
func (s *Server) orgSettingsAccess(w http.ResponseWriter, r *http.Request) (org *registry.OrgNamespace, viewer *users.User, actorRole, csrf string, ok bool) {
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		s.renderNotFound(w, r)
		return nil, nil, "", "", false
	}
	viewer, csrf, authed := s.currentUser(r)
	if !authed {
		target := "/login?next=" + url.QueryEscape("/"+ns+"/-/settings")
		// An expired-session htmx POST must not swap the login page into the
		// form it targets; HX-Redirect makes the browser navigate instead
		// (same split as redirectOrgSettings).
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusNoContent)
		} else {
			http.Redirect(w, r, target, http.StatusFound)
		}
		return nil, nil, "", "", false
	}
	org, found := s.opts.OrgNamespaces.ByHandle(r.Context(), ns)
	if !found {
		// User namespaces have no org settings page; personal settings live
		// under /settings/*.
		s.renderNotFound(w, r)
		return nil, nil, "", "", false
	}
	switch {
	case viewer.IsAdmin:
		actorRole = registry.OrgRoleOwner
	case viewer.OrgMemberships[org.Handle] == registry.OrgRoleOwner:
		actorRole = registry.OrgRoleOwner
	case viewer.OrgMemberships[org.Handle] == registry.OrgRoleAdmin:
		actorRole = registry.OrgRoleAdmin
	default:
		s.renderNotFound(w, r)
		return nil, nil, "", "", false
	}
	return org, viewer, actorRole, csrf, true
}

// handleOrgSettings renders GET /{ns}/-/settings for org owners/admins (and
// site admins): the Members and Plan and billing sections beside their status
// rail.
func (s *Server) handleOrgSettings(w http.ResponseWriter, r *http.Request) {
	org, viewer, actorRole, csrf, ok := s.orgSettingsAccess(w, r)
	if !ok {
		return
	}
	d := s.orgSettingsData(r.Context(), org, viewer, actorRole, r.URL.Query(), time.Now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.OrgSettings(d, csrf).Render(r.Context(), w)
}

// orgSettingsData assembles the page. q carries a failed POST's outcome:
// ?err=<code> and, for a refusal on one member's row, ?member=<handle>.
func (s *Server) orgSettingsData(ctx context.Context, org *registry.OrgNamespace, viewer *users.User, actorRole string, q url.Values, now time.Time) views.OrgSettingsData {
	// A tier read error must not render the org as free: that is a wrong
	// billing claim. The page shows an explicit "unavailable" state instead.
	tier := plans.TierFree
	tierUnavailable := false
	if s.opts.Plans != nil {
		got, err := s.opts.Plans.Tier(ctx, org.Handle)
		if err != nil {
			log.ErrorContext(ctx, "ui org settings plan tier", "org", org.Handle, "err", err)
			tierUnavailable = true
		} else {
			tier = got
		}
	}

	displayName := org.DisplayName
	if displayName == "" {
		displayName = org.Handle
	}
	counts := s.namespaceCountUsage(ctx, org.Handle)
	counts.Seats = s.orgSeats(ctx, org.Handle)
	errCode := q.Get("err")
	members := s.orgMembersData(ctx, org, viewer, actorRole, counts.Seats, now)
	members.Upgrade = !tierUnavailable && tier == plans.TierFree
	switch {
	case errCode == "seat_limit":
		members.SeatLimit = true
	case orgBillingErrCode(errCode):
		// Rendered by the billing section.
	case errCode != "" && q.Get("member") != "":
		members.markRow(q.Get("member"), func(m *views.OrgSettingsMember) { m.Error = orgSettingsErrMessage(errCode) })
	default:
		members.AddError = orgSettingsErrMessage(errCode)
	}

	d := views.OrgSettingsData{
		Handle:      org.Handle,
		DisplayName: displayName,
		AvatarURL:   org.AvatarURL,
		Members:     members.OrgMembersData,
		Billing:     s.orgBillingData(ctx, org.Handle, counts, tierUnavailable, errCode, now),
	}
	d.Rail = []views.SettingsRailItem{d.Members.Rail, d.Billing.Rail}
	return d
}

// orgBillingData is the Plan and billing section for the org namespace: the
// same section, states, and rail rules as the personal page's.
func (s *Server) orgBillingData(ctx context.Context, org string, counts views.NamespaceCounts, tierUnavailable bool, errCode string, now time.Time) views.SettingsBillingData {
	d := views.SettingsBillingData{
		Namespace:       org,
		Org:             true,
		PlanUnavailable: tierUnavailable,
		FreeSummary:     freePlanSummary(),
		SyncResets:      settingsDate(firstOfNextMonth(now), now).Text,
		Counts:          counts,
	}
	if orgBillingErrCode(errCode) {
		d.Error = orgSettingsErrMessage(errCode)
	}
	if s.opts.BillingState != nil {
		d.Enabled = true
		state, err := s.opts.BillingState(ctx, org)
		if err != nil {
			log.ErrorContext(ctx, "ui org settings billing state", "org", org, "err", err)
		}
		d.State = state
	}
	d.Storage = s.namespaceStorageUsage(ctx, org)
	if s.opts.NamespaceReadOnlyReason != nil {
		d.ReadOnly = s.opts.NamespaceReadOnlyReason(ctx, org) != nil
	}
	d.Rail = billingRailItem(d)
	return d
}

// orgMembers wraps the Members section data with the row lookup the error
// and saved marks need.
type orgMembers struct {
	views.OrgMembersData
}

// markRow applies fn to the row for handle, if the list has one.
func (m *orgMembers) markRow(handle string, fn func(*views.OrgSettingsMember)) {
	for i := range m.Rows {
		if strings.EqualFold(m.Rows[i].Handle, handle) {
			fn(&m.Rows[i])
			return
		}
	}
}

// orgMembersData is the Members section: one row per member, sorted owner,
// admin, member and then by handle, with each row's lock worked out up front
// so the page never offers a control the server would refuse.
func (s *Server) orgMembersData(ctx context.Context, org *registry.OrgNamespace, viewer *users.User, actorRole string, seats views.CountUsage, now time.Time) orgMembers {
	canManageOwners := actorRole == registry.OrgRoleOwner
	members := s.opts.OrgMembers.ListByOrg(ctx, org.Handle)
	owners := 0
	for _, m := range members {
		if m.Role == registry.OrgRoleOwner {
			owners++
		}
	}
	rows := make([]views.OrgSettingsMember, 0, len(members))
	for _, m := range members {
		handle, avatar := m.UserULID, ""
		if u, found := s.opts.Users.ByULID(ctx, m.UserULID); found {
			handle, avatar = u.Handle, u.GitHubAvatarURL
		}
		row := views.OrgSettingsMember{
			Handle:      handle,
			AvatarURL:   avatar,
			Role:        m.Role,
			You:         viewer != nil && m.UserULID == viewer.ULID,
			Lock:        orgMemberLock(m.Role, canManageOwners, owners),
			RoleOptions: orgRoleOptions(canManageOwners),
		}
		if t, ok := parseSettingsTime(m.CreatedAt); ok {
			row.Joined = settingsSince(t, now)
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if ri, rj := orgRoleRank(rows[i].Role), orgRoleRank(rows[j].Role); ri != rj {
			return ri < rj
		}
		return rows[i].Handle < rows[j].Handle
	})
	d := views.OrgMembersData{
		Org:             org.Handle,
		Rows:            rows,
		Seats:           seats,
		CanManageOwners: canManageOwners,
		// At the ceiling on a server that enforces it, the add form could
		// only be refused, so the callout takes its place. An unenforcing
		// server still accepts the add and keeps the form.
		SeatLimit: seats.AtLimit && seats.Enforced,
	}
	d.Rail = membersRailItem(seats)
	return orgMembers{d}
}

// orgMemberLock is why a member row offers no controls, "" when it offers
// them. The admin lock wins: an admin can touch no owner row, sole or not.
func orgMemberLock(role string, canManageOwners bool, owners int) string {
	switch {
	case role != registry.OrgRoleOwner:
		return ""
	case !canManageOwners:
		return views.OrgLockOwner
	case owners <= 1:
		return views.OrgLockLastOwner
	default:
		return ""
	}
}

// orgBillingErrCode reports whether an ?err= code belongs to the billing
// section (a failed portal POST) rather than to the member forms.
func orgBillingErrCode(code string) bool {
	switch code {
	case "no_customer", "billing_disabled", "portal_failed":
		return true
	}
	return false
}

// handleOrgMemberAdd serves POST /{ns}/-/settings/members: add a user to the
// org by GitStack handle.
func (s *Server) handleOrgMemberAdd(w http.ResponseWriter, r *http.Request) {
	org, viewer, actorRole, _, ok := s.orgSettingsAccess(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirectOrgSettings(w, r, org.Handle, "bad_form")
		return
	}
	handle := strings.ToLower(strings.TrimSpace(r.FormValue("handle")))
	role := strings.TrimSpace(r.FormValue("role"))
	if role == "" {
		role = registry.OrgRoleMember
	}
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found {
		s.redirectOrgSettings(w, r, org.Handle, "user_not_found")
		return
	}
	// Enforce the plan's member cap before adding a NEW member: Free 3, Pro 10,
	// Enterprise unlimited. Re-adding an existing member does not consume a new
	// slot, so it skips the gate and falls through to the already-a-member error
	// AddOrgMember returns.
	if _, already := s.opts.OrgMembers.Get(r.Context(), org.Handle, target.ULID); !already {
		if s.opts.SeatQuotaExceeded != nil && s.opts.SeatQuotaExceeded(r.Context(), org.Handle) {
			s.redirectOrgSettings(w, r, org.Handle, "seat_limit")
			return
		}
	}
	err := namespace.AddOrgMember(r.Context(), s.opts.OrgMembers, actorRole, org.Handle, target.ULID, role)
	if err == nil {
		s.auditOrgMembers(r, viewer, "org.member.add", org.Handle,
			map[string]any{"handle": handle, "role": role})
	}
	s.redirectOrgSettings(w, r, org.Handle, orgSettingsErrCode(r.Context(), err))
}

// handleOrgMemberSetRole serves POST /{ns}/-/settings/members/{handle}/role.
// The role select saves as soon as it changes: that htmx post carries
// inline=1 and gets the member list back (OrgMembersFragment) with the row
// marked Saved or carrying its error. The no-JS Update button gets the usual
// redirect.
func (s *Server) handleOrgMemberSetRole(w http.ResponseWriter, r *http.Request) {
	org, viewer, actorRole, _, ok := s.orgSettingsAccess(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	if err := r.ParseForm(); err != nil {
		s.finishOrgMemberRow(w, r, org, viewer, actorRole, handle, "bad_form")
		return
	}
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found {
		s.finishOrgMemberRow(w, r, org, viewer, actorRole, handle, "member_not_found")
		return
	}
	role := strings.TrimSpace(r.FormValue("role"))
	err := namespace.SetOrgMemberRole(r.Context(), s.opts.OrgMembers, actorRole, org.Handle, target.ULID, role)
	if err == nil {
		s.auditOrgMembers(r, viewer, "org.member.set_role", org.Handle,
			map[string]any{"handle": target.Handle, "role": role})
	}
	s.finishOrgMemberRow(w, r, org, viewer, actorRole, target.Handle, orgSettingsErrCode(r.Context(), err))
}

// finishOrgMemberRow answers a role change. An instant-save htmx post gets
// the re-rendered member list with the row's outcome on it; anything else is
// redirected back to the page, a refusal naming the row it belongs to.
func (s *Server) finishOrgMemberRow(w http.ResponseWriter, r *http.Request, org *registry.OrgNamespace, viewer *users.User, actorRole, handle, errCode string) {
	if isHTMX(r) && r.FormValue("inline") == "1" {
		m := s.orgMembersData(r.Context(), org, viewer, actorRole, s.orgSeats(r.Context(), org.Handle), time.Now())
		m.markRow(handle, func(row *views.OrgSettingsMember) {
			if errCode == "" {
				row.Saved = true
			} else {
				row.Error = orgSettingsErrMessage(errCode)
			}
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.OrgMembersFragment(m.OrgMembersData).Render(r.Context(), w)
		return
	}
	s.redirectOrgSettingsRow(w, r, org.Handle, handle, errCode)
}

// orgSeats is the org's seat figure.
//
// With no counts seam wired (a deployment or test without it) it falls back
// to the bare membership count this page has always shown. That carries no
// ceiling, which is honest: the ceiling lives with the plan resolver on the
// other side of the seam that is missing.
//
// The fallback is keyed on the SEAM, not on an unknown figure. With the seam
// wired, an unknown seat figure means the read FAILED, and the honest answer
// to that is "unavailable". Re-reading here would log the same failure twice
// and, if the retry happened to succeed, print a seat number with no
// denominator on the one page where the seat gate sits above the form it
// guards.
func (s *Server) orgSeats(ctx context.Context, org string) views.CountUsage {
	if s.opts.NamespaceCounts != nil {
		return s.namespaceCountUsage(ctx, org).Seats
	}
	n, err := s.opts.OrgMembers.CountByOrg(ctx, org)
	if err != nil {
		log.ErrorContext(ctx, "ui org settings seat count", "org", org, "err", err)
		return views.CountUsage{}
	}
	return views.CountUsage{Known: true, Used: strconv.Itoa(n)}
}

// handleOrgMemberRemove serves POST /{ns}/-/settings/members/{handle}/remove.
// It is only reachable through the row's inline confirm. A refusal comes
// back on the row it was about.
func (s *Server) handleOrgMemberRemove(w http.ResponseWriter, r *http.Request) {
	org, viewer, actorRole, _, ok := s.orgSettingsAccess(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found {
		s.redirectOrgSettingsRow(w, r, org.Handle, handle, "member_not_found")
		return
	}
	err := namespace.RemoveOrgMember(r.Context(), s.opts.OrgMembers, actorRole, org.Handle, target.ULID)
	if err == nil {
		s.auditOrgMembers(r, viewer, "org.member.remove", org.Handle,
			map[string]any{"handle": target.Handle})
	}
	s.redirectOrgSettingsRow(w, r, org.Handle, target.Handle, orgSettingsErrCode(r.Context(), err))
}

// handleOrgSettingsBillingPortal serves POST /{ns}/-/settings/billing/portal:
// mints a Stripe Billing Portal session for the org's namespace and sends
// the browser there. Gated by orgSettingsAccess -- owner and admin are both
// allowed, everyone else (including plain members) gets the same 404 the
// rest of the org settings page does. A namespace with no Stripe customer
// yet bounces back to the settings page with a friendly notice.
func (s *Server) handleOrgSettingsBillingPortal(w http.ResponseWriter, r *http.Request) {
	org, _, _, _, ok := s.orgSettingsAccess(w, r)
	if !ok {
		return
	}
	if s.opts.StartPortal == nil {
		s.redirectOrgSettings(w, r, org.Handle, "billing_disabled")
		return
	}
	returnURL, err := s.absoluteURL(r, orgSettingsPath(org.Handle)+"#billing")
	if err != nil {
		log.ErrorContext(r.Context(), "org settings billing trusted URL", "org", org.Handle, "err", err)
		s.redirectOrgSettings(w, r, org.Handle, "portal_failed")
		return
	}
	portalURL, err := s.opts.StartPortal(r.Context(), org.Handle, returnURL)
	if err != nil {
		if errors.Is(err, billing.ErrNoBillingCustomer) {
			s.redirectOrgSettings(w, r, org.Handle, "no_customer")
			return
		}
		log.ErrorContext(r.Context(), "org settings billing portal", "org", org.Handle, "err", err)
		s.redirectOrgSettings(w, r, org.Handle, "portal_failed")
		return
	}
	redirectTo(w, r, portalURL)
}

// auditOrgMembers records a successful SSR member mutation in the admin audit
// log with the same action names the admin API uses, so the trail covers both
// doors. Nil-safe: tests and deployments without the audit hook skip it.
func (s *Server) auditOrgMembers(r *http.Request, viewer *users.User, action, org string, args map[string]any) {
	if s.opts.Audit == nil || viewer == nil {
		return
	}
	s.opts.Audit(r.Context(), viewer.ULID, action, "org", org, args)
}

// redirectOrgSettings sends the caller back to the org settings page,
// carrying an error code in the query string when the operation failed.
// htmx posts get an HX-Redirect (a full navigation, which keeps the URL
// canonical); plain posts get a 303. Billing refusals land on the billing
// section.
func (s *Server) redirectOrgSettings(w http.ResponseWriter, r *http.Request, org, errCode string) {
	q := url.Values{}
	if errCode != "" {
		q.Set("err", errCode)
	}
	s.redirectOrgSettingsQuery(w, r, org, q)
}

// redirectOrgSettingsRow is redirectOrgSettings for a refusal that belongs
// to one member's row (a role change or a remove), which renders the error
// on that row instead of under the add form.
func (s *Server) redirectOrgSettingsRow(w http.ResponseWriter, r *http.Request, org, handle, errCode string) {
	q := url.Values{}
	if errCode != "" {
		q.Set("err", errCode)
		q.Set("member", handle)
	}
	s.redirectOrgSettingsQuery(w, r, org, q)
}

func (s *Server) redirectOrgSettingsQuery(w http.ResponseWriter, r *http.Request, org string, q url.Values) {
	target := orgSettingsPath(org)
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	if orgBillingErrCode(q.Get("err")) {
		target += "#billing"
	}
	hxRedirect(w, r, target)
}

// hxRedirect sends the caller to target after a form post: htmx posts get
// an HX-Redirect (a full navigation), plain posts a 303.
func hxRedirect(w http.ResponseWriter, r *http.Request, target string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// orgSettingsPath is /{org}/-/settings.
func orgSettingsPath(org string) string {
	return "/" + url.PathEscape(org) + "/-/settings"
}

// orgSettingsErrCode maps a member-management error to the query-string
// code the settings page renders. nil maps to "" (no banner).
func orgSettingsErrCode(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, namespace.ErrLastOwner):
		return "last_owner"
	case errors.Is(err, namespace.ErrOwnerRoleRequired), errors.Is(err, namespace.ErrNotOrgManager):
		return "owner_required"
	case errors.Is(err, namespace.ErrInvalidOrgRole):
		return "bad_role"
	case errors.Is(err, namespace.ErrAlreadyOrgMember):
		return "member_exists"
	case errors.Is(err, registry.ErrOrgMemberNotFound):
		return "member_not_found"
	case errors.Is(err, namespace.ErrConcurrentModification):
		return "concurrent_change"
	default:
		log.ErrorContext(ctx, "ui org settings member op", "err", err)
		return "internal"
	}
}

// orgSettingsErrMessage renders the ?err=<code> query param as a banner.
func orgSettingsErrMessage(code string) string {
	switch code {
	case "":
		return ""
	case "user_not_found":
		return "No GitStack user with that handle."
	case "member_not_found":
		return "That user is not a member of this organization."
	case "member_exists":
		return "That user is already a member of this organization."
	case "seat_limit":
		return "This organization is at its plan's member limit (Free 3, Pro 10). Move to Pro for 10, or email dev@alethi.dev about the Enterprise plan for a larger team."
	case "last_owner":
		return "An organization must keep at least one owner."
	case "owner_required":
		return "Only an organization owner can manage owner roles."
	case "bad_role":
		return "Role must be owner, admin, or member."
	case "bad_form":
		return "Invalid form submission."
	case "concurrent_change":
		return "Membership changed concurrently. Try again."
	case "no_customer":
		return "No billing account yet. Upgrade first."
	case "billing_disabled":
		return "Billing is not enabled on this server."
	default:
		return "Something went wrong. Try again."
	}
}

// orgRoleOptions lists the roles the viewer may assign: owners (and site
// admins) may grant owner; org admins only move people between admin and
// member.
func orgRoleOptions(canManageOwners bool) []string {
	if canManageOwners {
		return []string{registry.OrgRoleOwner, registry.OrgRoleAdmin, registry.OrgRoleMember}
	}
	return []string{registry.OrgRoleAdmin, registry.OrgRoleMember}
}

// orgRoleRank orders member rows owner < admin < member.
func orgRoleRank(role string) int {
	switch role {
	case registry.OrgRoleOwner:
		return 0
	case registry.OrgRoleAdmin:
		return 1
	default:
		return 2
	}
}
