package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/ui/views"
)

// loadAdminFacts reads every admin fact provider once for the health cache.
// A nil provider or a failed read leaves its facts nil (logged), which omits
// the checks and cards built from them rather than failing the page.
func (s *Server) loadAdminFacts(ctx context.Context) adminhealth.Facts {
	f := adminhealth.Facts{Process: adminhealth.Process{
		Revision:   s.adminRevision(),
		Uptime:     time.Since(processStart),
		Goroutines: runtime.NumGoroutine(),
	}}
	if p := s.opts.AdminStatus; p != nil {
		if st, err := p(ctx); err != nil {
			log.ErrorContext(ctx, "admin health: status", "err", err)
		} else {
			f.Status = st
		}
	}
	if p := s.opts.AdminActivity; p != nil {
		if rep, err := p(ctx); err != nil {
			log.ErrorContext(ctx, "admin health: activity", "err", err)
		} else {
			f.Activity = &rep
		}
	}
	if p := s.opts.AdminSignup; p != nil {
		sg := p(ctx)
		f.Signup = &sg
	}
	if p := s.opts.AdminBilling; p != nil {
		// A failed read is logged by the provider; billing is then omitted.
		if b, err := p(ctx); err == nil {
			f.Billing = b
		}
	}
	return f
}

// adminRevision is the build named in the admin header and the Server
// check: the stamped build ID (the Dockerfile stamps the server image), else
// the binary's VCS revision (local builds), else the platform-reported
// deploy commit (an unstamped container build carries no .git).
func (s *Server) adminRevision() string {
	if buildinfo.Stamped() {
		return buildinfo.Version
	}
	rev, _, _ := buildVCSInfo()
	if rev == "unknown" && s.opts.AdminDeployCommit != "" {
		rev = s.opts.AdminDeployCommit
		if len(rev) > 12 {
			rev = rev[:12]
		}
	}
	return rev
}

// adminHeader builds the frame every admin page shares: the rail's head,
// its status line per page, the revision and the snapshot's age. Every
// status comes from the health snapshot and the cheap reads the frame
// already made (users, repos, feedback); a page whose status would need its
// own expensive read shows a plain count instead.
func (s *Server) adminHeader(r *http.Request, csrf string, snap adminhealth.Snapshot) views.AdminHeader {
	ctx := r.Context()
	h := views.AdminHeader{
		CSRF:        csrf,
		Host:        s.adminHost(r),
		Environment: s.opts.AdminEnvironment,
		Revision:    snap.Facts.Process.Revision,
		Refreshed:   adminhealth.FormatAgo(snap.Report.At, time.Now()),
	}
	if s.opts.Releases != nil {
		h.Update = adminUpdate(s.opts.Releases.Newest(), s.opts.Releases.Latest(), buildinfo.Version)
	}
	users := -1
	if all, err := s.opts.Users.All(ctx); err != nil {
		log.ErrorContext(ctx, "admin header: list users", "err", err)
	} else {
		users = len(all)
	}
	items := s.opts.Feedback.List(ctx)
	h.Rail = adminRail(adminRailFacts{
		snap:      snap,
		users:     users,
		repos:     len(s.opts.Repos.List(ctx)),
		failing:   s.adminMirrorsFailing(),
		awaiting:  adminFeedbackAwaiting(items),
		attention: len(s.adminAttention(ctx, snap, items, time.Now())),
		update:    h.Update.Newest != "",
	})
	h.Rail = s.adminRailWithBilling(h.Rail, snap.Facts.Billing)
	return h
}

// adminMirrorsFailing counts the repos whose mirror is failing, by the
// repos page's Mirror failing rule, from its cached listing alone: -1
// while the listing is cold, since the rail never measures it.
func (s *Server) adminMirrorsFailing() int {
	if s.adminRepoListings == nil {
		return -1
	}
	rows, _, ok := s.adminRepoListings.Peek()
	if !ok {
		return -1
	}
	n := 0
	for _, l := range rows {
		if adminRepoInSegment(l, "failing") {
			n++
		}
	}
	return n
}

