package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Admin users section: GET /admin/users (every account as a segmented,
// sortable table, with its sign-in methods) and GET /admin/users/{handle}
// (one account: its contact email, sign-in methods, plan, commit identity
// and invites, its devices and sessions, personal repos, the feedback it
// sent, and its access).

// adminUserSegments are the /admin/users segment keys, the default first.
var adminUserSegments = []string{"all", "active", "new", "dormant", "admins", "disabled"}

// adminUserSegmentLabels name the segments in the filter.
var adminUserSegmentLabels = map[string]string{
	"all": "All", "active": "Active", "new": "New", "dormant": "Dormant",
	"admins": "Admins", "disabled": "Disabled",
}

// adminUserSorts are the sorts ?sort= takes, the default (last seen, most
// recent first) first. signin has no column; its links keep working.
var adminUserSorts = []adminSortSpec{
	{key: "seen", defaultDesc: true},
	{key: "signin", defaultDesc: true},
	{key: "joined", defaultDesc: true},
	{key: "handle"},
	{key: "repos", defaultDesc: true},
}

// adminUserPlans are the ?plan= values: the stored tiers.
var adminUserPlans = []string{"free", "pro", "max"}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	lq := parseAdminListQuery(r, adminUserSegments, adminUserSorts)
	plan := adminParamOneOf(r.URL.Query().Get("plan"), adminUserPlans...)
	data := s.adminUsersData(r.Context(), lq, plan, time.Now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminUsersPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

// adminUserEntry is one account with the facts the table filters and sorts
// on, parsed once.
type adminUserEntry struct {
	adminstate.UserSummary
	tier  string
	repos int
	// seen is the later of the devices' last call and the last browser
	// sign-in: the Last seen column, and what Active and Dormant judge.
	// Zero when neither is recorded.
	seen    time.Time
	signin  time.Time // zero when no sign-in is recorded
	created time.Time // zero when unparseable
}

// adminUserInSegment reports whether u belongs to segment as of now.
func adminUserInSegment(u adminUserEntry, segment string, now time.Time) bool {
	switch segment {
	case "active":
		return !u.seen.IsZero() && now.Sub(u.seen) <= 7*24*time.Hour
	case "new":
		return !u.created.IsZero() && now.Sub(u.created) <= 7*24*time.Hour
	case "dormant":
		return u.seen.IsZero() || now.Sub(u.seen) > 30*24*time.Hour
	case "admins":
		return u.IsAdmin
	case "disabled":
		return u.Disabled
	default:
		return true
	}
}

// adminUsersData builds the users table. Segment counts span every account;
// the rows are the accounts in the selected segment, on the selected plan,
// and matching q (a case-insensitive substring of handle or email), sorted
// and cut to the requested page (out-of-range pages clamp to the last one).
// Plans and repo counts come from AdminNamespaces, best-effort: without it
// every account reads Free with no repos. A missing AdminUsers provider or
// failed read degrades to the unavailable state, logged, never a failed
// page.
func (s *Server) adminUsersData(ctx context.Context, lq adminListQuery, plan string, now time.Time) views.AdminUsersData {
	data := views.AdminUsersData{Query: lq.q}
	if m, ok := s.signInMethods().Get(methods.OIDC); ok {
		data.OIDCLabel = m.Label()
	}
	if s.opts.AdminUsers == nil {
		data.Unavailable = true
		return data
	}
	users, err := s.opts.AdminUsers(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin users: list", "err", err)
		data.Unavailable = true
		return data
	}
	facts := s.adminNamespaceFacts(ctx)
	latest := s.adminLatestGS()

	entries := make([]adminUserEntry, 0, len(users))
	for _, u := range users {
		e := adminUserEntry{UserSummary: u, tier: "free"}
		if f, ok := facts[u.Handle]; ok {
			e.tier, e.repos = f.Tier, f.Repos
		}
		e.seen, _ = parseSettingsTime(u.LastSeenAt)
		e.signin, _ = parseSettingsTime(u.LastSignInAt)
		if e.signin.After(e.seen) {
			e.seen = e.signin
		}
		e.created, _ = parseSettingsTime(u.CreatedAt)
		entries = append(entries, e)
	}
	data.Total = len(entries)

	params := lq.params("/admin/users", adminUserSorts, adminUserSegments, "plan", plan)
	for _, seg := range adminUserSegments {
		n := 0
		for _, e := range entries {
			if adminUserInSegment(e, seg, now) {
				n++
			}
		}
		link := params.with("segment", "")
		if seg != adminUserSegments[0] {
			link = link.with("segment", seg)
		}
		data.Segments = append(data.Segments, views.AdminSegment{
			Key: seg, Label: adminUserSegmentLabels[seg], Count: n, URL: link.url(1), Selected: seg == lq.segment,
		})
	}

	data.Plans = []views.AdminSelectOption{{Value: "", Label: "Any plan", Selected: plan == ""}}
	for _, t := range adminUserPlans {
		data.Plans = append(data.Plans, views.AdminSelectOption{Value: t, Label: adminPlanLabel(t), Selected: plan == t})
	}
	data.Hidden = adminHiddenFor(params, "plan")

	q := strings.ToLower(lq.q)
	var rows []adminUserEntry
	for _, e := range entries {
		if !adminUserInSegment(e, lq.segment, now) || (plan != "" && e.tier != plan) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Handle), q) && !strings.Contains(strings.ToLower(e.Email), q) {
			continue
		}
		rows = append(rows, e)
	}
	sortAdminUsers(rows, lq.sort, lq.desc)
	data.Matches = len(rows)

	data.Columns = adminColumns(params, lq, adminUserSorts, []views.AdminColumn{
		{Key: "handle", Label: "User"},
		{Key: "methods", Label: "Sign-in"},
		{Key: "plan", Label: "Plan"},
		{Key: "repos", Label: "Repos", Numeric: true},
		{Key: "cli", Label: "CLI"},
		{Key: "seen", Label: "Last seen"},
		{Key: "joined", Label: "Joined"},
		{Key: "open", Label: "Open", Hidden: true},
	})

	start, end, current, pages := adminPageBounds(len(rows), lq.page)
	for _, e := range rows[start:end] {
		data.Rows = append(data.Rows, adminUserRow(e, latest, now))
	}
	data.Pager = adminPagerFor(params, start, end, len(rows), current, pages)
	return data
}

