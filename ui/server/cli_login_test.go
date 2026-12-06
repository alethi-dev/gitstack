package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// cliLoginClock is a settable clock for the handshake store.
type cliLoginClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *cliLoginClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *cliLoginClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// testCLILogins drives a real clihandshake.Store; Approve checks the code
// as the real one does (skipping it for a code-optional login), then marks
// the handshake ready with a fake device instead of minting one.
type testCLILogins struct{ store *clihandshake.Store }

func (l testCLILogins) Lookup(ctx context.Context, id string) (clihandshake.Pending, bool, error) {
	return l.store.Lookup(ctx, id)
}

func (l testCLILogins) Approve(ctx context.Context, id, code string, u *users.User) (string, error) {
	p, _, err := l.store.Lookup(ctx, id)
	if err != nil {
		return "", err
	}
	if !p.CodeOptional {
		if err := l.store.CheckCode(ctx, id, code); err != nil {
			return "", err
		}
	}
	if err := l.store.MarkReady(ctx, id, u.ULID, "device-"+id, "token-"+id); err != nil {
		return "", err
	}
	return "device-" + id, nil
}

func (l testCLILogins) Deny(ctx context.Context, id string) error { return l.store.Cancel(ctx, id) }

type auditRow struct{ actor, action, targetType, targetID string }

type cliLoginEnv struct {
	url   string
	store *clihandshake.Store
	clock *cliLoginClock
	opts  server.Options
	// codes holds each begun login's user code, by handshake id.
	codes  sync.Map
	mu     sync.Mutex
	audits []auditRow
}

func newCLILoginEnv(t *testing.T) *cliLoginEnv {
	t.Helper()
	env := &cliLoginEnv{clock: &cliLoginClock{t: time.Now()}}
	env.store = clihandshake.NewStore(env.clock.now, nil)
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.CLILogins = testCLILogins{env.store}
		o.Audit = func(_ context.Context, actor, action, targetType, targetID string, _ map[string]any) {
			env.mu.Lock()
			env.audits = append(env.audits, auditRow{actor, action, targetType, targetID})
			env.mu.Unlock()
		}
	})
	env.url, env.opts = hs.URL, opts
	return env
}

// testChallenge is a code challenge as gs sends one: 64 hex characters,
// inside RFC 7636's bounds, which Begin enforces.
const testChallenge = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

func (env *cliLoginEnv) begin(t *testing.T, ip string) string {
	t.Helper()
	return env.beginLogin(t, ip, false)
}

// beginLogin begins a login from ip; codeOptional begins it as a gs too
// old to print the code does before a gs that prints it is published.
func (env *cliLoginEnv) beginLogin(t *testing.T, ip string, codeOptional bool) string {
	t.Helper()
	id, code, err := env.store.Begin(context.Background(), testChallenge, "joel-mbp", ip, clihandshake.BeginOptions{CodeOptional: codeOptional})
	if err != nil {
		t.Fatal(err)
	}
	env.codes.Store(id, code)
	return id
}

// code is the user code gs would print for login id ("" for one this env
// never began).
func (env *cliLoginEnv) code(id string) string {
	c, _ := env.codes.Load(id)
	s, _ := c.(string)
	return s
}

func (env *cliLoginEnv) status(t *testing.T, id string) clihandshake.Status {
	t.Helper()
	p, ok, _ := env.store.Lookup(context.Background(), id)
	if !ok {
		t.Fatalf("handshake %s gone", id)
	}
	return p.Status
}

// noRedirect is a client that reports redirects instead of following them.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func cliLoginGet(t *testing.T, env *cliLoginEnv, id string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	return cliLoginGetQuery(t, env, "h="+url.QueryEscape(id), cookie)
}

