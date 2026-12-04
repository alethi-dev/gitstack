package server

import (
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The changelog's per-user read state: users.changelog_seen_at, which the
// help menu's unread dot, the What's new panel, and the launch card all
// read, and which opening the panel or dismissing the card moves to now.

// changelogSeenAt is when u last opened the changelog. A user who never has
// counts from account creation, so nobody signs up to a backlog; a time that
// fails to parse counts as now, which shows nothing rather than everything.
func changelogSeenAt(u *users.User, now time.Time) time.Time {
	for _, v := range []string{u.ChangelogSeenAt, u.CreatedAt} {
		if v == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t
		}
	}
	return now
}

// handleChangelogSeen serves POST /-/changelog/seen: the viewer has seen
// every entry as of now. The panel posts it when it opens, the launch card
// when it is dismissed, and the account menu's What's new row on its way to
// /changelog.
func (s *Server) handleChangelogSeen(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	if err := s.opts.Users.SetChangelogSeenAt(r.Context(), viewer.ULID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		s.serverError(w, r, "changelog seen", err, "user", viewer.Handle)
		return
	}
	// The account menu's What's new row marks everything read and then
	// opens the changelog. Only that one fixed destination is honored, so
	// the parameter cannot become an open redirect.
	if r.URL.Query().Get("then") == "changelog" {
		w.Header().Set("HX-Redirect", views.SiteHref(r.Context(), "/changelog"))
	}
	writeNavFragment(w, r, views.ChangelogSeen())
}

// whatsNewMax caps the entries the panel lists; the footer's Full changelog
// link has the rest.
const whatsNewMax = 30

// handleNavWhatsNew serves GET /-/nav/whats-new, the help menu's What's new
// panel. Reading it changes nothing: the panel marks the entries read with
// its own POST once it is on screen.
func (s *Server) handleNavWhatsNew(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	now := s.opts.ChangelogNow()
	writeNavFragment(w, r, views.WhatsNewPanel(whatsNewPanel(s.opts.Changelog, changelogSeenAt(viewer, now), now)))
}

// whatsNewPanel groups entries (newest first) by calendar week, Monday
// first, in UTC: this week, last week, and everything before.
func whatsNewPanel(entries []changelog.Entry, seen, now time.Time) views.WhatsNew {
	p := views.WhatsNew{Build: buildinfo.Version}
	thisWeek := weekStart(now)
	lastWeek := thisWeek.AddDate(0, 0, -7)
	for i, e := range entries {
		if i == whatsNewMax {
			break
		}
		label := "Earlier"
		switch {
		case !e.Date.Before(thisWeek):
			label = "This week"
		case !e.Date.Before(lastWeek):
			label = "Last week"
		}
		if n := len(p.Groups); n == 0 || p.Groups[n-1].Label != label {
			p.Groups = append(p.Groups, views.WhatsNewGroup{Label: label})
		}
		unread := e.Unread(seen)
		if unread {
			p.Unread++
		}
		g := &p.Groups[len(p.Groups)-1]
		g.Entries = append(g.Entries, views.WhatsNewEntry{
			Slug:      e.Slug,
			Title:     e.Title,
			Date:      e.Date.Format("Jan 2"),
			ISODate:   e.DateString(),
			Summary:   e.Summary,
			Surface:   string(e.Surface),
			Unread:    unread,
			Web:       e.Web(),
			GSVersion: e.GSVersion,
			Fix:       e.Fix,
			Link:      e.Link,
			LinkLabel: e.LinkLabel,
		})
	}
	return p
}

// weekStart is midnight UTC on the Monday of t's week.
func weekStart(t time.Time) time.Time {
	t = t.UTC()
	back := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-back, 0, 0, 0, 0, time.UTC)
}

// changelogCardWindow is how long a highlighted entry may show its launch
// card after its date.
const changelogCardWindow = 14 * 24 * time.Hour

// changelogCard is the launch card due for u, or nil: the newest
// highlighted entry, when it is dated after u last opened the changelog,
// after u's account was created, and less than two weeks ago. Older
// highlights never get a card, so at most one shows at a time.
func changelogCard(entries []changelog.Entry, u *users.User, now time.Time) *views.ChangelogCard {
	e, ok := changelog.LatestHighlight(entries)
	if !ok || !e.Date.After(changelogSeenAt(u, now)) || now.Sub(e.Date) >= changelogCardWindow {
		return nil
	}
	if created, err := time.Parse(time.RFC3339, u.CreatedAt); err != nil || !e.Date.After(created) {
		return nil
	}
	return &views.ChangelogCard{
		Slug:    e.Slug,
		Title:   e.Title,
		Date:    e.Date.Format("Jan 2"),
		ISODate: e.DateString(),
		Summary: e.Summary,
	}
}
