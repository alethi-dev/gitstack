// Package issuemail sends the issue emails: a subscriber of an issue
// (issue_subscriptions) hears of its new comments, closes and reopens,
// and assignments, through the transactional email outbox
// (internal/server/notices).
//
// One cluster job reads the subscriptions owed an email from the issue's
// history (issue_events): an event after the subscriber's notified_at
// that someone else made, on an issue that has been quiet for Quiet, so a
// burst of changes (a comment and a close, a run of edits) is one email.
// Each subscriber is sent what happened since their last, and their
// notified_at moves on, whether or not they were sent anything: a person
// is never told of their own changes, and nothing is sent to someone who
// turned issue email off, has no contact address, or may no longer read
// the issue when the email goes out.
package issuemail

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Quiet is how long an issue must go without a change before its
// subscribers are sent what happened, so a burst is one email.
const Quiet = 2 * time.Minute

// interval is how often the job looks for emails owed.
const interval = 30 * time.Second

// batch caps the subscriptions one pass reads.
const batch = 200

// excerptRunes caps a comment's text in an email.
const excerptRunes = 280

// told are the kinds of event the emails tell.
var told = db.TextList{issueevents.Commented, issueevents.Closed, issueevents.Reopened, issueevents.Assigned}

// Sender queues one notice (notices.Notifier).
type Sender interface {
	Contact(ctx context.Context, u *users.User) string
	Issue(ctx context.Context, key string, n email.Notice)
	URL(path string) string
}

// Deps is what the mailer reads.
type Deps struct {
	// DB is the app database: the subscriptions, events and comments.
	DB *sql.DB
	// Issues is the repos' trackers, for an issue's title and who may see
	// it.
	Issues *issues.Service
	Users  users.Store
	// RepoByID is the registered repo with the stable id.
	RepoByID func(ctx context.Context, id string) (*registry.Repo, bool)
	// Member fills in u's org memberships, which decide what they read on
	// an org's repo; nil leaves u as it is.
	Member func(ctx context.Context, u *users.User) *users.User
	Sender Sender
}

// Mailer sends the issue emails.
type Mailer struct {
	d   Deps
	q   *db.Queries
	now func() time.Time
}

// New is a mailer over d.
func New(d Deps) *Mailer {
	return &Mailer{d: d, q: db.New(d.DB), now: time.Now}
}

// WithClock sets the mailer's clock, for tests.
func (m *Mailer) WithClock(now func() time.Time) *Mailer { m.now = now; return m }

// Start runs the job on one server of the cluster, every interval.
func (m *Mailer) Start(ctx context.Context, runner jobs.Runner) {
	if m == nil || runner == nil {
		return
	}
	runner.Start(ctx, jobs.Job{Name: "issue-email", Scope: jobs.Cluster, Interval: interval,
		Run: func(ctx context.Context) { m.Send(ctx) }})
}

// Send queues every email owed now, and answers how many it queued.
func (m *Mailer) Send(ctx context.Context) int {
	quiet := m.now().Add(-Quiet).UTC().Format(issueevents.TimeFormat)
	subs, err := m.q.ListDueIssueSubscriptions(ctx, db.ListDueIssueSubscriptionsParams{Kinds: told, Quiet: quiet, MaxRows: batch})
	if err != nil {
		log.WarnContext(ctx, "issue email: read the subscriptions owed", "err", err)
		return 0
	}
	sent := 0
	issueCache := map[string]*issueView{}
	for _, sub := range subs {
		k := sub.IntegrationID + "/" + sub.IssueKey
		iv, ok := issueCache[k]
		if !ok {
			iv = m.issue(ctx, sub)
			issueCache[k] = iv
		}
		if m.sendOne(ctx, sub, iv) {
			sent++
		}
	}
	return sent
}

// issueView is one issue as its emails read it: its repo, tracker, title
// and history.
type issueView struct {
	rec    registry.Repo
	src    issues.Source
	ref    string
	title  string
	events []issueevents.Event
	ok     bool
}

// issue reads what every subscriber of sub's issue is sent from.
func (m *Mailer) issue(ctx context.Context, sub db.IssueSubscription) *issueView {
	iv := &issueView{}
	rec, ok := m.d.RepoByID(ctx, sub.RepoID)
	if !ok {
		return iv
	}
	srcs, err := m.d.Issues.Sources(ctx, *rec)
	if err != nil {
		return iv
	}
	m2 := issues.NewMap(srcs)
	src, ok := m2.Source(sub.IntegrationID)
	if !ok {
		return iv
	}
	pages, ok := src.Tracker.(connect.Pages)
	if !ok {
		return iv
	}
	iss, _, err := pages.Get(ctx, src.In, sub.IssueKey)
	if err != nil {
		return iv
	}
	events, err := m.d.Issues.Events(ctx, sub.IntegrationID, sub.IssueKey)
	if err != nil {
		return iv
	}
	iv.rec, iv.src, iv.title, iv.events, iv.ok = *rec, src, iss.Title, events, true
	iv.ref, _ = m2.Canonical(sub.IntegrationID, sub.IssueKey)
	return iv
}