// sortAdminUsers orders the rows by key; handle breaks ties (always A to Z)
// so paging is stable. Never-seen accounts sort as the oldest activity, and
// accounts with no recorded sign-in as the oldest sign-in.
func sortAdminUsers(rows []adminUserEntry, key string, desc bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		var c int
		switch key {
		case "joined":
			c = a.created.Compare(b.created)
		case "handle":
			c = cmp.Compare(a.Handle, b.Handle)
		case "repos":
			c = cmp.Compare(a.repos, b.repos)
		case "signin":
			c = a.signin.Compare(b.signin)
		default:
			c = a.seen.Compare(b.seen)
		}
		if desc {
			c = -c
		}
		if c == 0 {
			return a.Handle < b.Handle
		}
		return c < 0
	})
}

// adminUserRow formats one account for the table; latest is the newest gs
// release, "" when unknown.
func adminUserRow(e adminUserEntry, latest string, now time.Time) views.AdminUserRow {
	row := views.AdminUserRow{
		Handle:   e.Handle,
		Email:    e.Email,
		IsAdmin:  e.IsAdmin,
		Disabled: e.Disabled,
		Methods:  e.Methods,
		Tier:     e.tier,
		Repos:    e.repos,
	}
	switch {
	case e.Devices == 0:
		row.CLI = "never"
	case e.GSVersion == "":
		row.CLI = "-"
	default:
		row.CLI = "gs " + e.GSVersion
		row.CLIOld = adminGSOld(e.GSVersion, latest)
	}
	switch {
	case e.seen.IsZero():
		row.LastSeen, row.Activity = "never", "never"
	default:
		row.LastSeen = adminRelative(e.seen, now)
		row.LastSeenTitle = adminFullTime(e.seen)
		switch age := now.Sub(e.seen); {
		case age <= 24*time.Hour:
			row.Activity = "day"
		case age <= 30*24*time.Hour:
			row.Activity = "month"
		default:
			row.Activity = "old"
		}
	}
	row.Joined, row.JoinedTitle = adminDateCell(e.CreatedAt)
	return row
}

// adminLatestGS is the newest gs release this server supports, the one a
// user should run, "" when the release check is unwired or learned none.
func (s *Server) adminLatestGS() string {
	if s.opts.Releases == nil {
		return ""
	}
	return s.opts.Releases.Latest()
}