// cliLoginGetQuery opens the confirm page with query as its query string.
func cliLoginGetQuery(t *testing.T, env *cliLoginEnv, query string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, env.url+"/login/cli?"+query, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// cliLoginPost presses Approve or Deny; Approve types the login's own code.
func cliLoginPost(t *testing.T, env *cliLoginEnv, action, id string, cookie *http.Cookie, csrf string) (*http.Response, string) {
	t.Helper()
	return cliLoginPostCode(t, env, action, id, env.code(id), cookie, csrf)
}

// cliLoginPostCode presses Approve or Deny with code in the code field.
func cliLoginPostCode(t *testing.T, env *cliLoginEnv, action, id, code string, cookie *http.Cookie, csrf string) (*http.Response, string) {
	t.Helper()
	form := url.Values{"h": {id}}
	if action == "approve" {
		form.Set("code", code)
	}
	req, _ := http.NewRequest(http.MethodPost, env.url+"/login/cli/"+action,
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// A browser that is not signed in is sent to sign in, and comes back here.
func TestCLILoginSignedOutGoesToSignIn(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	id := env.begin(t, "127.0.0.1")

	res, _ := cliLoginGet(t, env, id, nil)
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", res.StatusCode)
	}
	want := "/login?next=" + url.QueryEscape("/login/cli?h="+id)
	if loc := res.Header.Get("Location"); loc != want {
		t.Errorf("Location = %q; want %q", loc, want)
	}
}

// Signed in, the page shows what is asking and the account it signs gs in
// as, with Approve and Deny. Viewing it decides nothing.
func TestCLILoginConfirmPageShowsWhatIsAsking(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")

	res, html := cliLoginGet(t, env, id, cookie)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", res.StatusCode, html)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q; want DENY", got)
	}
	doc := htmltest.Parse(t, html)
	if !doc.Has(`[data-cli-login="confirm"]`) {
		t.Fatalf("not the confirm state; body=%s", html)
	}
	for _, want := range []string{"Sign in gs as", "joel", "Device calls itself", "joel-mbp", "just now", "127.0.0.1"} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if !doc.Has(`form[method="post"][action="/login/cli/approve"] input[name="h"][value="`+id+`"]`) ||
		!doc.Has(`form[method="post"][action="/login/cli/deny"] input[name="h"][value="`+id+`"]`) {
		t.Errorf("Approve and Deny forms missing; body=%s", html)
	}
	if !doc.Has(`meta[name="csrf-token"][content="csrf-feedback"]`) {
		t.Errorf("page does not carry the session's CSRF token; body=%s", html)
	}
	if doc.Has(`[data-cli-other-network]`) {
		t.Errorf("same-address login shows the different-network warning")
	}
	if !doc.Has(`button.gs-btn-primary[data-cli-approve]`) || !doc.Has(`button.gs-btn-secondary[data-cli-deny]`) {
		t.Errorf("without the warning Approve should be primary and Deny secondary; body=%s", html)
	}
	if strings.Contains(html, "<script>") {
		t.Errorf("page has an inline script")
	}
	if s := env.status(t, id); s != clihandshake.StatusPending {
		t.Errorf("status after GET = %v; want pending (a GET never decides)", s)
	}
}

// A login begun from another address, or from an unknown one, carries a
// warning above the buttons.
func TestCLILoginWarnsWhenStartedFromAnotherNetwork(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)

	for _, tc := range []struct{ ip, shown string }{
		{"203.0.113.9", "203.0.113.9"},
		{"", "unknown"},
	} {
		id := env.begin(t, tc.ip)
		_, html := cliLoginGet(t, env, id, cookie)
		doc := htmltest.Parse(t, html)
		if !doc.Has(`[data-cli-other-network][role="alert"] svg`) {
			t.Errorf("start ip %q: no different-network warning; body=%s", tc.ip, html)
		}
		if !doc.Has(`button.gs-btn-primary[data-cli-deny]`) || !doc.Has(`button.gs-btn-secondary[data-cli-approve]`) {
			t.Errorf("start ip %q: with the warning Deny should be primary and Approve secondary; body=%s", tc.ip, html)
		}
		if !strings.Contains(html, "Started from a different network than this browser.") {
			t.Errorf("start ip %q: warning text missing", tc.ip)
		}
		if !strings.Contains(html, "Deny if someone sent you this link or code.") {
			t.Errorf("start ip %q: warning does not say to deny a link or code someone sent", tc.ip)
		}
		if !doc.Has(`[data-cli-ip]`) || !strings.Contains(html, tc.shown) {
			t.Errorf("start ip %q: page does not show %q", tc.ip, tc.shown)
		}
	}
}