// adminHost is the host the rail heading names: the public URL's, else the
// request's.
func (s *Server) adminHost(r *http.Request) string {
	if u, err := url.Parse(s.opts.PublicURL); err == nil && u.Host != "" {
		return u.Host
	}
	return r.Host
}

// adminRailFacts is what the rail's status lines are computed from.
type adminRailFacts struct {
	snap adminhealth.Snapshot
	// users is -1 when the user list could not be read.
	users int
	repos int
	// failing is how many repos the cached repo listing shows with a
	// failing mirror, -1 while that listing is cold.
	failing  int
	awaiting int
	// attention is how many rows the Overview's Needs a look lists.
	attention int
	update    bool
}

// adminRail is the admin rail, one item per page in rail order. A tone
// other than gray draws the rail's dot, so it marks only a page that needs
// a look. A count chip carries the page's main number; the status line is
// one short fact in tokens (railLine).
func adminRail(f adminRailFacts) []views.SettingsRailItem {
	rep, facts := f.snap.Report, f.snap.Facts
	item := func(key, label, href string, tone views.SettingsTone, parts ...views.SettingsRailPart) views.SettingsRailItem {
		return railLine(views.SettingsRailItem{Key: key, Label: label, Href: href, Tone: tone}, parts...)
	}

	overview := item("overview", "Overview", "/admin", views.ToneGray, railWords("All clear"))
	if n := f.attention; n > 0 {
		overview = item("overview", "Overview", "/admin", views.ToneAmber, railNum(n), railWords(pluralWord(n, "needs", "need")+" a look"))
	}

	users := item("users", "Users", "/admin/users", views.ToneGray, railWords("Count unavailable"))
	if f.users >= 0 {
		users = item("users", "Users", "/admin/users", views.ToneGray, railWords("Activity unavailable"))
		if a := facts.Activity; a != nil {
			users = item("users", "Users", "/admin/users", views.ToneGray,
				railNumText(adminhealth.FormatCount(a.ActiveUsers7d)), railWords("active this week"))
		}
		users.Count = strconv.Itoa(f.users)
	}

	// The failing mirrors come from the repos page's cached listing, which
	// the rail never measures: until it has, the line says so.
	repos := item("repos", "Repos", "/admin/repos", views.ToneGray, railWords("mirrors not checked"))
	switch {
	case f.failing > 0:
		repos = item("repos", "Repos", "/admin/repos", views.ToneRed, railNum(f.failing), railWords(pluralWord(f.failing, "mirror", "mirrors")+" failing"))
	case f.failing == 0:
		repos = item("repos", "Repos", "/admin/repos", views.ToneGray, railWords("none failing"))
	}
	repos.Count = strconv.Itoa(f.repos)

	feedback := item("feedback", "Feedback", "/admin/feedback", views.ToneGray, railWords("Nothing waiting"))
	if f.awaiting > 0 {
		feedback = item("feedback", "Feedback", "/admin/feedback", views.ToneBlue, railWords("awaiting a reply"))
		feedback.Count, feedback.CountTone = strconv.Itoa(f.awaiting), views.ToneBlue
	}

	storage := item("storage", "Storage", "/admin/storage", views.ToneGray, railWords("Status unavailable"))
	if c, ok := adminCheckByKey(rep, adminhealth.CheckStorage); ok {
		storage = item("storage", "Storage", "/admin/storage", adminCheckTone(c.State), railValueParts(c.Value)...)
		if pct, ok := facts.Status.CacheUsedPct(); ok && c.State == adminhealth.OK {
			storage = item("storage", "Storage", "/admin/storage", views.ToneGray,
				railWords("cache"), railNumText(fmt.Sprintf("%.0f%%", pct)), railWords("of budget"))
		}
	}

	up := []views.SettingsRailPart{railWords("up"), railNumText(adminUptimeShort(facts.Process.Uptime))}
	server := item("server", "Server", "/admin/server", views.ToneGray, up...)
	switch {
	case f.update:
		up[0].Gap = true
		server = item("server", "Server", "/admin/server", views.ToneAmber, append([]views.SettingsRailPart{railWords("Update available")}, up...)...)
	case facts.Signup != nil:
		up[0].Gap = true
		server = item("server", "Server", "/admin/server", views.ToneGray, append([]views.SettingsRailPart{railWords(adminSignupWord(facts.Signup.Mode))}, up...)...)
	}

	return []views.SettingsRailItem{
		overview,
		users,
		repos,
		feedback,
		storage,
		server,
	}
}

