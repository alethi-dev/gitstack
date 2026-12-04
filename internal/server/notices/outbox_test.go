package notices_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/notices"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// fakeSender records every message and fails while fail is set.
type fakeSender struct {
	mu   sync.Mutex
	sent []email.Message
	fail error
}

func (f *fakeSender) Send(_ context.Context, msg email.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.sent = append(f.sent, msg)
	return nil
}

func (f *fakeSender) messages() []email.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]email.Message(nil), f.sent...)
}

// clock is a test clock the outbox reads.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newOutbox(t *testing.T, send notices.Sender) (*notices.Outbox, *sql.DB, *clock) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	c := &clock{t: time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)}
	o := notices.NewOutbox(sqlDB, send)
	o.SetClock(c.now)
	return o, sqlDB, c
}

func msg(to string) email.Message {
	return email.Message{To: to, Subject: "s", HTML: "<p>h</p>", Text: "t"}
}

func rowState(t *testing.T, sqlDB *sql.DB, key string) (state string, attempts int, lastErr string) {
	t.Helper()
	if err := sqlDB.QueryRow(`SELECT state, attempts, last_error FROM email_outbox WHERE key = $1`, key).Scan(&state, &attempts, &lastErr); err != nil {
		t.Fatal(err)
	}
	return state, attempts, lastErr
}

// A queued notice is sent once, under its key as Resend's idempotency
// key; a second enqueue of the key and a second pass send nothing.
func TestOutboxSendsOnce(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, sqlDB, _ := newOutbox(t, send)
	queued, err := o.Enqueue(ctx, "security", "k1", msg("ada@example.com"))
	if err != nil || !queued {
		t.Fatalf("enqueue = %v, %v", queued, err)
	}
	if again, err := o.Enqueue(ctx, "security", "k1", msg("someone@example.com")); err != nil || again {
		t.Fatalf("second enqueue = %v, %v; want a no-op", again, err)
	}
	if n := o.Drain(ctx); n != 1 {
		t.Fatalf("drain sent %d; want 1", n)
	}
	if n := o.Drain(ctx); n != 0 {
		t.Fatalf("second drain sent %d; want 0", n)
	}
	got := send.messages()
	if len(got) != 1 || got[0].To != "ada@example.com" || got[0].IdempotencyKey != "k1" || got[0].HTML != "<p>h</p>" || got[0].Text != "t" {
		t.Fatalf("sent %+v", got)
	}
	if state, attempts, _ := rowState(t, sqlDB, "k1"); state != "sent" || attempts != 1 {
		t.Errorf("row = %s after %d attempts", state, attempts)
	}
	if has, _ := o.Has(ctx, "k1"); !has {
		t.Error("Has(k1) = false")
	}
}

// Two drainers at once (two servers during a deploy) send every row
// exactly once between them.
func TestOutboxTwoDrainersSendEachRowOnce(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, sqlDB, c := newOutbox(t, send)
	other := notices.NewOutbox(sqlDB, send)
	other.SetClock(c.now)
	const rows = 40
	for i := range rows {
		if _, err := o.Enqueue(ctx, "security", fmt.Sprintf("k%d", i), msg(fmt.Sprintf("u%d@example.com", i))); err != nil {
			t.Fatal(err)
		}
	}
	dbtest.Together(func() { o.Drain(ctx) }, func() { other.Drain(ctx) })
	seen := map[string]int{}
	for _, m := range send.messages() {
		seen[m.IdempotencyKey]++
	}
	if len(seen) != rows {
		t.Fatalf("sent %d distinct rows; want %d", len(seen), rows)
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s sent %d times", k, n)
		}
	}
}

