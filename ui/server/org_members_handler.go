package server

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The org's members page (/{org}/-/members): every member as a searchable,
// paged table with their role and join date. Membership is shown to the
// org's members and site admins, like the org home's Members panel; anyone
// else gets a 404, so the page doesn't confirm who belongs to the org.

// orgMembersPageSize is how many members one page of the table shows.
const orgMembersPageSize = 25

// orgMembersQuery is the table state the URL carries.
type orgMembersQuery struct {
	Role string // views.OrgMembersRole*, "" for every member
	Q    string
	Sort string // views.OrgMembersSort*
	Page int
}

// parseOrgMembersQuery reads the table state from the URL, dropping values
// it doesn't know.
func parseOrgMembersQuery(v url.Values) orgMembersQuery {
	q := orgMembersQuery{Sort: views.OrgMembersSortRole, Page: 1}
	switch r := v.Get("role"); r {
	case views.OrgMembersRoleOwner, views.OrgMembersRoleAdmin, views.OrgMembersRoleMember:
		q.Role = r
	}
	switch s := v.Get("sort"); s {
	case views.OrgMembersSortName, views.OrgMembersSortJoined:
		q.Sort = s
	}
	q.Q = strings.TrimSpace(v.Get("q"))
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 1 {
		q.Page = n
	}
	return q
}

// orgMembersListURL links base with q, leaving defaults out of the URL.
func orgMembersListURL(base string, q orgMembersQuery) string {
	v := url.Values{}
	if q.Role != "" {
		v.Set("role", q.Role)
	}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if q.Sort != views.OrgMembersSortRole {
		v.Set("sort", q.Sort)
	}
	if q.Page > 1 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

// orgMemberEntry is one member before rendering.
type orgMemberEntry struct {
	Handle      string
	DisplayName string
	AvatarURL   string
	Role        string
	You         bool
	Joined      time.Time // zero when unknown
}

// orgMemberEntries resolves the org's members to users, dropping any whose
// user is gone (there is no page to link to).
func (s *Server) orgMemberEntries(ctx context.Context, org string, viewer *users.User) []orgMemberEntry {
	members := s.opts.OrgMembers.ListByOrg(ctx, org)
	out := make([]orgMemberEntry, 0, len(members))
	for _, m := range members {
		u, found := s.opts.Users.ByULID(ctx, m.UserULID)
		if !found {
			continue
		}
		e := orgMemberEntry{
			Handle:      u.Handle,
			DisplayName: u.DisplayName,
			AvatarURL:   u.GitHubAvatarURL,
			Role:        m.Role,
			You:         viewer != nil && m.UserULID == viewer.ULID,
		}
		if t, ok := parseSettingsTime(m.CreatedAt); ok {
			e.Joined = t
		}
		out = append(out, e)
	}
	sortOrgMembers(out, views.OrgMembersSortRole)
	return out
}

// sortOrgMembers orders entries: by role (owner, admin, member) then handle,
// by handle alone, or newest join first.
func sortOrgMembers(es []orgMemberEntry, by string) {
	sort.SliceStable(es, func(i, j int) bool {
		switch by {
		case views.OrgMembersSortName:
		case views.OrgMembersSortJoined:
			if !es[i].Joined.Equal(es[j].Joined) {
				return es[i].Joined.After(es[j].Joined)
			}
		default:
			if ri, rj := orgRoleRank(es[i].Role), orgRoleRank(es[j].Role); ri != rj {
				return ri < rj
			}
		}
		return es[i].Handle < es[j].Handle
	})
}

// matchesOrgMemberQuery reports whether e's handle or display name contains
// q, ignoring case.
func matchesOrgMemberQuery(e orgMemberEntry, q string) bool {
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	return strings.Contains(strings.ToLower(e.Handle), q) || strings.Contains(strings.ToLower(e.DisplayName), q)
}

// buildOrgMembersTable is the page's table with its role tabs and pager.
func buildOrgMembersTable(org string, q orgMembersQuery, entries []orgMemberEntry, now time.Time) views.OrgMembersTable {
	base := views.OrgMembersURL(org)
	var searched []orgMemberEntry
	roleCounts := map[string]int{}
	for _, e := range entries {
		if matchesOrgMemberQuery(e, q.Q) {
			searched = append(searched, e)
			roleCounts[e.Role]++
		}
	}

	out := views.OrgMembersTable{BaseURL: base, Role: q.Role, Query: q.Q, Sort: q.Sort}
	for _, tab := range []struct{ key, label string }{
		{"", "All"},
		{views.OrgMembersRoleOwner, "Owners"},
		{views.OrgMembersRoleAdmin, "Admins"},
		{views.OrgMembersRoleMember, "Members"},
	} {
		n := roleCounts[tab.key]
		if tab.key == "" {
			n = len(searched)
		}
		tq := orgMembersQuery{Role: tab.key, Q: q.Q, Sort: q.Sort, Page: 1}
		out.Roles = append(out.Roles, views.StacksTab{
			Key: tab.key, Label: tab.label, URL: orgMembersListURL(base, tq),
			Count: n, Active: tab.key == q.Role,
		})
	}

	var matched []orgMemberEntry
	for _, e := range searched {
		if q.Role == "" || e.Role == q.Role {
			matched = append(matched, e)
		}
	}
	sortOrgMembers(matched, q.Sort)

	total := len(matched)
	out.Total = total
	out.TotalPages = max(1, (total+orgMembersPageSize-1)/orgMembersPageSize)
	q.Page = min(max(q.Page, 1), out.TotalPages)
	out.Page = q.Page
	out.URL = orgMembersListURL(base, q)
	start := (q.Page - 1) * orgMembersPageSize
	end := min(start+orgMembersPageSize, total)
	if total > 0 {
		out.From, out.To = start+1, end
	}
	pageURL := func(n int) string {
		pq := q
		pq.Page = n
		return orgMembersListURL(base, pq)
	}
	out.Pages = pagerLinks(q.Page, out.TotalPages, pageURL)
	if q.Page > 1 {
		out.PrevURL = pageURL(q.Page - 1)
	}
	if q.Page < out.TotalPages {
		out.NextURL = pageURL(q.Page + 1)
	}

	for _, e := range matched[start:end] {
		row := views.OrgMembersRow{
			Handle: e.Handle, DisplayName: e.DisplayName, AvatarURL: e.AvatarURL,
			Role: e.Role, You: e.You,
		}
		if !e.Joined.IsZero() {
			row.Joined = agoLabel(e.Joined, now)
			row.JoinedTitle = e.Joined.UTC().Format("2006-01-02 15:04 UTC")
		}
		out.Rows = append(out.Rows, row)
	}
	if total == 0 {
		if q.Q != "" {
			out.EmptyMessage = "No member matches \"" + q.Q + "\"."
		} else {
			out.EmptyMessage = "No members with this role."
		}
	}
	return out
}

// orgMembersVisible reports whether viewer may see org's membership: its
// members and site admins.
func orgMembersVisible(viewer *users.User, org string) bool {
	if viewer == nil {
		return false
	}
	_, member := viewer.OrgMemberships[org]
	return member || viewer.IsAdmin
}

// handleOrgMembers serves GET /{ns}/-/members, the org's members page, or
// its table region (role tabs out of band) for an htmx navigation that
// targets views.OrgMembersTableTarget (search, sort, page).
func (s *Server) handleOrgMembers(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		s.renderNotFound(w, r)
		return
	}
	org, found := s.opts.OrgNamespaces.ByHandle(r.Context(), ns)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	viewer, csrf, authed := s.currentUser(r)
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(views.OrgMembersURL(org.Handle)), http.StatusFound)
		return
	}
	if !orgMembersVisible(viewer, org.Handle) {
		s.renderNotFound(w, r)
		return
	}
	ctx := r.Context()
	q := parseOrgMembersQuery(r.URL.Query())
	table := buildOrgMembersTable(org.Handle, q, s.orgMemberEntries(ctx, org.Handle, viewer), time.Now())

	w.Header().Add("Vary", "HX-Request, HX-Target")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == views.OrgMembersTableTarget {
		// The toolbar form submits every field, defaults and empties
		// included; the address bar shows the view's short URL instead.
		if r.URL.RequestURI() != table.URL {
			w.Header().Set("HX-Replace-Url", table.URL)
		}
		_ = views.OrgMembersTableFragment(table).Render(ctx, w)
		return
	}
	data := views.OrgMembersPageData{Org: org.Handle, CSRF: csrf, List: table, Error: orgLeaveErrMessage(r.URL.Query().Get("err"))}
	role, member := viewer.OrgMemberships[org.Handle]
	if viewer.IsAdmin || role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin {
		data.ManageURL = "/" + url.PathEscape(org.Handle) + "/-/settings#members"
	}
	if member {
		data.LeaveURL = views.OrgMembersLeaveURL(org.Handle)
		if role == registry.OrgRoleOwner && s.soleOrgOwner(ctx, org.Handle) {
			data.LeaveBlocked = orgLeaveErrMessage("last_owner")
		}
	}
	_ = views.OrgMembersPage(data).Render(ctx, w)
}