// railWords is a status line's words; railNum and railNumText its number,
// set in mono.
func railWords(s string) views.SettingsRailPart { return views.SettingsRailPart{Text: s} }

func railNum(n int) views.SettingsRailPart { return railNumText(strconv.Itoa(n)) }

func railNumText(s string) views.SettingsRailPart {
	return views.SettingsRailPart{Text: s, Strong: true}
}

// railLine sets an item's status line to parts, and Status to its plain
// text (the tooltip's): the parts joined by spaces, a comma before a Gap.
func railLine(it views.SettingsRailItem, parts ...views.SettingsRailPart) views.SettingsRailItem {
	var b strings.Builder
	for i, p := range parts {
		if p.Gap {
			b.WriteString(",")
		}
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(p.Text)
	}
	it.Parts, it.Status = parts, b.String()
	return it
}

// railValueParts is a check's value ("2.0 GiB free", "1 mismatched") as
// status tokens: each number, with the byte unit after it, is data.
func railValueParts(v string) []views.SettingsRailPart {
	var parts []views.SettingsRailPart
	words := strings.Fields(v)
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w == "" || w[0] < '0' || w[0] > '9' {
			if n := len(parts); n > 0 && !parts[n-1].Strong {
				parts[n-1].Text += " " + w
			} else {
				parts = append(parts, railWords(w))
			}
			continue
		}
		if i+1 < len(words) && strings.HasSuffix(words[i+1], "B") {
			w += " " + words[i+1]
			i++
		}
		parts = append(parts, railNumText(w))
	}
	return parts
}

// adminCheckByKey finds one check in the report.
func adminCheckByKey(rep adminhealth.Report, key string) (adminhealth.Check, bool) {
	for _, c := range rep.Checks {
		if c.Key == key {
			return c, true
		}
	}
	return adminhealth.Check{}, false
}

// adminCheckTone is a check state as a rail tone: no dot while OK.
func adminCheckTone(st adminhealth.State) views.SettingsTone {
	switch st {
	case adminhealth.Fail:
		return views.ToneRed
	case adminhealth.Warn:
		return views.ToneAmber
	default:
		return views.ToneGray
	}
}

// adminUptimeShort is the uptime's most significant unit ("3d", "2h").
func adminUptimeShort(d time.Duration) string {
	up, _, _ := strings.Cut(adminhealth.FormatUptime(d), " ")
	return up
}

// adminSignupWord names the signup mode for the Server rail line.
func adminSignupWord(mode string) string {
	switch mode {
	case "open":
		return "Signups open"
	case "allowlist":
		return "Allowlist signups"
	default:
		return "Invite only"
	}
}

// ReleaseInfo is what the release check learned: the newest verified
// release, and the newest this server supports ("" when unknown).
type ReleaseInfo interface {
	Newest() string
	Latest() string
}

// adminUpdate is the header's upgrade notice for a server running running,
// shown only when newest is a newer release. supported is the newest
// release this server supports: gs releases after it need the upgrade. A
// dev server never compares older, so it never sees the notice.
func adminUpdate(newest, supported, running string) views.AdminUpdate {
	if newest == "" || protocol.Compare(newest, running) <= 0 {
		return views.AdminUpdate{}
	}
	u := views.AdminUpdate{
		Newest:   newest,
		Running:  strings.SplitN(running, "+", 2)[0],
		NotesURL: "https://gitstack.sh/changelog#gs-" + newest,
	}
	switch supported {
	case newest:
	case "":
		u.GSNote = "gs " + newest + " needs a newer server."
	default:
		u.GSNote = "gs releases after " + supported + " need a newer server."
	}
	return u
}