// Approve needs the session's CSRF token. With it, the handshake is
// approved once for the signed-in account, audited, and spent: a second
// approval or a deny afterwards gets the expired page.
func TestCLILoginApprove(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	uid, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")

	if res, _ := cliLoginPost(t, env, "approve", id, cookie, ""); res.StatusCode != http.StatusForbidden {
		t.Errorf("approve without CSRF status = %d; want 403", res.StatusCode)
	}
	if res, _ := cliLoginPost(t, env, "approve", id, cookie, "csrf-wrong"); res.StatusCode != http.StatusForbidden {
		t.Errorf("approve with a wrong CSRF token status = %d; want 403", res.StatusCode)
	}
	if res, _ := cliLoginPost(t, env, "approve", id, nil, "csrf-feedback"); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("approve with no session status = %d; want 401", res.StatusCode)
	}
	if s := env.status(t, id); s != clihandshake.StatusPending {
		t.Fatalf("status after refused approvals = %v; want pending", s)
	}

	res, html := cliLoginPost(t, env, "approve", id, cookie, "csrf-feedback")
	if res.StatusCode != http.StatusOK || !strings.Contains(html, `data-cli-login="approved"`) {
		t.Fatalf("approve: status = %d; body=%s", res.StatusCode, html)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q; want DENY", got)
	}
	// htmx would put the POST's URL in the address bar, where a reload
	// gets 405; the page asks for the confirm page's URL instead.
	if got, want := res.Header.Get("HX-Push-Url"), "/login/cli?h="+id; got != want {
		t.Errorf("HX-Push-Url = %q; want %q", got, want)
	}
	if !strings.Contains(html, "Return to your terminal") {
		t.Errorf("approved page missing its heading; body=%s", html)
	}
	if s := env.status(t, id); s != clihandshake.StatusReady {
		t.Errorf("status = %v; want ready", s)
	}
	if p, _, _ := env.store.Lookup(context.Background(), id); p.UserULID != uid {
		t.Errorf("approved for user %q; want the signed-in %q", p.UserULID, uid)
	}
	env.mu.Lock()
	audits := append([]auditRow(nil), env.audits...)
	env.mu.Unlock()
	if len(audits) != 1 || audits[0] != (auditRow{uid, "cli_login.approve", "device", "device-" + id}) {
		t.Errorf("audit = %+v; want one cli_login.approve by %s", audits, uid)
	}

	id2 := env.begin(t, "127.0.0.1")
	cliLoginPost(t, env, "approve", id2, cookie, "csrf-feedback")
	for _, action := range []string{"approve", "deny"} {
		_, html := cliLoginPost(t, env, action, id2, cookie, "csrf-feedback")
		if !strings.Contains(html, `data-cli-login="gone"`) {
			t.Errorf("%s after approval: not the expired page; body=%s", action, html)
		}
	}
	if s := env.status(t, id2); s != clihandshake.StatusReady {
		t.Errorf("status = %v; want still ready", s)
	}
}

// Deny cancels the handshake, audited; it cannot be approved afterwards.
func TestCLILoginDeny(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	uid, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "203.0.113.9")

	if res, _ := cliLoginPost(t, env, "deny", id, cookie, ""); res.StatusCode != http.StatusForbidden {
		t.Errorf("deny without CSRF status = %d; want 403", res.StatusCode)
	}
	res, html := cliLoginPost(t, env, "deny", id, cookie, "csrf-feedback")
	if res.StatusCode != http.StatusOK || !strings.Contains(html, `data-cli-login="denied"`) {
		t.Fatalf("deny: status = %d; body=%s", res.StatusCode, html)
	}
	if got, want := res.Header.Get("HX-Push-Url"), "/login/cli?h="+id; got != want {
		t.Errorf("HX-Push-Url = %q; want %q", got, want)
	}
	if s := env.status(t, id); s != clihandshake.StatusCancelled {
		t.Errorf("status = %v; want cancelled", s)
	}
	if _, html := cliLoginPost(t, env, "approve", id, cookie, "csrf-feedback"); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("approve after deny: not the expired page; body=%s", html)
	}
	if s := env.status(t, id); s != clihandshake.StatusCancelled {
		t.Errorf("status after approve-after-deny = %v; want cancelled", s)
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	if len(env.audits) != 1 || env.audits[0] != (auditRow{uid, "cli_login.deny", "cli_handshake", id}) {
		t.Errorf("audit = %+v; want one cli_login.deny by %s", env.audits, uid)
	}
}