// A transient failure is tried again after its delay, not before; a
// rejection Resend calls permanent is failed at once.
func TestOutboxRetriesTransientFailsPermanent(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{fail: errors.New("connection reset")}
	o, sqlDB, c := newOutbox(t, send)
	if _, err := o.Enqueue(ctx, "security", "k1", msg("ada@example.com")); err != nil {
		t.Fatal(err)
	}
	o.Drain(ctx)
	if state, attempts, lastErr := rowState(t, sqlDB, "k1"); state != "pending" || attempts != 1 || lastErr != "connection reset" {
		t.Fatalf("after a transient failure: %s, %d, %q", state, attempts, lastErr)
	}
	send.mu.Lock()
	send.fail = nil
	send.mu.Unlock()
	c.add(30 * time.Second)
	if n := o.Drain(ctx); n != 0 {
		t.Fatalf("drain before the retry delay sent %d", n)
	}
	c.add(time.Minute)
	if n := o.Drain(ctx); n != 1 {
		t.Fatalf("drain after the delay sent %d; want 1", n)
	}

	// A 422 from Resend.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"invalid to"}`))
	}))
	defer srv.Close()
	rejecting, sqlDB2, _ := newOutbox(t, email.New("re_test", "GitStack <n@example.com>", email.WithEndpoint(srv.URL)))
	if _, err := rejecting.Enqueue(ctx, "security", "k2", msg("bad@example.com")); err != nil {
		t.Fatal(err)
	}
	rejecting.Drain(ctx)
	if state, attempts, lastErr := rowState(t, sqlDB2, "k2"); state != "failed" || attempts != 1 || !strings.Contains(lastErr, "invalid to") || strings.Contains(lastErr, "re_test") {
		t.Errorf("after a 422: %s, %d, %q", state, attempts, lastErr)
	}
}

// A row that keeps failing is failed after its last attempt.
func TestOutboxGivesUpAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{fail: errors.New("timeout")}
	o, sqlDB, c := newOutbox(t, send)
	if _, err := o.Enqueue(ctx, "grace", "k1", msg("ada@example.com")); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		o.Drain(ctx)
		c.add(3 * time.Hour)
	}
	if state, attempts, _ := rowState(t, sqlDB, "k1"); state != "failed" || attempts != 5 {
		t.Errorf("row = %s after %d attempts; want failed after 5", state, attempts)
	}
}

// A row a server claimed and never finished (it died mid-send) is sent
// again, under the same key, once it has been stuck long enough.
func TestOutboxRequeuesRowLostMidSend(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, sqlDB, c := newOutbox(t, send)
	if _, err := o.Enqueue(ctx, "security", "k1", msg("ada@example.com")); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`UPDATE email_outbox SET state = 'sending', attempts = 1, claimed_at = $1 WHERE key = 'k1'`, c.now()); err != nil {
		t.Fatal(err)
	}
	if n := o.Drain(ctx); n != 0 {
		t.Fatalf("a freshly claimed row was sent again (%d)", n)
	}
	c.add(11 * time.Minute)
	if n := o.Drain(ctx); n != 1 {
		t.Fatalf("drain after the stuck window sent %d; want 1", n)
	}
	if got := send.messages(); len(got) != 1 || got[0].IdempotencyKey != "k1" {
		t.Errorf("sent %+v", got)
	}
}

// Old finished rows lose their address and bodies but keep their key, so
// the notice is never queued again.
func TestOutboxScrubKeepsKey(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, sqlDB, c := newOutbox(t, send)
	if _, err := o.Enqueue(ctx, "grace", "grace:sub:1:started:u", msg("ada@example.com")); err != nil {
		t.Fatal(err)
	}
	o.Drain(ctx)
	c.add(31 * 24 * time.Hour)
	o.Drain(ctx)
	var to, body string
	var scrubbed bool
	if err := sqlDB.QueryRow(`SELECT to_addr, body_text, scrubbed FROM email_outbox WHERE key = 'grace:sub:1:started:u'`).Scan(&to, &body, &scrubbed); err != nil {
		t.Fatal(err)
	}
	if to != "" || body != "" || !scrubbed {
		t.Errorf("after 31 days: to %q body %q scrubbed %v", to, body, scrubbed)
	}
	if again, err := o.Enqueue(ctx, "grace", "grace:sub:1:started:u", msg("ada@example.com")); err != nil || again {
		t.Errorf("enqueue of a scrubbed key = %v, %v; want a no-op", again, err)
	}
}