// adminGSOld reports whether gs version v is older than latest. Versions
// that do not parse (a dev build) never are.
func adminGSOld(v, latest string) bool {
	return latest != "" && protocol.Compare(v, latest) < 0
}

// adminPlanLabel is the user-facing plan name; the stored "max" tier is
// Enterprise everywhere in the UI.
func adminPlanLabel(tier string) string {
	switch tier {
	case "pro":
		return "Pro"
	case "max":
		return "Enterprise"
	default:
		return "Free"
	}
}

// adminNamespaceFacts reads the per-namespace plan/repo/org facts,
// best-effort: a missing provider or failed read (logged) yields an empty
// map, which reads as every namespace free, empty, and a user.
func (s *Server) adminNamespaceFacts(ctx context.Context) map[string]adminstate.NamespaceFacts {
	if s.opts.AdminNamespaces == nil {
		return nil
	}
	facts, err := s.opts.AdminNamespaces(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin: namespace facts", "err", err)
		return nil
	}
	return facts
}

func (s *Server) handleAdminUserDetail(w http.ResponseWriter, r *http.Request) {
	viewer, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	data, status := s.adminUserDetailData(r, viewer, chi.URLParam(r, "handle"))
	if status == http.StatusNotFound {
		// An unknown handle is a real 404, indistinguishable from any other
		// missing page.
		s.renderNotFound(w, r)
		return
	}
	// ?confirm= opens an action's confirm, back from re-authenticating.
	if c := r.URL.Query().Get("confirm"); slices.Contains(adminUserActions, c) {
		data.Actions.Confirm = c
	}
	s.renderAdminUserDetail(w, r, data, csrf)
}

// adminUserDetailData builds the user page for handle as viewer, the
// request's admin, sees it. A missing provider or a failed read is the
// unavailable state (logged); an unknown handle is 404.
func (s *Server) adminUserDetailData(r *http.Request, viewer *users.User, handle string) (views.AdminUserDetailData, int) {
	data := views.AdminUserDetailData{Handle: handle}
	if s.opts.AdminUserDetail == nil {
		data.Unavailable = true
		return data, http.StatusOK
	}
	rep, err := s.opts.AdminUserDetail(r.Context(), handle)
	if errors.Is(err, adminstate.ErrUserNotFound) {
		return data, http.StatusNotFound
	}
	if err != nil {
		log.ErrorContext(r.Context(), "admin user detail", "handle", handle, "err", err)
		data.Unavailable = true
		return data, http.StatusOK
	}
	s.fillAdminUserDetail(r, viewer, &data, rep, time.Now())
	return data, http.StatusOK
}

// fillAdminUserDetail fills data from the provider's report and the
// account's own records: its sign-in methods, live sessions and commit
// identity (the sign-in sections, docs/design/2026-11-01-sign-in.md
// "Pages and states"), its repos and the feedback it sent. r is the
// viewing admin's request, whose session is marked on the list, and viewer
// is that admin.
func (s *Server) fillAdminUserDetail(r *http.Request, viewer *users.User, data *views.AdminUserDetailData, rep *adminstate.UserReport, now time.Time) {
	ctx := r.Context()
	data.ULID = rep.ULID
	data.IsAdmin = rep.IsAdmin
	data.Disabled = rep.Disabled
	data.Tier = rep.Tier
	data.Joined, data.JoinedTitle = adminDateCell(rep.CreatedAt)
	data.LastSeen = "never"
	seen, _ := parseSettingsTime(rep.LastSeenAt)
	if t, ok := parseSettingsTime(rep.LastSignInAt); ok && t.After(seen) {
		seen = t
	}
	if !seen.IsZero() {
		data.LastSeen, data.LastSeenTitle = adminRelative(seen, now), adminFullTime(seen)
	}
	data.Email = views.AdminUserEmail{Address: rep.Email}
	data.RecoveryCodes = "none"
	if rc := rep.RecoveryCodes; rc.Total > 0 {
		data.RecoveryCodes = strconv.Itoa(rc.Left) + " of " + strconv.Itoa(rc.Total) + " left"
		if t, ok := parseSettingsTime(rc.CreatedAt); ok {
			data.RecoveryCodesTitle = "made " + adminFullTime(t)
		}
	}
	latest := s.adminLatestGS()
	for _, dev := range rep.DeviceList {
		row := views.AdminUserDeviceRow{
			Name: dev.Name, LastSeen: "never", LastSeenIP: dev.LastSeenIP,
			Version: dev.ClientVersion, Old: dev.ClientVersion != "" && adminGSOld(dev.ClientVersion, latest),
		}
		if t, ok := parseSettingsTime(dev.LastSeenAt); ok {
			row.LastSeen, row.LastSeenTitle = adminRelative(t, now), adminFullTime(t)
		}
		data.Devices = append(data.Devices, row)
	}
	data.Invites = s.adminUserInvites(ctx, data.Handle)
	data.Repos = s.adminUserRepos(rep.Repos)
	data.Feedback = s.adminUserFeedback(ctx, rep.ULID, now)

	user, ok := s.opts.Users.ByHandle(ctx, data.Handle)
	if !ok {
		return
	}
	data.Email = s.adminUserEmail(ctx, user, rep.Email)
	signIns, err := s.adminUserSignIns(ctx, user, now)
	if err != nil {
		log.ErrorContext(ctx, "admin user detail: identities", "handle", user.Handle, "err", err)
		return
	}
	data.Account = true
	data.SignIns = signIns
	data.Actions.Available = s.opts.AdminSetUserAccess != nil && s.opts.AdminSignOutUser != nil
	data.Actions.Self = viewer != nil && viewer.ULID == user.ULID
	data.SessionList = s.adminUserSessions(r, user, now)
	name, email := users.ResolveCommitIdentity(ctx, s.opts.Users, user, s.noreplyHost())
	data.Commit = views.AdminUserCommit{
		Name: name, Email: email, Kind: commitEmailKind(user, email),
		Chosen: user.CommitName != "" || user.CommitEmail != "",
	}
}

