package issuemail_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issuemail"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// clock is a shared test clock: every read moves it a millisecond.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(time.Millisecond)
	return c.at
}

func (c *clock) skip(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// outbox is the email outbox's send seam: it keeps what the drain sends.
type outbox struct {
	mu   sync.Mutex
	sent []email.Message
}

func (o *outbox) Send(_ context.Context, msg email.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, msg)
	return nil
}

func (o *outbox) take() []email.Message {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := o.sent
	o.sent = nil
	return out
}

// contacts gives every account an address at example.test.
type contacts struct{}

func (contacts) Contact(_ context.Context, u *users.User) (string, error) {
	return u.Handle + "@example.test", nil
}

// TestIssueEmails drives an issue through comments, a close, an
// assignment and a burst of changes, and checks who is emailed what: each
// subscriber hears of others' changes once the issue goes quiet, never of
// their own, one email per burst; someone who turned issue email off, or
// may no longer read the issue, hears nothing.
func TestIssueEmails(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ids := map[string]string{}
	for _, h := range []string{"alice", "bob", "carol", "dave"} {
		id, _ := ulid.New()
		ids[h] = id
		if err := us.Add(ctx, users.User{ULID: id, Handle: h, CreatedAt: "2026-11-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	regs := registry.NewPostgresStore(sqlDB)
	rec := registry.Repo{ID: repotest.ID("acme", "pay"), Namespace: "acme", Name: "pay", OwnerULID: ids["alice"], CreatedAt: "t",
		Visibility: registry.VisibilityPublic}
	if err := regs.Create(ctx, rec); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"bob", "carol"} {
		if err := regs.SetGrant(ctx, "acme", "pay", ids[h], registry.RoleWrite, ""); err != nil {
			t.Fatal(err)
		}
	}
	c := &clock{at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	ints := integrations.NewStore(sqlDB, sqlDB, "test-secret")
	tr := gitstackissues.New(sqlDB, sqlDB, us, "https://gitstack.test").WithClock(c.now)
	svc := issues.New(sqlDB, sqlDB, ints, connect.Trackers{gitstackissues.Kind: tr}).WithClock(c.now)
	sent := &outbox{}
	box := notices.NewOutbox(sqlDB, sent)
	box.SetClock(c.now)
	notifier := notices.NewNotifier(box, contacts{}, "https://gitstack.test")
	repoByID := func(ctx context.Context, id string) (*registry.Repo, bool) {
		r, ok := regs.Get(ctx, "acme", "pay")
		return r, ok && r.ID == id
	}
	mailer := issuemail.New(issuemail.Deps{DB: sqlDB, Issues: svc, Users: us, RepoByID: repoByID, Sender: notifier}).WithClock(c.now)
	src, ok, err := svc.Source(ctx, rec, gitstackissues.Kind)
	if err != nil || !ok {
		t.Fatalf("source = %v %v", ok, err)
	}
	as := func(h string) connect.Actor { return connect.Actor{Handle: h, ULID: ids[h]} }
	// deliver runs the mailer once the issue has been quiet, drains the
	// outbox, and answers who got what, "to: line | line".
	deliver := func() []string {
		t.Helper()
		c.skip(issuemail.Quiet + time.Second)
		mailer.Send(ctx)
		box.Drain(ctx)
		var out []string
		for _, m := range sent.take() {
			if !strings.Contains(m.Subject, "[acme/pay] I1 Refunds round the wrong way") {
				t.Errorf("subject = %q", m.Subject)
			}
			if !strings.Contains(m.HTML, "https://gitstack.test/acme/pay/issues/I1") {
				t.Errorf("no link to the issue in %s", m.HTML)
			}
			body := m.Text[strings.Index(m.Text, "Refunds round the wrong way")+len("Refunds round the wrong way"):]
			body = body[:strings.Index(body, "Open I1")]
			out = append(out, strings.TrimSuffix(m.To, "@example.test")+": "+strings.Join(strings.Fields(body), " "))
		}
		slices.Sort(out)
		return out
	}
	check := func(step string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: emails\n%q\nwant\n%q", step, got, want)
		}
	}

	iss, err := tr.Create(ctx, src.In, connect.NewIssue{Title: "Refunds round the wrong way"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Subscribe(ctx, rec, src.In.ID, iss.Key, ids["dave"], true); err != nil {
		t.Fatal(err)
	}
	if err := tr.Comment(ctx, src.In, iss.Key, "Seen it on JPY.\nTwice.", as("bob")); err != nil {
		t.Fatal(err)
	}
	// Not yet: the issue has not been quiet for long.
	if n := mailer.Send(ctx); n != 0 {
		t.Fatalf("sent %d during the burst", n)
	}
	// bob takes the issue himself.
	if _, err := tr.Edit(ctx, src.In, iss.Key, connect.IssueEdit{AddAssignees: []string{"bob"}}, as("bob")); err != nil {
		t.Fatal(err)
	}
	check("a comment", deliver(),
		"alice: bob commented: Seen it on JPY. Twice. bob self-assigned.",
		"dave: bob commented: Seen it on JPY. Twice. bob self-assigned.")
	check("nothing new", deliver())

	// carol turns issue email off, then is assigned: she follows the
	// issue and hears nothing.
	if err := db.New(sqlDB).SetUserIssueEmail(ctx, db.SetUserIssueEmailParams{IssueEmail: false, ULID: ids["carol"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Edit(ctx, src.In, iss.Key, connect.IssueEdit{AddAssignees: []string{"carol"}}, as("bob")); err != nil {
		t.Fatal(err)
	}
	// A burst: a comment and a close, one email each.
	if err := tr.Comment(ctx, src.In, iss.Key, "Fixed in R29.", as("alice")); err != nil {
		t.Fatal(err)
	}
	if err := tr.SetState(ctx, src.In, iss.Key, connect.StateClosed, connect.ReasonCompleted, as("alice")); err != nil {
		t.Fatal(err)
	}
	check("an assignment and a burst", deliver(),
		"alice: bob assigned carol.",
		"bob: alice commented: Fixed in R29. alice closed this as completed.",
		"dave: bob assigned carol. alice commented: Fixed in R29. alice closed this as completed.")

	// The repo goes private: dave, a subscriber with no access, hears
	// nothing more; bob, a writer, still does.
	if err := regs.SetVisibility(ctx, "acme", "pay", registry.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if err := tr.SetState(ctx, src.In, iss.Key, connect.StateOpen, "", as("alice")); err != nil {
		t.Fatal(err)
	}
	check("a reopen on a private repo", deliver(), "bob: alice reopened this.")
	// Unsubscribed, bob hears no more.
	if err := svc.Subscribe(ctx, rec, src.In.ID, iss.Key, ids["bob"], false); err != nil {
		t.Fatal(err)
	}
	if err := tr.SetState(ctx, src.In, iss.Key, connect.StateClosed, connect.ReasonNotPlanned, as("alice")); err != nil {
		t.Fatal(err)
	}
	check("after an unsubscribe", deliver())
}