// sendOne queues what sub is owed, if anything, and moves its notified_at
// past what it was owed either way.
func (m *Mailer) sendOne(ctx context.Context, sub db.IssueSubscription, iv *issueView) bool {
	var due []issueevents.Event
	last := sub.NotifiedAt
	if iv.ok {
		for _, e := range iv.events {
			stamp := e.At.UTC().Format(issueevents.TimeFormat)
			if stamp <= sub.NotifiedAt {
				continue
			}
			last = max(last, stamp)
			if e.ActorID != sub.UserID && isTold(e.Kind) {
				due = append(due, e)
			}
		}
	}
	defer m.mark(ctx, sub, last)
	if len(due) == 0 {
		return false
	}
	u, ok := m.d.Users.ByULID(ctx, sub.UserID)
	if !ok || u == nil {
		return false
	}
	if on, err := m.q.GetUserIssueEmail(ctx, u.ULID); err != nil || !on {
		return false
	}
	if m.d.Member != nil {
		u = m.d.Member(ctx, u)
	}
	if !authz.CanRead(u, &iv.rec) || !issues.Visible(iv.src, iv.rec, authz.CanWrite(u, &iv.rec)) {
		return false
	}
	to := m.d.Sender.Contact(ctx, u)
	if to == "" {
		return false
	}
	n := m.notice(ctx, iv, u, due)
	n.To = to
	m.d.Sender.Issue(ctx, "issue:"+sub.IntegrationID+":"+sub.IssueKey+":"+sub.UserID+":"+due[len(due)-1].ID, n)
	return true
}

func (m *Mailer) mark(ctx context.Context, sub db.IssueSubscription, last string) {
	if last == sub.NotifiedAt {
		return
	}
	if err := m.q.MarkIssueSubscriptionNotified(ctx, db.MarkIssueSubscriptionNotifiedParams{
		IntegrationID: sub.IntegrationID, IssueKey: sub.IssueKey, UserID: sub.UserID, NotifiedAt: last,
	}); err != nil {
		log.WarnContext(ctx, "issue email: mark a subscription told", "issue", sub.IssueKey, "err", err)
	}
}

func isTold(kind string) bool {
	for _, k := range told {
		if k == kind {
			return true
		}
	}
	return false
}

// notice is the email telling u what due says happened on iv.
func (m *Mailer) notice(ctx context.Context, iv *issueView, u *users.User, due []issueevents.Event) email.Notice {
	var ids []string
	for _, e := range due {
		ids = append(ids, e.ActorID)
		if e.Kind == issueevents.Assigned {
			ids = append(ids, e.Data.Added...)
			ids = append(ids, e.Data.Removed...)
		}
	}
	people, _ := m.d.Users.ByULIDs(ctx, ids)
	who := func(id string) string {
		if id == u.ULID {
			return "you"
		}
		if p := people[id]; p != nil {
			return p.Handle
		}
		return "someone"
	}
	var lines []string
	for _, e := range due {
		if line := m.line(ctx, iv, e, who); line != "" {
			lines = append(lines, line)
		}
	}
	repo := iv.rec.QualifiedName()
	head := iv.ref + " " + iv.title
	return email.Notice{
		Subject:     "[" + repo + "] " + head,
		Heading:     head,
		Paragraphs:  lines,
		ButtonLabel: "Open " + iv.ref,
		ButtonURL:   m.d.Sender.URL(issues.IssuePath(iv.rec, iv.ref)),
		Footer:      "You follow " + iv.ref + " on " + repo + ". Unsubscribe on the issue, or turn off issue email in Settings.",
		Preheader:   firstOf(lines),
	}
}

// line is one event in words.
func (m *Mailer) line(ctx context.Context, iv *issueView, e issueevents.Event, who func(string) string) string {
	actor := who(e.ActorID)
	switch e.Kind {
	case issueevents.Commented:
		row, err := m.q.GetIssueCommentBody(ctx, e.Data.Comment)
		if err != nil || row.Deleted {
			return ""
		}
		return actor + " commented: " + excerpt(row.Body)
	case issueevents.Closed:
		if e.Data.Branch != "" {
			review := e.Data.Branch
			if n := len(e.Data.Reviews); n > 0 {
				review = e.Data.Reviews[n-1]
			}
			return review + " landed and closed this."
		}
		switch e.Data.Reason {
		case connect.ReasonNotPlanned:
			return actor + " closed this as not planned."
		case connect.ReasonDuplicate:
			if id, key, ok := strings.Cut(e.Data.DuplicateOf, "/"); ok {
				if ref, ok := issues.NewMap([]issues.Source{iv.src}).Canonical(id, key); ok {
					return actor + " closed this as a duplicate of " + ref + "."
				}
			}
			return actor + " closed this as a duplicate."
		}
		return actor + " closed this as completed."
	case issueevents.Reopened:
		return actor + " reopened this."
	case issueevents.Assigned:
		if len(e.Data.Removed) == 0 && len(e.Data.Added) == 1 && e.Data.Added[0] == e.ActorID {
			return actor + " self-assigned."
		}
		var parts []string
		if len(e.Data.Added) > 0 {
			parts = append(parts, "assigned "+names(e.Data.Added, who))
		}
		if len(e.Data.Removed) > 0 {
			parts = append(parts, "unassigned "+names(e.Data.Removed, who))
		}
		return actor + " " + strings.Join(parts, " and ") + "."
	}
	return ""
}

func names(ids []string, who func(string) string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = who(id)
	}
	switch len(out) {
	case 1:
		return out[0]
	default:
		return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
	}
}

// excerpt is a comment on one line, cut to excerptRunes.
func excerpt(body string) string {
	s := strings.Join(strings.Fields(body), " ")
	if utf8.RuneCountInString(s) <= excerptRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:excerptRunes])) + "..."
}

func firstOf(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}