// adminUserEmail is the account's contact email (contactemail.Pick), one of
// its verified addresses, so Confirmed. With none, the account email shows
// unconfirmed when it can receive mail. A server without contact emails,
// or a failed read (logged), shows the account email unjudged.
func (s *Server) adminUserEmail(ctx context.Context, user *users.User, account string) views.AdminUserEmail {
	if !s.contactOn() {
		return views.AdminUserEmail{Address: account}
	}
	addr, err := s.opts.ContactEmails.Contact(ctx, user)
	if err != nil {
		log.ErrorContext(ctx, "admin user detail: contact email", "handle", user.Handle, "err", err)
		return views.AdminUserEmail{Address: account}
	}
	if addr != "" {
		return views.AdminUserEmail{Address: addr, Confirmed: true, Known: true}
	}
	if contactemail.Receives(account) {
		return views.AdminUserEmail{Address: account, Known: true}
	}
	return views.AdminUserEmail{Known: true}
}

// adminUserFeedback is the active feedback the user sent, newest first.
func (s *Server) adminUserFeedback(ctx context.Context, ulid string, now time.Time) []views.AdminUserFeedbackRow {
	if ulid == "" {
		return nil
	}
	var mine []feedback.Item
	for _, item := range s.opts.Feedback.List(ctx) {
		if item.AuthorULID == ulid {
			mine = append(mine, item)
		}
	}
	// RFC 3339 times in one zone order as strings.
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].CreatedAt > mine[j].CreatedAt })
	rows := make([]views.AdminUserFeedbackRow, 0, len(mine))
	for _, item := range mine {
		row := views.AdminUserFeedbackRow{
			ID: item.ID, Title: item.Title, Kind: "Feature", Visibility: item.Visibility,
			Awaiting: item.Status != feedback.StatusResolved && item.Response == "",
		}
		if item.Kind == feedback.KindBug {
			row.Kind = "Bug"
		}
		if t, ok := parseSettingsTime(item.CreatedAt); ok {
			row.Sent, row.SentTitle = adminRelative(t, now), adminFullTime(t)
		} else {
			row.Sent = "-"
		}
		rows = append(rows, row)
	}
	return rows
}

