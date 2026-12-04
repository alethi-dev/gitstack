package server_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// mailbox is a Mailer that keeps what it was given.
type mailbox struct {
	mu   sync.Mutex
	sent []email.Message
}

func (m *mailbox) Send(_ context.Context, msg email.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *mailbox) last(t *testing.T) email.Message {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		t.Fatal("no email sent")
	}
	return m.sent[len(m.sent)-1]
}

var confirmLinkRE = regexp.MustCompile(`https?://\S+/settings/contact-email/confirm\?token=(\S+)`)

// linkToken is the token of the confirm link in msg.
func linkToken(t *testing.T, msg email.Message) string {
	t.Helper()
	m := confirmLinkRE.FindStringSubmatch(msg.Text)
	if m == nil {
		t.Fatalf("no confirm link in:\n%s", msg.Text)
	}
	tok, err := url.QueryUnescape(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type contactEnv struct {
	hs    *httptest.Server
	opts  server.Options
	db    *sql.DB
	mail  *mailbox
	audit *signInAudit
}

func contactServer(t *testing.T, configure ...func(*server.Options)) *contactEnv {
	t.Helper()
	env := &contactEnv{mail: &mailbox{}, audit: &signInAudit{}}
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, sqlDB *sql.DB) {
		for _, c := range configure {
			c(o)
		}
		env.db = sqlDB
		store := contactemail.New(sqlDB, o.Users)
		o.ContactEmails = store
		o.Notices = notices.NewNotifier(notices.NewOutbox(sqlDB, env.mail), store, "https://gitstack.example")
		o.Mailer = env.mail
		o.Audit = env.audit.record
	})
	env.hs, env.opts = hs, opts
	return env
}

// passkeyUser is a user with no email, signed in as of authedAt.
func (e *contactEnv) passkeyUser(t *testing.T, handle string, authedAt time.Time) (*users.User, string) {
	t.Helper()
	ulid := "01HZ" + strings.ToUpper(strings.Repeat(handle, 22))[:22]
	if err := e.opts.Users.Add(context.Background(), users.User{ULID: ulid, Handle: handle}); err != nil {
		t.Fatal(err)
	}
	u, _ := e.opts.Users.ByHandle(context.Background(), handle)
	return u, signInSession(t, e.opts, u, authedAt)
}

// post POSTs form to path as htmx from session sid: status, HX-Redirect,
// body.
func (e *contactEnv) post(t *testing.T, sid, path string, form url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.hs.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("HX-Redirect"), string(body)
}