// soleOrgOwner reports whether org has exactly one owner. An unknown count
// reads as false: the leave itself is guarded, so a wrong guess only means
// the refusal comes after the click.
func (s *Server) soleOrgOwner(ctx context.Context, org string) bool {
	n, err := s.opts.OrgMembers.CountOwners(ctx, org)
	if err != nil {
		log.ErrorContext(ctx, "ui org members owner count", "org", org, "err", err)
		return false
	}
	return n <= 1
}

// handleOrgMembersLeave serves POST /{ns}/-/members/leave: the viewer
// leaves the org. Success goes to the dashboard, since the members page is
// no longer theirs to see; a refusal comes back to the members page.
func (s *Server) handleOrgMembersLeave(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		s.renderNotFound(w, r)
		return
	}
	viewer, _, authed := s.currentUser(r)
	if !authed {
		hxRedirect(w, r, "/login?next="+url.QueryEscape(views.OrgMembersURL(ns)))
		return
	}
	org, found := s.opts.OrgNamespaces.ByHandle(r.Context(), ns)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	if _, member := viewer.OrgMemberships[org.Handle]; !member {
		s.renderNotFound(w, r)
		return
	}
	if err := namespace.LeaveOrg(r.Context(), s.opts.OrgMembers, org.Handle, viewer.ULID); err != nil {
		code := orgSettingsErrCode(r.Context(), err)
		hxRedirect(w, r, views.OrgMembersURL(org.Handle)+"?err="+url.QueryEscape(code))
		return
	}
	s.auditOrgMembers(r, viewer, "org.member.leave", org.Handle, map[string]any{"handle": viewer.Handle})
	hxRedirect(w, r, "/")
}

// orgLeaveErrMessage is the members page's banner for a failed leave.
func orgLeaveErrMessage(code string) string {
	switch code {
	case "":
		return ""
	case "last_owner":
		return "You're the only owner. Make someone else an owner before you leave."
	case "concurrent_change":
		return "Your role changed while you were leaving. Try again."
	case "member_not_found":
		return "You're not a member of this organization."
	default:
		return "Couldn't leave the organization. Try again."
	}
}