// adminFeedbackAwaiting counts open feedback items nobody has answered yet,
// the Feedback tab badge.
func adminFeedbackAwaiting(items []feedback.Item) int {
	n := 0
	for _, item := range items {
		if item.Status != feedback.StatusResolved && item.Response == "" {
			n++
		}
	}
	return n
}

// adminOverviewData assembles the Overview from one health snapshot plus
// the cheap reads the frame makes too (users, repos, feedback).
func (s *Server) adminOverviewData(ctx context.Context, snap adminhealth.Snapshot) views.AdminOverviewData {
	f, rep := snap.Facts, snap.Report
	allUsers, err := s.opts.Users.All(ctx)
	if err != nil {
		// Degrade the user-derived numbers to zero, logged, rather than
		// failing the whole page -- same best-effort posture as the
		// provider-backed checks.
		log.ErrorContext(ctx, "admin overview: list users", "err", err)
	}
	refreshed := "refreshed " + adminhealth.FormatAgo(rep.At, time.Now())
	recent := s.adminRecentUsage(ctx)
	data := views.AdminOverviewData{
		Attention: s.adminAttention(ctx, snap, s.opts.Feedback.List(ctx), time.Now()),
		Usage:     adminUsage(f, recent.Activity, len(allUsers), len(s.opts.Repos.List(ctx))),
		Last24h:   adminLast24h(recent.Errors),
		Actions:   s.adminRecentActions(ctx, time.Now()),
	}
	if data.Last24h != nil {
		data.PostHogURL = strings.TrimRight(s.opts.AdminPostHogProjectURL, "/")
	}
	for _, c := range rep.Checks {
		data.Checks = append(data.Checks, views.AdminCheck{
			Key: c.Key, Name: c.Name, State: c.State.String(), Line: adminCheckLine(c, f),
		})
	}
	data.HealthAside = adminHealthAside(rep)
	if len(data.Attention) > 0 {
		data.AttentionAside = refreshed
	} else {
		data.HealthAside += " \u00b7 " + refreshed
	}
	return data
}

// adminHealthAside is the Health section's count of passing checks.
func adminHealthAside(rep adminhealth.Report) string {
	ok, all := rep.Healthy(), len(rep.Checks)
	if ok == all && all > 1 {
		return fmt.Sprintf("All %d pass", all)
	}
	return fmt.Sprintf("%d of %d checks pass", ok, all)
}

// adminCheckLine is a health row's one mono line: what the check measured,
// worded to read on its own.
func adminCheckLine(c adminhealth.Check, f adminhealth.Facts) string {
	join := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, ", ")
	}
	switch c.Key {
	case adminhealth.CheckServer:
		return join("up "+adminhealth.FormatUptime(f.Process.Uptime), pluralCount(f.Process.Goroutines, "goroutine", "goroutines"))
	case adminhealth.CheckStorage:
		line := join(c.Value, c.Detail)
		if pct, ok := f.Status.CacheUsedPct(); ok {
			line = join(line, fmt.Sprintf("cache %.0f%% of %s", pct, adminBytes(f.Status.CacheBudgetBytes)))
		}
		return line
	case adminhealth.CheckQueues:
		return c.Detail
	case adminhealth.CheckGitHub:
		if strings.HasPrefix(c.Detail, "of ") {
			return c.Value + " " + c.Detail
		}
		return c.Detail
	case adminhealth.CheckReconcile:
		if f.Status != nil && !f.Status.ReconcileLastRun.IsZero() {
			return join("ran "+c.Value, c.Detail)
		}
	}
	return join(c.Value, c.Detail)
}