// adminUserSignIns lists the user's sign-in identities, labeled as the
// Settings section labels them (settingsSignInData): the method's name on
// this server, whether it works here, a passkey's lock, the host or issuer
// one it no longer offers was made for.
func (s *Server) adminUserSignIns(ctx context.Context, user *users.User, now time.Time) ([]views.AdminUserSignInRow, error) {
	ids, err := s.opts.Users.Identities(ctx, user.ULID)
	if err != nil {
		return nil, err
	}
	set := s.signInMethods()
	rows := make([]views.AdminUserSignInRow, 0, len(ids))
	for _, id := range ids {
		row := views.AdminUserSignInRow{Method: id.Method, Label: signInLabels[id.Method], Name: id.Name, Works: set.Works(id)}
		if m, ok := set.Get(id.Method); ok && (row.Works || id.Method != users.MethodOIDC) {
			row.Label = m.Label()
		}
		switch id.Method {
		case users.MethodPasskey:
			row.Locked = methods.IsLocked(id)
			if !row.Locked && !row.Works {
				row.For = id.Provider
			}
		case users.MethodOIDC:
			if !row.Works {
				row.For = id.Provider
			}
		case users.MethodGitHub:
			if gh := users.GitHubIdentity(user.GitHubID, ""); user.GitHubLogin != "" && gh.Subject == id.Subject {
				row.Name = user.GitHubLogin
			}
			if row.Name != "" {
				row.Name = "@" + row.Name
			}
		}
		row.Added, row.AddedTitle = adminDateCell(id.CreatedAt)
		if t, ok := parseSettingsTime(id.LastUsedAt); ok {
			row.LastUsed, row.UsedTitle = adminRelative(t, now), adminFullTime(t)
		} else {
			row.LastUsed = "never"
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// adminUserSessions lists the user's live browser sessions, newest sign-in
// first, marking the viewing admin's own: ByUser keys them by
// sessions.Key, so the cookie is hashed to find it.
func (s *Server) adminUserSessions(r *http.Request, user *users.User, now time.Time) []views.AdminUserSessionRow {
	var mine string
	if c, err := r.Cookie(sessions.CookieName); err == nil {
		mine = sessions.Key(c.Value)
	}
	type live struct {
		sessions.Session
		current bool
	}
	var list []live
	for key, sess := range s.opts.Sessions.ByUser(r.Context(), user.ULID) {
		list = append(list, live{Session: sess, current: key == mine})
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].AuthedAt.Equal(list[j].AuthedAt) {
			return list[i].AuthedAt.After(list[j].AuthedAt)
		}
		return list[i].ExpiresAt.After(list[j].ExpiresAt)
	})
	rows := make([]views.AdminUserSessionRow, 0, len(list))
	for _, l := range list {
		row := views.AdminUserSessionRow{Recovery: l.Recovery(), Current: l.current}
		if l.AuthedAt.IsZero() {
			// A session from before sign-in times were recorded.
			row.SignedIn = "-"
		} else {
			row.SignedIn, row.SignedInTitle = adminRelative(l.AuthedAt, now), adminFullTime(l.AuthedAt)
		}
		row.Expires, row.ExpiresTitle = adminHumanDate(l.ExpiresAt), adminFullTime(l.ExpiresAt)
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) renderAdminUserDetail(w http.ResponseWriter, r *http.Request, data views.AdminUserDetailData, csrf string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminUserDetailPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

// adminUserInvites reads the user's invite posture. Best-effort: a missing
// provider (invites disabled) hides the section, and a failed read is logged
// and hides it too rather than failing the page.
func (s *Server) adminUserInvites(ctx context.Context, handle string) *views.AdminUserInvites {
	if s.opts.AdminUserInvites == nil {
		return nil
	}
	inv, err := s.opts.AdminUserInvites(ctx, handle)
	if err != nil {
		log.ErrorContext(ctx, "admin user detail: invites", "handle", handle, "err", err)
		return nil
	}
	return inv
}

// adminUserRepos is the report's repos, the ones the user can reach with
// their role, each with its open reviews from the repos page's cached
// listing. The page never waits on that listing: while it is cold the
// counts show "-".
func (s *Server) adminUserRepos(repos []adminstate.UserRepo) []views.AdminUserRepoRow {
	open := map[string]int{}
	if s.adminRepoListings != nil {
		listings, _, _ := s.adminRepoListings.Peek()
		for _, l := range listings {
			if l.ReviewsKnown {
				open[l.Namespace+"/"+l.Name] = l.OpenReviews
			}
		}
	}
	rows := make([]views.AdminUserRepoRow, 0, len(repos))
	for _, rep := range repos {
		row := views.AdminUserRepoRow{
			Namespace: rep.Namespace, Name: rep.Name, Role: rep.Role,
			Visibility: rep.Visibility, OpenReviews: "-",
		}
		if n, ok := open[rep.Namespace+"/"+rep.Name]; ok {
			row.OpenReviews = strconv.Itoa(n)
		}
		rows = append(rows, row)
	}
	return rows
}