// Unknown and expired logins get the expired page, and an approval after
// expiry approves nothing.
func TestCLILoginExpired(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)

	_, html := cliLoginGet(t, env, "never-existed", nil)
	if !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("unknown id: not the expired page; body=%s", html)
	}

	id := env.begin(t, "127.0.0.1")
	env.clock.add(clihandshake.TTL)
	if _, html := cliLoginGet(t, env, id, cookie); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("expired GET: not the expired page; body=%s", html)
	}
	if _, html := cliLoginPost(t, env, "approve", id, cookie, "csrf-feedback"); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("expired approve: not the expired page; body=%s", html)
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	if len(env.audits) != 0 {
		t.Errorf("audit = %+v; want none", env.audits)
	}
}

// staleSession signs uid in on a new session whose sign-in is older than
// the recent-authentication window, as a week-old session is.
func staleSession(t *testing.T, opts server.Options, uid string) *http.Cookie {
	t.Helper()
	sid := "stale-session-" + uid
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-stale",
		ExpiresAt: time.Now().Add(time.Hour),
		AuthedAt:  time.Now().Add(-sessions.RecentAuth - time.Minute),
	})
	return &http.Cookie{Name: sessions.CookieName, Value: sid}
}

// A session whose sign-in is not recent goes to the re-authentication page
// and comes back here; one from before sign-in times were recorded too.
func TestCLILoginNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	uid, _ := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")
	want := "/login/reauth?next=" + url.QueryEscape("/login/cli?h="+id)

	old := &http.Cookie{Name: sessions.CookieName, Value: "unrecorded-" + uid}
	env.opts.Sessions.Put(context.Background(), old.Value, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-old", ExpiresAt: time.Now().Add(time.Hour),
	})
	for name, cookie := range map[string]*http.Cookie{"stale": staleSession(t, env.opts, uid), "unrecorded": old} {
		res, _ := cliLoginGet(t, env, id, cookie)
		if res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
			t.Errorf("%s session: status %d, Location %q; want 302 to %q", name, res.StatusCode, res.Header.Get("Location"), want)
		}
	}
	if s := env.status(t, id); s != clihandshake.StatusPending {
		t.Errorf("status = %v; want pending", s)
	}
}

// An Approve from a page left open past the window approves nothing and
// sends the browser to re-authenticate (an htmx redirect); Deny still
// works.
func TestCLILoginApproveNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	uid, _ := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	stale := staleSession(t, env.opts, uid)
	id := env.begin(t, "127.0.0.1")

	res, _ := cliLoginPost(t, env, "approve", id, stale, "csrf-stale")
	want := "/login/reauth?next=" + url.QueryEscape("/login/cli?h="+id)
	if res.StatusCode != http.StatusNoContent || res.Header.Get("HX-Redirect") != want {
		t.Errorf("stale approve: status %d, HX-Redirect %q; want 204 to %q", res.StatusCode, res.Header.Get("HX-Redirect"), want)
	}
	if s := env.status(t, id); s != clihandshake.StatusPending {
		t.Fatalf("status after a stale approve = %v; want pending", s)
	}
	env.mu.Lock()
	audits := len(env.audits)
	env.mu.Unlock()
	if audits != 0 {
		t.Errorf("a refused approve was audited")
	}

	if _, html := cliLoginPost(t, env, "deny", id, stale, "csrf-stale"); !strings.Contains(html, `data-cli-login="denied"`) {
		t.Errorf("stale deny: not denied; body=%s", html)
	}
}

// The page asks for the code gs printed, in a field of the Approve form.
// It never shows the code, and never fills the field: not from the
// login, and not from the link, which a phishing message could carry
// with the sender's own code in it.
func TestCLILoginConfirmPageAsksForTheCode(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")
	code := env.code(id)

	h := "h=" + url.QueryEscape(id)
	for _, link := range []string{h, h + "&code=" + url.QueryEscape(code), h + "&user_code=" + url.QueryEscape(code)} {
		_, html := cliLoginGetQuery(t, env, link, cookie)
		doc := htmltest.Parse(t, html)
		if !doc.Has(`input[name="code"][form="cli-approve"][required][autocomplete="off"]`) ||
			!doc.Has(`form#cli-approve[method="post"][action="/login/cli/approve"]`) {
			t.Errorf("link %q: no code field in the Approve form; body=%s", link, html)
		}
		if doc.Has(`input[name="code"][value]`) {
			t.Errorf("link %q: the code field is filled in; body=%s", link, html)
		}
		if strings.Contains(html, code) || strings.Contains(html, strings.ReplaceAll(code, "-", "")) {
			t.Errorf("link %q: the page shows the login's code %q", link, code)
		}
	}
}