// adminAttention is the Overview's Needs a look list: each failing or
// warning check (failing first), one row per past-due namespace in place
// of the billing check, and the feedback waiting for a reply. The rail's
// Overview line counts it.
func (s *Server) adminAttention(ctx context.Context, snap adminhealth.Snapshot, items []feedback.Item, now time.Time) []views.AdminAttention {
	f := snap.Facts
	var out []views.AdminAttention
	for _, c := range snap.Report.Attention() {
		if c.Key == adminhealth.CheckBilling && f.Billing != nil {
			out = append(out, s.adminPastDueRows(f.Billing.PastDue, now)...)
			continue
		}
		row := views.AdminAttention{Key: c.Key, Title: adminAttentionTitle(c, snap), Sub: c.Attention, Tone: adminCheckTone(c.State)}
		switch c.Key {
		case adminhealth.CheckStorage:
			row.ActionLabel, row.ActionURL = "Storage", "/admin/storage"
		case adminhealth.CheckSignups:
			row.ActionLabel, row.ActionURL = "Server", "/admin/server#signup"
		}
		out = append(out, row)
	}
	if row, ok := s.adminFeedbackAttention(ctx, items, now); ok {
		out = append(out, row)
	}
	return out
}

// adminAttentionTitle names what needs a look; the check's own sentence is
// the row's sub line.
func adminAttentionTitle(c adminhealth.Check, snap adminhealth.Snapshot) string {
	st := snap.Facts.Status
	switch c.Key {
	case adminhealth.CheckStorage:
		pct, _ := st.CacheUsedPct()
		switch {
		case st != nil && st.DiskReadOnly:
			return "Storage is read-only"
		case c.State == adminhealth.Fail:
			return "Cache disk is nearly full"
		case pct >= adminhealth.CacheOverBudgetPct:
			// A cache past its budget leaves no room to grow into, so the
			// warning is the budget's, not the disk's.
			return "Repo caches are past their budget"
		default:
			return "Cache disk is short"
		}
	case adminhealth.CheckGit:
		return "Git processes are waiting"
	case adminhealth.CheckQueues:
		return "Queues are backing up"
	case adminhealth.CheckGitHub:
		return "GitHub API budget is low"
	case adminhealth.CheckReconcile:
		switch {
		case c.State == adminhealth.Fail:
			return "Reconcile has stopped"
		case st != nil && snap.Report.At.Sub(st.ReconcileLastRun) > adminhealth.ReconcileWarnAge:
			return "Reconcile is behind"
		default:
			return "Reconcile hit errors"
		}
	case adminhealth.CheckReviewData:
		if c.State == adminhealth.Fail {
			return "Review data is refused"
		}
		return "Review catch-up is failing"
	case adminhealth.CheckClientIP:
		return "Client IPs are the proxy's"
	case adminhealth.CheckReservedNamespaces:
		return "Names the server reserves are in use"
	case adminhealth.CheckSignups:
		if sg := snap.Facts.Signup; sg != nil && sg.Cap > 0 && adminSignupUsers(snap.Facts) >= int64(sg.Cap) {
			return "Signups are at the cap"
		}
		return "Signups are near the cap"
	}
	return c.Name
}

// adminSignupUsers is the account count the signup check judged, the
// gate's counter or the status report's count.
func adminSignupUsers(f adminhealth.Facts) int64 {
	if f.Signup != nil && f.Signup.Users >= 0 {
		return f.Signup.Users
	}
	if f.Status != nil {
		return int64(f.Status.Users)
	}
	return -1
}

// adminPastDueRows is one Needs a look row per past-due namespace, with
// the Billing page as the place to handle it (each namespace there has its
// own Open in Stripe). Without the Billing page the row has no button.
func (s *Server) adminPastDueRows(pastDue []adminhealth.PastDue, now time.Time) []views.AdminAttention {
	out := make([]views.AdminAttention, 0, len(pastDue))
	for _, pd := range pastDue {
		row := views.AdminAttention{
			Key:   "past-due",
			Title: pd.Namespace + " is past due",
			Sub:   "Grace ends " + adminGraceDate(pd.GraceEnds, now) + ", then the namespace goes read-only.",
			Tone:  views.ToneRed,
		}
		if s.opts.AdminBillingList != nil {
			row.ActionLabel, row.ActionURL = "Billing", "/admin/billing"
		}
		out = append(out, row)
	}
	return out
}