// contacts is a fixed contact email per user.
type contacts map[string]string

func (c contacts) Contact(_ context.Context, u *users.User) (string, error) { return c[u.ULID], nil }

// Security goes to the user's contact email and fills in the account, the
// time, the host and the settings link; a user with no contact email gets
// nothing; a nil notifier is safe.
func TestNotifierSecurity(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, _, c := newOutbox(t, send)
	n := notices.NewNotifier(o, contacts{"U1": "joel@example.com"}, "https://gitstack.example/")
	n.SetClock(c.now)
	n.Security(ctx, &users.User{ULID: "U1", Handle: "joel"}, email.Security{Kind: email.PasskeyAdded, Detail: "Laptop"})
	n.Security(ctx, &users.User{ULID: "U2", Handle: "nomail"}, email.Security{Kind: email.PasskeyAdded, Detail: "Laptop"})
	var none *notices.Notifier
	none.Security(ctx, &users.User{ULID: "U1"}, email.Security{Kind: email.PasskeyAdded})
	o.Drain(ctx)
	got := send.messages()
	if len(got) != 1 {
		t.Fatalf("sent %d; want 1", len(got))
	}
	for _, want := range []string{"@joel on November 21, 2026 at 12:00 PM UTC", "https://gitstack.example/settings#sign-in", "@joel on gitstack.example"} {
		if !strings.Contains(got[0].Text, want) {
			t.Errorf("text missing %q:\n%s", want, got[0].Text)
		}
	}
	if got[0].To != "joel@example.com" || !strings.HasPrefix(got[0].IdempotencyKey, "security:U1:") {
		t.Errorf("to %q key %q", got[0].To, got[0].IdempotencyKey)
	}
}

// Grace queues under the caller's key, once.
func TestNotifierGraceOnce(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, _, _ := newOutbox(t, send)
	n := notices.NewNotifier(o, contacts{}, "https://gitstack.example")
	g := email.Grace{Stage: email.GraceStarted, Namespace: "acme", Until: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), BillingURL: n.URL("/acme/-/settings")}
	const key = "grace:sub_1:1764892800:started:U1"
	if n.Queued(ctx, key) {
		t.Fatal("queued before any send")
	}
	n.Grace(ctx, key, "owner@example.com", g)
	n.Grace(ctx, key, "owner@example.com", g)
	if !n.Queued(ctx, key) {
		t.Fatal("not queued")
	}
	o.Drain(ctx)
	if got := send.messages(); len(got) != 1 || got[0].Subject != "We couldn't charge the payment method for acme" {
		t.Fatalf("sent %+v", got)
	}
}

func TestMethodLabel(t *testing.T) {
	for _, tc := range []struct {
		id   users.Identity
		oidc string
		want string
	}{
		{users.Identity{Method: users.MethodPasskey, Name: "Laptop"}, "", "Laptop"},
		{users.Identity{Method: users.MethodPasskey}, "", "Passkey"},
		{users.GitHubIdentity(1, "octo"), "", "GitHub (@octo)"},
		{users.Identity{Method: users.MethodOIDC, Name: "jo@corp.example"}, "Okta", "Okta (jo@corp.example)"},
		{users.Identity{Method: users.MethodOIDC}, "", "Single sign-on"},
	} {
		if got := notices.MethodLabel(tc.id, tc.oidc); got != tc.want {
			t.Errorf("MethodLabel(%+v) = %q; want %q", tc.id, got, tc.want)
		}
	}
}