// Approve with a wrong or missing code approves nothing: the page asks
// again with a note, and the right code still works afterwards.
func TestCLILoginApproveRefusesAWrongCode(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")

	for _, tc := range []struct{ code, note string }{
		{"", "Enter the code from your terminal."},
		{"   ", "Enter the code from your terminal."},
		{otherUserCode(env.code(id)), "That code does not match."},
	} {
		res, html := cliLoginPostCode(t, env, "approve", id, tc.code, cookie, "csrf-feedback")
		doc := htmltest.Parse(t, html)
		if res.StatusCode != http.StatusOK || !doc.Has(`[data-cli-login="confirm"]`) {
			t.Fatalf("code %q: status %d, not the confirm page; body=%s", tc.code, res.StatusCode, html)
		}
		if !doc.Has(`[data-cli-code-error][role="alert"]`) || !strings.Contains(html, tc.note) {
			t.Errorf("code %q: no %q note; body=%s", tc.code, tc.note, html)
		}
		if !doc.Has(`input[name="code"][aria-invalid="true"]`) || doc.Has(`input[name="code"][value]`) {
			t.Errorf("code %q: the field is not marked invalid and empty; body=%s", tc.code, html)
		}
		if s := env.status(t, id); s != clihandshake.StatusPending {
			t.Fatalf("code %q: status = %v; want pending", tc.code, s)
		}
	}
	env.mu.Lock()
	audits := len(env.audits)
	env.mu.Unlock()
	if audits != 0 {
		t.Errorf("a refused approve was audited")
	}
	if _, html := cliLoginPost(t, env, "approve", id, cookie, "csrf-feedback"); !strings.Contains(html, `data-cli-login="approved"`) {
		t.Errorf("right code after wrong ones: not approved; body=%s", html)
	}
}

// Too many wrong codes lock the login: the page says so, and the link
// approves nothing afterwards, not even with the right code.
func TestCLILoginLocksAfterTooManyWrongCodes(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.begin(t, "127.0.0.1")
	wrong := otherUserCode(env.code(id))

	var html string
	for i := 0; i < clihandshake.MaxWrongCodes; i++ {
		_, html = cliLoginPostCode(t, env, "approve", id, wrong, cookie, "csrf-feedback")
	}
	if !strings.Contains(html, `data-cli-login="locked"`) || !strings.Contains(html, "Run gs login again.") {
		t.Fatalf("after %d wrong codes: not the locked page; body=%s", clihandshake.MaxWrongCodes, html)
	}
	if s := env.status(t, id); s != clihandshake.StatusLocked {
		t.Errorf("status = %v; want locked", s)
	}
	if _, html := cliLoginPost(t, env, "approve", id, cookie, "csrf-feedback"); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("right code after the lock: not the expired page; body=%s", html)
	}
}

// otherUserCode is a well-formed user code that differs from code.
func otherUserCode(code string) string {
	if strings.HasPrefix(code, "B") {
		return "C" + code[1:]
	}
	return "B" + code[1:]
}

// A login begun by a gs too old to print the code, before a gs that
// prints it was published, asks for no code: the page has no code field,
// and Approve with none approves it.
func TestCLILoginOldGSLoginAsksNoCode(t *testing.T) {
	t.Parallel()
	env := newCLILoginEnv(t)
	_, cookie := seedFeedbackUserWithHandle(t, env.opts, "joel", false)
	id := env.beginLogin(t, "127.0.0.1", true)

	_, html := cliLoginGet(t, env, id, cookie)
	doc := htmltest.Parse(t, html)
	if !doc.Has(`[data-cli-login="confirm"]`) {
		t.Fatalf("not the confirm page; body=%s", html)
	}
	if doc.Has(`[data-cli-code]`) {
		t.Errorf("a code-optional login's page has a code field; body=%s", html)
	}
	res, html := cliLoginPostCode(t, env, "approve", id, "", cookie, "csrf-feedback")
	if res.StatusCode != http.StatusOK || !strings.Contains(html, `data-cli-login="approved"`) {
		t.Fatalf("approve with no code: status %d, not approved; body=%s", res.StatusCode, html)
	}
	if s := env.status(t, id); s != clihandshake.StatusReady {
		t.Errorf("status = %v; want ready", s)
	}
}