// adminGraceDate renders a grace deadline ("Oct 2"), with the year only
// when it is not now's.
func adminGraceDate(t, now time.Time) string {
	if t.Year() != now.Year() {
		return t.UTC().Format("Jan 2, 2006")
	}
	return t.UTC().Format("Jan 2")
}

// adminFeedbackAttention is the Needs a look row for feedback nobody has
// answered yet, naming the oldest report's author and age.
func (s *Server) adminFeedbackAttention(ctx context.Context, items []feedback.Item, now time.Time) (views.AdminAttention, bool) {
	var oldest *feedback.Item
	n := 0
	for i := range items {
		item := &items[i]
		if item.Status == feedback.StatusResolved || item.Response != "" {
			continue
		}
		n++
		if oldest == nil || item.CreatedAt < oldest.CreatedAt {
			oldest = item
		}
	}
	if n == 0 {
		return views.AdminAttention{}, false
	}
	row := views.AdminAttention{
		Key:         "feedback",
		Title:       fmt.Sprintf("%s awaiting a reply", pluralCount(n, "feedback report", "feedback reports")),
		Tone:        views.ToneBlue,
		ActionLabel: "Feedback",
		ActionURL:   "/admin/feedback",
	}
	from := ""
	if u, ok := s.opts.Users.ByULID(ctx, oldest.AuthorULID); ok && oldest.AuthorULID != "" {
		from = " from @" + u.Handle
	}
	if at, err := time.Parse(time.RFC3339, oldest.CreatedAt); err == nil {
		row.Sub = "Oldest" + from + ", " + adminhealth.FormatAgo(at, now)
	} else if from != "" {
		row.Sub = "Oldest" + from
	}
	return row, true
}

// adminUsage is the Usage numbers. A number whose report is missing is
// left out; Paying shows only with billing on, Reviews this week only
// with the usage ping's activity read.
func adminUsage(f adminhealth.Facts, act *usageping.Activity, users, repos int) []views.AdminStatCell {
	usersCell := views.AdminStatCell{Label: "Users", Value: adminhealth.FormatCount(int64(users))}
	if a := f.Activity; a != nil {
		usersCell.Note = fmt.Sprintf("+%s this week", adminhealth.FormatCount(a.NewUsers7d))
		if a.NewUsers7d > 0 {
			usersCell.Tone = "up"
		}
	}
	out := []views.AdminStatCell{usersCell}
	if a := f.Activity; a != nil {
		out = append(out, views.AdminStatCell{
			Label: "Active this week",
			Value: adminhealth.FormatCount(a.ActiveUsers7d),
			Note:  adminhealth.FormatCount(a.ActiveUsers1d) + " today",
		})
	}
	out = append(out, views.AdminStatCell{Label: "Repos", Value: adminhealth.FormatCount(int64(repos))})
	if act != nil {
		out = append(out, views.AdminStatCell{
			Label: "Reviews this week",
			Value: adminhealth.FormatCount(act.ReviewsCreated),
			Note:  adminhealth.FormatCount(act.ReviewsLanded) + " landed",
		})
	}
	if b := f.Billing; b != nil {
		paying := views.AdminStatCell{Label: "Paying", Value: adminhealth.FormatCount(int64(b.Paying)), Note: "none past due"}
		if n := len(b.PastDue); n > 0 {
			paying.Note, paying.Tone = fmt.Sprintf("%d past due", n), "warn"
		}
		out = append(out, paying)
	}
	return out
}

// adminBytes renders a byte count in binary units, reading a negative count as
// zero.
func adminBytes(n int64) string {
	return adminhealth.FormatBytes(uint64(max(n, 0)))
}