// queued is the outbox's rows: "to | subject".
func (e *contactEnv) queued(t *testing.T) []string {
	t.Helper()
	rows, err := e.db.Query(`SELECT to_addr, subject FROM email_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var to, subject string
		if err := rows.Scan(&to, &subject); err != nil {
			t.Fatal(err)
		}
		out = append(out, to+" | "+subject)
	}
	return out
}

// A passkey user with no email adds one: Send link needs a recent sign-in,
// emails a link, and the link's page confirms it on a POST, for that
// account only. The address becomes the contact email, which is told so.
func TestSettingsContact_AddAndConfirm(t *testing.T) {
	t.Parallel()
	env := contactServer(t)
	pat, sid := env.passkeyUser(t, "pat", time.Now())
	_, staleSID := env.passkeyUser(t, "sam", time.Now().Add(-2*time.Hour))

	_, _, html := settingsGet(t, env.hs, sid, "/settings")
	doc := htmltest.Parse(t, html)
	doc.Assert(`#contact-email [data-contact-none]`, `#contact-email form[hx-post="/settings/contact-email/add"] input#gs-contact-add[type="email"]`)

	// An old sign-in re-authenticates first, keeping what was typed.
	if status, redirect, _ := env.post(t, staleSID, "/settings/contact-email/add", url.Values{"email": {"sam@example.com"}}); status != http.StatusNoContent || !strings.HasPrefix(redirect, "/login/reauth?next=") || !strings.Contains(redirect, "contact_add%3Dsam%2540example.com") {
		t.Fatalf("stale add = %d %q", status, redirect)
	}
	if status, _, frag := env.post(t, sid, "/settings/contact-email/add", url.Values{"email": {"not an address"}}); status != http.StatusOK || !strings.Contains(frag, "data-contact-error") {
		t.Fatalf("bad address = %d %s", status, frag)
	}

	status, _, frag := env.post(t, sid, "/settings/contact-email/add", url.Values{"email": {"Pat@Example.com"}})
	if status != http.StatusOK || !strings.Contains(frag, "data-contact-sent") || !strings.Contains(frag, "pat@example.com") {
		t.Fatalf("add = %d %s", status, frag)
	}
	msg := env.mail.last(t)
	if msg.To != "pat@example.com" || msg.Subject != "Confirm your email for GitStack" {
		t.Fatalf("link email = %+v", msg)
	}
	token := linkToken(t, msg)
	confirmPath := "/settings/contact-email/confirm?token=" + url.QueryEscape(token)

	// Signed out: sign in, then back to the link.
	if status, loc, _ := settingsGet(t, env.hs, "", confirmPath); status != http.StatusFound || loc != "/login?next="+url.QueryEscape(confirmPath) {
		t.Fatalf("signed-out confirm page = %d %q", status, loc)
	}
	// Another account sees a dead link and confirms nothing.
	if _, _, page := settingsGet(t, env.hs, staleSID, confirmPath); !strings.Contains(page, "data-contact-confirm-invalid") || strings.Contains(page, "pat@example.com") {
		t.Fatalf("other account's page:\n%s", page)
	}
	if _, redirect, _ := env.post(t, staleSID, "/settings/contact-email/confirm", url.Values{"token": {token}}); !strings.HasPrefix(redirect, "/settings/contact-email/confirm?token=") {
		t.Fatalf("other account's confirm redirect = %q", redirect)
	}
	// Opening the link changes nothing by itself.
	_, _, page := settingsGet(t, env.hs, sid, confirmPath)
	htmltest.Parse(t, page).Assert(`form[hx-post="/settings/contact-email/confirm"] input[name="token"]`, `[data-contact-confirm-address]`)
	if got, _ := env.opts.ContactEmails.Contact(context.Background(), pat); got != "" {
		t.Fatalf("contact after only opening the link = %q", got)
	}

	if status, redirect, _ := env.post(t, sid, "/settings/contact-email/confirm", url.Values{"token": {token}}); status != http.StatusNoContent || redirect != "/settings?contact_confirmed=1#account" {
		t.Fatalf("confirm = %d %q", status, redirect)
	}
	if got, _ := env.opts.ContactEmails.Contact(context.Background(), pat); got != "pat@example.com" {
		t.Fatalf("contact = %q", got)
	}
	emails, _ := env.opts.Users.Emails(context.Background(), pat.ULID)
	if len(emails) != 1 || emails[0].Source != users.EmailSourceConfirmed {
		t.Fatalf("emails = %+v", emails)
	}
	if got := env.queued(t); len(got) != 1 || got[0] != "pat@example.com | This is now your GitStack contact email" {
		t.Errorf("queued = %q; want only the new address told", got)
	}
	_, _, html = settingsGet(t, env.hs, sid, "/settings?contact_confirmed=1")
	htmltest.Parse(t, html).Assert(`#contact-email [data-contact-current]`, `#contact-email [data-contact-confirmed]`)
	if !strings.Contains(html, `>Confirmed<`) {
		t.Error("the emails row does not label the address Confirmed")
	}
	// The link is spent.
	if _, _, page := settingsGet(t, env.hs, sid, confirmPath); !strings.Contains(page, "data-contact-confirm-invalid") {
		t.Error("a used link still offers to confirm")
	}
}

// Choosing another address tells the old one (masked new address) and the
// new one; the same choice again sends nothing; a stale session
// re-authenticates first; an address not on the account is refused.
func TestSettingsContact_Choose(t *testing.T) {
	t.Parallel()
	env := contactServer(t)
	u, err := env.opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{
		ID: 7001, Login: "jo-gh", Email: "jo@work.example", VerifiedEmails: []string{"jo@work.example", "jo@home.example"},
	}, "jo", ""))
	if err != nil {
		t.Fatal(err)
	}
	sid := signInSession(t, env.opts, u, time.Now())
	stale := signInSession(t, env.opts, u, time.Now().Add(-2*time.Hour))

	_, _, html := settingsGet(t, env.hs, sid, "/settings")
	htmltest.Parse(t, html).Assert(`#gs-contact-email option[value="jo@work.example"][selected]`, `#gs-contact-email option[value="jo@home.example"]`)

	if _, redirect, _ := env.post(t, stale, "/settings/contact-email", url.Values{"email": {"jo@home.example"}}); !strings.HasPrefix(redirect, "/login/reauth?next=") {
		t.Fatalf("stale choose redirect = %q", redirect)
	}
	if _, _, frag := env.post(t, sid, "/settings/contact-email", url.Values{"email": {"else@example.com"}}); !strings.Contains(frag, "Pick one of the listed emails.") {
		t.Fatalf("foreign address: %s", frag)
	}
	status, _, frag := env.post(t, sid, "/settings/contact-email", url.Values{"email": {"jo@home.example"}})
	if status != http.StatusOK || !strings.Contains(frag, "data-contact-saved") || !strings.Contains(frag, `value="jo@home.example" selected`) {
		t.Fatalf("choose = %d %s", status, frag)
	}
	want := []string{
		"jo@work.example | Your GitStack contact email changed",
		"jo@home.example | This is now your GitStack contact email",
	}
	if got := env.queued(t); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("queued = %q; want %q", got, want)
	}
	var body string
	if err := env.db.QueryRow(`SELECT body_text FROM email_outbox WHERE to_addr = 'jo@work.example'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "j***@home.example") || strings.Contains(body, "jo@home.example") {
		t.Errorf("the old address learns the new one unmasked:\n%s", body)
	}
	// Saving the same choice again (even from a stale session) is no
	// change: no re-authentication, no notice.
	if status, redirect, _ := env.post(t, stale, "/settings/contact-email", url.Values{"email": {"jo@home.example"}}); status != http.StatusOK || redirect != "" {
		t.Fatalf("same choice = %d %q", status, redirect)
	}
	if got := env.queued(t); len(got) != 2 {
		t.Errorf("queued after an unchanged save = %q", got)
	}
	if len(env.audit.rows) != 1 || env.audit.rows[0] != u.ULID+" auth.contact_email user:"+u.ULID {
		t.Errorf("audit = %v", env.audit.rows)
	}
}

// An address another account holds is refused when the link is used,
// with the same words whoever holds it; too many links are refused.
func TestSettingsContact_TakenAndRateLimited(t *testing.T) {
	t.Parallel()
	env := contactServer(t)
	if _, err := env.opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{
		ID: 7002, Login: "kim-gh", Email: "kim@example.com", VerifiedEmails: []string{"kim@example.com"},
	}, "kim", "")); err != nil {
		t.Fatal(err)
	}
	_, sid := env.passkeyUser(t, "pat", time.Now())
	if _, _, frag := env.post(t, sid, "/settings/contact-email/add", url.Values{"email": {"kim@example.com"}}); !strings.Contains(frag, "data-contact-sent") {
		t.Fatalf("add of a held address must look like any other: %s", frag)
	}
	token := linkToken(t, env.mail.last(t))
	if _, redirect, _ := env.post(t, sid, "/settings/contact-email/confirm", url.Values{"token": {token}}); redirect != "/settings?contact_err=taken#account" {
		t.Fatalf("confirm of a held address = %q", redirect)
	}
	_, _, html := settingsGet(t, env.hs, sid, "/settings?contact_err=taken")
	if !strings.Contains(html, "That email can&#39;t be added to this account.") {
		t.Error("no refusal line on the page")
	}
	for range contactemail.PerUser - 1 {
		env.post(t, sid, "/settings/contact-email/add", url.Values{"email": {"pat@example.com"}})
	}
	if _, _, frag := env.post(t, sid, "/settings/contact-email/add", url.Values{"email": {"pat@example.com"}}); !strings.Contains(frag, "Too many links sent. Try again later.") || !strings.Contains(frag, `value="pat@example.com"`) {
		t.Fatalf("over the limit: %s", frag)
	}
}

// A server without contact emails shows no rows and has no routes.
func TestSettingsContact_Off(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	u, err := opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 7003, Login: "lee-gh"}, "lee", ""))
	if err != nil {
		t.Fatal(err)
	}
	sid := signInSession(t, opts, u, time.Now())
	if _, _, html := settingsGet(t, hs, sid, "/settings"); strings.Contains(html, "contact-email") {
		t.Error("contact rows shown with no store")
	}
	if status, _, _ := settingsGet(t, hs, sid, "/settings/contact-email/confirm?token=x"); status != http.StatusNotFound {
		t.Errorf("confirm page = %d; want 404", status)
	}
}

// The confirm link's page carries its token in the URL, so it loads no
// analytics: nothing could send that URL to PostHog.
func TestSettingsContact_ConfirmPageHasNoAnalytics(t *testing.T) {
	t.Parallel()
	env := contactServer(t, func(o *server.Options) {
		// A dead local address: nothing here reaches PostHog.
		o.Analytics = analytics.New("phc_x", "http://127.0.0.1:9")
	})
	_, sid := env.passkeyUser(t, "pat", time.Now())
	_, _, page := settingsGet(t, env.hs, sid, "/settings/contact-email/confirm?token=tok_secret")
	doc := htmltest.Parse(t, page)
	doc.Assert(`[data-contact-confirm-invalid]`)
	doc.AssertNone(`meta[name="posthog-key"]`)
	// Settings itself still loads analytics.
	_, _, settings := settingsGet(t, env.hs, sid, "/settings")
	htmltest.Parse(t, settings).Assert(`meta[name="posthog-key"]`)
}