// SignInChanged picks the passkey or sign-in notice by method.
func TestNotifierSignInChanged(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, _, _ := newOutbox(t, send)
	n := notices.NewNotifier(o, contacts{"U1": "joel@example.com"}, "https://gitstack.example")
	u := &users.User{ULID: "U1", Handle: "joel"}
	n.SignInChanged(ctx, u, users.Identity{Method: users.MethodPasskey, Name: "Laptop"}, "", false)
	n.SignInChanged(ctx, u, users.GitHubIdentity(1, "octo"), "", true)
	o.Drain(ctx)
	got := send.messages()
	if len(got) != 2 || got[0].Subject != "A passkey was removed from your GitStack account" || got[1].Subject != "A sign-in method was added to your GitStack account" {
		t.Fatalf("sent %+v", got)
	}
	if !strings.Contains(got[1].Text, "GitHub (@octo) can now sign in to @joel") {
		t.Errorf("text:\n%s", got[1].Text)
	}
}

// A security notice is written in the user's own time zone; a user who set
// none gets UTC, labeled.
func TestNotifierSecurityUsesTimeZone(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, sqlDB, c := newOutbox(t, send)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle, time_zone) VALUES ('U1', 'joel', 'America/New_York'), ('U2', 'pat', '')`); err != nil {
		t.Fatal(err)
	}
	n := notices.NewNotifier(o, contacts{"U1": "joel@example.com", "U2": "pat@example.com"}, "https://gitstack.example")
	n.SetClock(c.now)
	n.Security(ctx, &users.User{ULID: "U1", Handle: "joel"}, email.Security{Kind: email.RecoveryCodesMade})
	n.Security(ctx, &users.User{ULID: "U2", Handle: "pat"}, email.Security{Kind: email.RecoveryCodesMade})
	o.Drain(ctx)
	got := send.messages()
	if len(got) != 2 {
		t.Fatalf("sent %d", len(got))
	}
	for i, want := range []string{"November 21, 2026 at 7:00 AM EST", "November 21, 2026 at 12:00 PM UTC"} {
		if !strings.Contains(got[i].Text, want) {
			t.Errorf("%s: text missing %q:\n%s", got[i].To, want, got[i].Text)
		}
	}
}

// Zone reads the user's zone, so a notice sent after the account is gone
// (account deleted) can carry it; a nil notifier or user is UTC.
func TestNotifierZone(t *testing.T) {
	o, sqlDB, _ := newOutbox(t, &fakeSender{})
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle, time_zone) VALUES ('U1', 'joel', 'America/New_York')`); err != nil {
		t.Fatal(err)
	}
	n := notices.NewNotifier(o, contacts{}, "https://gitstack.example")
	if got := n.Zone(context.Background(), &users.User{ULID: "U1"}); got.String() != "America/New_York" {
		t.Errorf("zone = %v", got)
	}
	if got := n.Zone(context.Background(), &users.User{ULID: "gone"}); got != time.UTC {
		t.Errorf("zone of a missing user = %v", got)
	}
	var none *notices.Notifier
	if got := none.Zone(context.Background(), &users.User{ULID: "U1"}); got != time.UTC {
		t.Errorf("nil notifier zone = %v", got)
	}
}

// WithSupport names the help address in the notices that send the reader
// for help.
func TestNotifierSupport(t *testing.T) {
	ctx := context.Background()
	send := &fakeSender{}
	o, _, _ := newOutbox(t, send)
	n := notices.NewNotifier(o, contacts{}, "https://gitstack.example").WithSupport("support@alethi.dev")
	n.SecurityTo(ctx, "joel@example.com", &users.User{ULID: "U1", Handle: "joel"}, email.Security{Kind: email.AccountDeleted})
	o.Drain(ctx)
	if got := send.messages(); len(got) != 1 || !strings.Contains(got[0].Text, "email support@alethi.dev.") {
		t.Fatalf("sent %+v", got)
	}
}