// adminNavInfo builds the session-nav Admin entry (status dot, popover, and
// narrow-menu status line) from the cached health snapshot. path marks the
// link current on /admin pages.
func adminNavInfo(snap adminhealth.Snapshot, path string) views.AdminNav {
	rep := snap.Report
	nav := views.AdminNav{
		State:    rep.Overall.String(),
		Summary:  rep.Headline(),
		Ratio:    fmt.Sprintf("%d/%d ok", rep.Healthy(), len(rep.Checks)),
		Uptime:   adminhealth.FormatUptime(snap.Facts.Process.Uptime),
		Cache:    "-",
		Active1d: "-",
		Current:  path == "/admin" || strings.HasPrefix(path, "/admin/"),
	}
	nav.Label = "Admin, " + strings.ToLower(nav.Summary[:1]) + nav.Summary[1:]
	if pct, ok := snap.Facts.Status.CacheUsedPct(); ok {
		nav.Cache = fmt.Sprintf("%.0f%%", pct)
	}
	if a := snap.Facts.Activity; a != nil {
		nav.Active1d = adminhealth.FormatCount(a.ActiveUsers1d)
	}
	if att := rep.Attention(); len(att) > 0 {
		nav.Attention = att[0].Attention
		nav.AttentionURL = "/admin"
		if att[0].Href != "" {
			nav.AttentionURL = att[0].Href
		}
	}
	return nav
}

// adminRecentUsage reads the usage ping's Errors and Activity groups for
// the Overview. A group it could not read stays nil (logged), and a
// server without the provider gets neither.
func (s *Server) adminRecentUsage(ctx context.Context) usageping.Recent {
	if s.opts.AdminUsage == nil {
		return usageping.Recent{}
	}
	r, err := s.opts.AdminUsage(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin overview: usage", "err", err)
	}
	if r == nil {
		return usageping.Recent{}
	}
	return *r
}

// adminLast24h is the Last 24 hours numbers, nil when the errors were not
// read. A count above zero tints its note.
func adminLast24h(e *usageping.Errors) []views.AdminStatCell {
	if e == nil {
		return nil
	}
	cell := func(label string, n int64, note string) views.AdminStatCell {
		c := views.AdminStatCell{Label: label, Value: adminhealth.FormatCount(n), Note: note}
		if n > 0 {
			c.Tone = "warn"
		}
		return c
	}
	var jobs int64
	noisiest, most := "background", int64(0)
	for name, n := range e.JobErrors {
		jobs += n
		if n > most || n == most && n > 0 && name < noisiest {
			noisiest, most = name, n
		}
	}
	return []views.AdminStatCell{
		cell("Server errors", e.HTTP5xx, "HTTP 5xx"),
		cell("Panics", e.Panics, "recovered"),
		cell("Job errors", jobs, noisiest),
		cell("Mirror pushes failed", e.MirrorPushFailures, "GitHub"),
		cell("Emails failed", e.EmailFailures, "Resend"),
	}
}

// adminActionsShown and adminActionsRead are how many admin actions the
// Overview lists, and how many of the newest audit rows it reads to find
// them past the sign-ins.
const (
	adminActionsShown = 3
	adminActionsRead  = 20
)

// adminRecentActions is the Overview's Admin actions: the newest audit
// rows that are admin changes (adminAuditAdminAction).
func (s *Server) adminRecentActions(ctx context.Context, now time.Time) []views.AdminAuditRow {
	if s.opts.AdminAudit == nil {
		return nil
	}
	entries, err := s.opts.AdminAudit(ctx, adminActionsRead)
	if err != nil {
		log.ErrorContext(ctx, "admin overview: audit", "err", err)
		return nil
	}
	var keep []adminstate.AuditEntry
	for _, e := range entries {
		if adminAuditAdminAction(e.Action) {
			keep = append(keep, e)
		}
		if len(keep) == adminActionsShown {
			break
		}
	}
	return adminAuditRows(keep, now)
}
