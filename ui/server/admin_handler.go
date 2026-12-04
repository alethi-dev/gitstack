package server

import (
	"context"
	"net/http"
	"net/url"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// processStart anchors the uptime stat on the admin overview.
var processStart = time.Now()

// adminPageSize is how many rows the users and repos listings show per page.
const adminPageSize = 50

// adminPageQuery reads the 1-based ?page= param, defaulting to 1. Values
// beyond the last page are clamped later by adminPageBounds.
func adminPageQuery(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// adminPageBounds clamps a 1-based page against total rows and returns the
// slice bounds plus the resolved page and page count (always >= 1).
func adminPageBounds(total, page int) (start, end, current, pages int) {
	pages = max((total+adminPageSize-1)/adminPageSize, 1)
	current = min(max(page, 1), pages)
	start = (current - 1) * adminPageSize
	end = min(start+adminPageSize, total)
	return start, end, current, pages
}

// adminListParams is an admin listing's URL state apart from the page: the
// filter, segment, and sort params. Each is present only when it differs
// from its default, so every link the listing renders (segment tiles, sort
// headers, the pager) keeps the others and the canonical URLs stay short.
type adminListParams struct {
	base string
	v    url.Values
}

func newAdminListParams(base string) adminListParams {
	return adminListParams{base: base, v: url.Values{}}
}

// with returns a copy with key set to val, or removed when val is "".
func (p adminListParams) with(key, val string) adminListParams {
	v := make(url.Values, len(p.v)+1)
	for k, vals := range p.v {
		v[k] = append([]string(nil), vals...)
	}
	if val == "" {
		v.Del(key)
	} else {
		v.Set(key, val)
	}
	return adminListParams{base: p.base, v: v}
}

// get reads one param back ("" when absent).
func (p adminListParams) get(key string) string { return p.v.Get(key) }

// url renders the listing URL for page; page 1 omits the param.
func (p adminListParams) url(page int) string {
	if page > 1 {
		p = p.with("page", strconv.Itoa(page))
	}
	if enc := p.v.Encode(); enc != "" {
		return p.base + "?" + enc
	}
	return p.base
}

// adminPagerFor builds the footer pager for one page of a listing: the
// "Showing X to Y of N" range plus prev/next links that keep every filter
// and sort param. total is the filtered row count; start/end are the
// page's slice bounds from adminPageBounds.
func adminPagerFor(p adminListParams, start, end, total, current, pages int) views.AdminPager {
	pager := views.AdminPager{Page: current, Pages: pages, Total: total}
	if total > 0 {
		pager.First, pager.Last = start+1, end
	}
	if current > 1 {
		pager.PrevURL = p.url(current - 1)
	}
	if current < pages {
		pager.NextURL = p.url(current + 1)
	}
	return pager
}

// requireAdmin loads the session user and 404s (not 403s, matching the
// private bugs board) unless they are an admin. It returns the admin, or
// ok=false after writing the response.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (user *users.User, csrf string, ok bool) {
	user, csrf, _ = s.currentUser(r)
	if user == nil || !user.IsAdmin {
		s.renderNotFound(w, r)
		return nil, "", false
	}
	return user, csrf, true
}

// handleAdminOverview serves the status board. It renders from the cached
// health snapshot; ?refresh=1 (the header's Refresh control) re-reads it.
func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var snap adminhealth.Snapshot
	if r.URL.Query().Get("refresh") == "1" {
		snap = s.adminHealth.Refresh(ctx)
	} else {
		snap = s.adminHealth.Get(ctx)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminOverviewPage(s.adminHeader(r, csrf, snap), s.adminOverviewData(ctx, snap)).Render(ctx, w)
}

// adminPageHeader is the header for the non-overview admin pages, built from
// the cached health snapshot.
func (s *Server) adminPageHeader(r *http.Request, csrf string) views.AdminHeader {
	return s.adminHeader(r, csrf, s.adminHealth.Get(r.Context()))
}

func (s *Server) handleAdminFeedback(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	data := s.adminFeedbackData(r.Context(), q.Get("status"), q.Get("kind"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminFeedbackPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

// adminFeedbackStatuses are the status filter's segments, in order.
var adminFeedbackStatuses = []struct{ key, label string }{
	{views.AdminFeedbackAwaiting, "Awaiting reply"},
	{views.AdminFeedbackAnswered, "Answered"},
	{views.AdminFeedbackResolved, "Resolved"},
	{views.AdminFeedbackArchived, "Archived"},
}

// adminFeedbackStatusOf is the status filter an active item falls under:
// resolved, else answered once it has a reply, else awaiting one (the
// rule adminFeedbackAwaiting counts by).
func adminFeedbackStatusOf(item feedback.Item) string {
	switch {
	case item.Status == feedback.StatusResolved:
		return views.AdminFeedbackResolved
	case item.Response != "":
		return views.AdminFeedbackAnswered
	default:
		return views.AdminFeedbackAwaiting
	}
}

// adminFeedbackData builds the Feedback page for one status filter
// (?status=, awaiting when unknown or empty) and kind (?kind=bug|feature,
// both when empty): the segment counts, which follow the kind, and the
// matching reports. Active reports read newest first; archived ones keep
// ListArchived's most-recently-archived-first order.
func (s *Server) adminFeedbackData(ctx context.Context, status, kind string) views.AdminFeedbackData {
	switch status {
	case views.AdminFeedbackAnswered, views.AdminFeedbackResolved, views.AdminFeedbackArchived:
	default:
		status = views.AdminFeedbackAwaiting
	}
	if kind != string(feedback.KindBug) && kind != string(feedback.KindFeature) {
		kind = ""
	}
	data := views.AdminFeedbackData{Status: status, Kind: kind}
	counts := map[string]int{}
	var shown []feedback.Item
	add := func(item feedback.Item, st string) {
		if kind != "" && string(item.Kind) != kind {
			return
		}
		counts[st]++
		if st == status {
			shown = append(shown, item)
		}
	}
	for _, item := range s.opts.Feedback.List(ctx) {
		add(item, adminFeedbackStatusOf(item))
	}
	for _, item := range s.opts.Feedback.ListArchived(ctx) {
		add(item, views.AdminFeedbackArchived)
	}
	if status != views.AdminFeedbackArchived {
		sort.SliceStable(shown, func(i, j int) bool { return shown[i].CreatedAt > shown[j].CreatedAt })
	}
	for _, st := range adminFeedbackStatuses {
		data.Segments = append(data.Segments, views.AdminSegment{
			Key:      st.key,
			Label:    st.label,
			Count:    counts[st.key],
			URL:      adminFeedbackURL(st.key, kind),
			Selected: st.key == status,
		})
	}
	data.KindOptions = []views.AdminSelectOption{
		{Value: "", Label: "Bugs and features", Selected: kind == ""},
		{Value: string(feedback.KindBug), Label: "Bugs", Selected: kind == string(feedback.KindBug)},
		{Value: string(feedback.KindFeature), Label: "Features", Selected: kind == string(feedback.KindFeature)},
	}
	for _, item := range shown {
		data.Rows = append(data.Rows, s.adminFeedbackRow(ctx, item, status == views.AdminFeedbackArchived))
	}
	return data
}

// adminFeedbackURL is the page for a status and kind, leaving out the
// defaults so the plain /admin/feedback is the awaiting list.
func adminFeedbackURL(status, kind string) string {
	q := url.Values{}
	if status != views.AdminFeedbackAwaiting {
		q.Set("status", status)
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	if len(q) == 0 {
		return "/admin/feedback"
	}
	return "/admin/feedback?" + q.Encode()
}

// adminFeedbackRow is one report as the page shows it.
func (s *Server) adminFeedbackRow(ctx context.Context, item feedback.Item, archived bool) views.AdminFeedbackRow {
	row := views.AdminFeedbackRow{
		ID:                 item.ID,
		ShortID:            adminFeedbackShortID(item.ID),
		Kind:               string(item.Kind),
		Title:              item.Title,
		Details:            item.Details,
		CreatedAt:          item.CreatedAt,
		Age:                adminFeedbackAgo(item.CreatedAt),
		Page:               item.Page,
		Build:              adminFeedbackBuild(item.Build),
		BuildFull:          item.Build,
		UserAgent:          item.UserAgent,
		GSVersion:          item.GSVersion,
		Response:           item.Response,
		RespondedAt:        item.RespondedAt,
		RespondedAge:       adminFeedbackAgo(item.RespondedAt),
		VoteCount:          item.VoteCount(),
		ScreenshotAttached: item.Screenshot != "",
		Status:             item.Status,
		Visibility:         item.Visibility,
	}
	if archived {
		row.ArchivedAge = adminFeedbackAgo(item.ArchivedAt)
	}
	row.Author, row.AuthorLabel, row.AuthorTitle = s.adminFeedbackPerson(ctx, item.AuthorULID)
	if item.Response != "" {
		_, row.Responder, _ = s.adminFeedbackPerson(ctx, item.ResponderULID)
	}
	if item.UserAgent != "" {
		row.Browser = browserLabel(item.UserAgent)
	}
	for _, voter := range item.VoterULIDs {
		_, label, _ := s.adminFeedbackPerson(ctx, voter)
		row.Voters = append(row.Voters, label)
	}
	return row
}

// adminFeedbackPerson is how a report names a person: their handle (for
// the link to their admin page, "" when there is no account), "@handle"
// ("anonymous", or the raw ULID of a deleted account, otherwise), and the
// full adminUserLabel as the tooltip.
func (s *Server) adminFeedbackPerson(ctx context.Context, ulid string) (handle, label, title string) {
	if ulid == "" {
		return "", "anonymous", ""
	}
	user, ok := s.opts.Users.ByULID(ctx, ulid)
	if !ok {
		return "", ulid, ""
	}
	return user.Handle, "@" + user.Handle, adminUserLabel(user)
}

// adminFeedbackShortID is the end of a report's ULID, its random part, so
// reports filed close together still read apart.
func adminFeedbackShortID(id string) string {
	if len(id) > 6 {
		return id[len(id)-6:]
	}
	return id
}

// adminFeedbackAgo is an RFC3339 time as "2d ago", the raw value when it
// does not parse, "" when empty.
func adminFeedbackAgo(rfc3339 string) string {
	if rfc3339 == "" {
		return ""
	}
	if ago := relativeAgo(rfc3339); ago != "" {
		return ago
	}
	return rfc3339
}

// adminFeedbackBuild is a report's build as the context line shows it: the
// commit of a stamped build ID (<release>+YYYY.MM.DD.<sha7>), else the
// build as recorded.
func adminFeedbackBuild(build string) string {
	if i := strings.LastIndexByte(build, '.'); i >= 0 && strings.Contains(build, "+") {
		return build[i+1:]
	}
	return build
}

// handleAdminFeedbackRespond serves POST /admin/feedback/{id}/respond: it
// overwrites the item's public response with the acting admin as responder
// (and resolves the item too for Send and resolve, resolve=1), then
// re-renders the list.
func (s *Server) handleAdminFeedbackRespond(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not parse form", http.StatusBadRequest)
		return
	}
	if _, err := s.opts.Feedback.Respond(r.Context(), id, feedback.RespondInput{
		Response:      r.FormValue("response"),
		ResponderULID: user.ULID,
	}); err != nil {
		http.Error(w, "could not save response", http.StatusUnprocessableEntity)
		return
	}
	s.auditFeedback(r, user, "feedback.respond", id, nil)
	if r.FormValue("resolve") == "1" {
		if err := s.opts.Feedback.SetStatus(r.Context(), id, feedback.StatusResolved); err != nil {
			http.Error(w, "reply saved, resolve failed", http.StatusConflict)
			return
		}
		s.auditFeedback(r, user, "feedback.resolve", id, nil)
	}
	s.renderAdminFeedbackResult(w, r, csrf)
}

// handleAdminFeedbackResolve serves POST /admin/feedback/{id}/resolve.
func (s *Server) handleAdminFeedbackResolve(w http.ResponseWriter, r *http.Request) {
	s.adminFeedbackSetStatus(w, r, feedback.StatusResolved, "feedback.resolve")
}

// handleAdminFeedbackReopen serves POST /admin/feedback/{id}/reopen.
func (s *Server) handleAdminFeedbackReopen(w http.ResponseWriter, r *http.Request) {
	s.adminFeedbackSetStatus(w, r, feedback.StatusOpen, "feedback.reopen")
}

// adminFeedbackSetStatus is the shared body of the resolve/reopen handlers:
// flip the item's status, audit it, and re-render the list.
func (s *Server) adminFeedbackSetStatus(w http.ResponseWriter, r *http.Request, status, action string) {
	user, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.opts.Feedback.SetStatus(r.Context(), id, status); err != nil {
		http.Error(w, "status update failed", http.StatusConflict)
		return
	}
	s.auditFeedback(r, user, action, id, nil)
	s.renderAdminFeedbackResult(w, r, csrf)
}

// handleAdminFeedbackArchive serves POST /admin/feedback/{id}/archive: it
// soft-deletes the item (recoverable via Restore) and re-renders the list,
// from which the item has now gone.
func (s *Server) handleAdminFeedbackArchive(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.opts.Feedback.Archive(r.Context(), id); err != nil {
		http.Error(w, "archive failed", http.StatusConflict)
		return
	}
	s.auditFeedback(r, user, "feedback.archive", id, nil)
	s.renderAdminFeedbackResult(w, r, csrf)
}

// handleAdminFeedbackRestore serves POST /admin/feedback/{id}/restore: it
// returns an archived item to its status and re-renders the archived list,
// from which the item has now gone.
func (s *Server) handleAdminFeedbackRestore(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.opts.Feedback.Restore(r.Context(), id); err != nil {
		http.Error(w, "restore failed", http.StatusConflict)
		return
	}
	s.auditFeedback(r, user, "feedback.restore", id, nil)
	s.renderAdminFeedbackResult(w, r, csrf)
}

// renderAdminFeedbackResult re-renders the list after a mutation, with the
// filter the form carried (status, kind): the fragment for htmx requests,
// the full page otherwise (mirroring renderInvitesResult).
func (s *Server) renderAdminFeedbackResult(w http.ResponseWriter, r *http.Request, csrf string) {
	data := s.adminFeedbackData(r.Context(), r.FormValue("status"), r.FormValue("kind"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if isHTMX(r) {
		_ = views.AdminFeedbackSections(data).Render(r.Context(), w)
		return
	}
	_ = views.AdminFeedbackPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

// auditFeedback records a privileged feedback mutation in the admin audit log,
// attributed to the acting admin, with the same action names the CLI/JSON API
// use. Nil-safe: skipped when no audit hook is wired (tests, deployments
// without it) or the user is somehow absent, mirroring auditOrgMembers.
func (s *Server) auditFeedback(r *http.Request, user *users.User, action, id string, args map[string]any) {
	if s.opts.Audit == nil || user == nil {
		return
	}
	s.opts.Audit(r.Context(), user.ULID, action, "feedback", id, args)
}

// adminUserLabel is a user as admin pages name them in full: "handle
// (Display Name) <email>".
func adminUserLabel(user *users.User) string {
	label := user.Handle
	if user.DisplayName != "" && user.DisplayName != user.Handle {
		label += " (" + user.DisplayName + ")"
	}
	if user.Email != "" {
		label += " <" + user.Email + ">"
	}
	return label
}

// adminOrgSeatStats lists every org namespace with its seat count (a seat =
// a distinct org member), ordered by handle. Empty when the server has no
// orgs — the overview then skips the block entirely. An org whose seat count
// fails to read is logged and omitted from the list (best-effort diagnostic
// display) rather than failing the whole overview page.
func (s *Server) adminOrgSeatStats(ctx context.Context) []views.AdminStat {
	if s.opts.OrgNamespaces == nil || s.opts.OrgMembers == nil {
		return nil
	}
	orgs := s.opts.OrgNamespaces.All(ctx)
	sort.Slice(orgs, func(i, j int) bool { return orgs[i].Handle < orgs[j].Handle })
	stats := make([]views.AdminStat, 0, len(orgs))
	for _, o := range orgs {
		seats, err := s.opts.OrgMembers.CountByOrg(ctx, o.Handle)
		if err != nil {
			log.ErrorContext(ctx, "admin overview: count org members", "org", o.Handle, "err", err)
			continue
		}
		stats = append(stats, views.AdminStat{Label: o.Handle, Value: pluralCount(seats, "seat", "seats")})
	}
	return stats
}

// buildVCSInfo is the binary's commit and build time: the link-time stamp
// when there is one, else Go's embedded VCS info (local builds from a
// checkout), else "unknown".
func buildVCSInfo() (revision, buildTime, modified string) {
	if buildinfo.Commit != "unknown" && buildinfo.Commit != "" {
		revision = buildinfo.Commit
		if len(revision) > 12 {
			revision = revision[:12]
		}
		return revision, buildinfo.Date, ""
	}
	revision, buildTime = "unknown", "unknown"
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return revision, buildTime, ""
	}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
			if len(revision) > 12 {
				revision = revision[:12]
			}
		case "vcs.time":
			buildTime = setting.Value
		case "vcs.modified":
			if setting.Value == "true" {
				modified = " (dirty)"
			}
		}
	}
	return revision, buildTime, modified
}
