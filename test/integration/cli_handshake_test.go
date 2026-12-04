//go:build integration

package integration_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestCLIHandshakeBeginReturnsBrowserURL pins the wire shape across
// the binary boundary: POST /api/v1/auth/cli/begin returns
// {handshake_id, browser_url}, and the browser_url is the confirm page on
// the SAME host the CLI just contacted.
func TestCLIHandshakeBeginReturnsBrowserURL(t *testing.T) {
	body := strings.NewReader(`{"code_challenge":"` + sha256Hex("v") + `","device_name":"ci-mbp"}`)
	req, _ := http.NewRequest(http.MethodPost, serverURL+"/api/v1/auth/cli/begin", body)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; body=%s", res.StatusCode, raw)
	}
	var out struct {
		HandshakeID string `json:"handshake_id"`
		BrowserURL  string `json:"browser_url"`
		UserCode    string `json:"user_code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.HandshakeID == "" {
		t.Errorf("empty handshake_id")
	}
	if !userCodeRE.MatchString(out.UserCode) {
		t.Errorf("user_code = %q; want XXXX-XXXX", out.UserCode)
	}
	if want := serverURL + "/login/cli?h=" + out.HandshakeID; out.BrowserURL != want {
		t.Errorf("browser_url = %q; want %q", out.BrowserURL, want)
	}
}

// gsLogin runs gs's real login handshake (the code `gs login` and gsadmin
// use) against the test server. The browser URL gs would open arrives on
// the returned channel; the outcome arrives on the other once gs stops
// polling. out collects what gs prints.
type gsLoginResult struct {
	token, handle string
	err           error
}

// lockedBuffer is gs's output, written by the login's goroutine and read
// by the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func gsLogin(t *testing.T, device string) (<-chan string, <-chan gsLoginResult, *lockedBuffer) {
	t.Helper()
	urls := make(chan string, 1)
	done := make(chan gsLoginResult, 1)
	out := &lockedBuffer{}
	go func() {
		_, token, handle, err := login.Handshake(serverURL, device,
			login.WithOutput(out),
			login.WithBrowserOpen(func(u string) error { urls <- u; return nil }),
			login.WithPollInterval(25*time.Millisecond),
			login.WithPollDeadline(30*time.Second))
		done <- gsLoginResult{token, handle, err}
	}()
	return urls, done, out
}

// userCodeRE is a user code as the server mints it.
var userCodeRE = regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`)

// printedCodeRE finds the code in what gs printed.
var printedCodeRE = regexp.MustCompile(`Enter this code in your browser: (\S+)\n`)

// printedCode is the code gs printed, which it does before it opens the
// browser: call it after waitURL.
func printedCode(t *testing.T, out *lockedBuffer) string {
	t.Helper()
	m := printedCodeRE.FindStringSubmatch(out.String())
	if len(m) < 2 || !userCodeRE.MatchString(m[1]) {
		t.Fatalf("gs printed no user code; output=%q", out.String())
	}
	return m[1]
}

// wrongCode is a well-formed code that is not code.
func wrongCode(code string) string {
	if strings.HasPrefix(code, "B") {
		return "C" + code[1:]
	}
	return "B" + code[1:]
}

func waitURL(t *testing.T, urls <-chan string) string {
	t.Helper()
	select {
	case u := <-urls:
		return u
	case <-time.After(10 * time.Second):
		t.Fatal("gs never printed a browser URL")
		return ""
	}
}

// assertStillPolling fails if gs finished within d: nothing was approved,
// so the claim must keep answering "pending".
func assertStillPolling(t *testing.T, done <-chan gsLoginResult, d time.Duration) {
	t.Helper()
	select {
	case r := <-done:
		t.Fatalf("gs login finished before any approval: token=%t handle=%q err=%v", r.token != "", r.handle, r.err)
	case <-time.After(d):
	}
}

func waitDone(t *testing.T, done <-chan gsLoginResult) gsLoginResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("gs login still polling")
		return gsLoginResult{}
	}
}

// devSignIn signs the browser in through the dev sign-in the sandbox uses.
func devSignIn(t *testing.T, browser *http.Client, handle string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, serverURL+"/auth/dev/login", strings.NewReader(`{"handle":"`+handle+`"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("dev sign-in status = %d", res.StatusCode)
	}
}

func browserGet(t *testing.T, browser *http.Client, u string) (*http.Response, string) {
	t.Helper()
	res, err := browser.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

var csrfMetaRE = regexp.MustCompile(`<meta name="csrf-token" content="([^"]*)"`)

// browserDecide presses Approve or Deny on the confirm page html, the way
// htmx posts the form: with the page's CSRF token in X-CSRF-Token, and for
// Approve code in the code field.
func browserDecide(t *testing.T, browser *http.Client, html, action, code string) string {
	t.Helper()
	m := csrfMetaRE.FindStringSubmatch(html)
	if len(m) < 2 || m[1] == "" {
		t.Fatalf("confirm page has no CSRF token; body=%s", html)
	}
	h := regexp.MustCompile(`action="/login/cli/` + action + `"><input type="hidden" name="h" value="([^"]+)"`).FindStringSubmatch(html)
	if len(h) < 2 {
		t.Fatalf("confirm page has no %s form; body=%s", action, html)
	}
	form := url.Values{"h": {h[1]}}
	if action == "approve" {
		form.Set("code", code)
	}
	req, _ := http.NewRequest(http.MethodPost, serverURL+"/login/cli/"+action, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", m[1])
	res, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s status = %d; body=%s", action, res.StatusCode, body)
	}
	return string(body)
}

// The real gs login: gs begins, prints its code and polls, the browser
// opens the URL, signs in, lands on the confirm page, and approves with the
// code gs printed; gs then claims a token that works for the signed-in
// account. Signing in alone, or approving with a wrong code, gives gs
// nothing.
func TestGSLoginApprovedOnConfirmPage(t *testing.T) {
	urls, done, out := gsLogin(t, "ci-mbp")
	u := waitURL(t, urls)
	code := printedCode(t, out)
	if !strings.HasPrefix(u, serverURL+"/login/cli?h=") {
		t.Fatalf("browser URL = %q; want the confirm page", u)
	}

	browser := newJarClient(t)
	// Signed out: the link goes to sign-in and carries the way back.
	res, _ := browserGet(t, browser, u)
	if res.Request.URL.Path != "/login" || !strings.Contains(res.Request.URL.RawQuery, url.QueryEscape("/login/cli?h=")) {
		t.Fatalf("signed-out browser landed on %s; want /login with next = the confirm page", res.Request.URL)
	}
	devSignIn(t, browser, "gsloginok")
	assertStillPolling(t, done, 300*time.Millisecond)

	// Back from sign-in, the way the login page continues.
	res, html := browserGet(t, browser, serverURL+"/login/continue?next="+url.QueryEscape(strings.TrimPrefix(u, serverURL)))
	if res.StatusCode != http.StatusOK || !strings.Contains(html, `data-cli-login="confirm"`) {
		t.Fatalf("after sign-in: status %d at %s, not the confirm page; body=%s", res.StatusCode, res.Request.URL, html)
	}
	if res.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("confirm page can be framed: X-Frame-Options=%q CSP=%q", res.Header.Get("X-Frame-Options"), res.Header.Get("Content-Security-Policy"))
	}
	for _, want := range []string{"gsloginok", "ci-mbp", "127.0.0.1"} {
		if !strings.Contains(html, want) {
			t.Errorf("confirm page missing %q", want)
		}
	}
	if strings.Contains(html, "data-cli-other-network") {
		t.Errorf("same-machine login shows the different-network warning")
	}
	if strings.Contains(html, code) {
		t.Errorf("confirm page shows the code gs printed")
	}
	// Viewing the page approves nothing either.
	assertStillPolling(t, done, 300*time.Millisecond)

	// A wrong code approves nothing and asks again.
	if out := browserDecide(t, browser, html, "approve", wrongCode(code)); !strings.Contains(out, "That code does not match.") {
		t.Errorf("wrong code page = %s; want the mismatch note", out)
	}
	assertStillPolling(t, done, 300*time.Millisecond)

	if out := browserDecide(t, browser, html, "approve", code); !strings.Contains(out, "Return to your terminal") {
		t.Errorf("approve page = %s; want Return to your terminal", out)
	}
	r := waitDone(t, done)
	if r.err != nil || r.token == "" || r.handle != "gsloginok" {
		t.Fatalf("gs login = (token %t, %q, %v); want a token for gsloginok", r.token != "", r.handle, r.err)
	}
	req, _ := http.NewRequest(http.MethodGet, serverURL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+r.token)
	me, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	meBody, _ := io.ReadAll(me.Body)
	me.Body.Close()
	if me.StatusCode != http.StatusOK || !strings.Contains(string(meBody), `"gsloginok"`) {
		t.Errorf("/me with the claimed token: status %d body=%s; want gsloginok", me.StatusCode, meBody)
	}

	// The link is spent: opening it again offers nothing to approve.
	if _, html := browserGet(t, browser, u); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("reopened link is not the expired page; body=%s", html)
	}
}

// The phishing path: an attacker's gs login link opened by someone already
// signed in gets the attacker nothing until that person approves, and Deny
// ends the attacker's polling with a refusal. The old-style link
// (/auth/github/start?cli=) lands on the same confirm page.
func TestGSLoginDeniedOnConfirmPage(t *testing.T) {
	urls, done, _ := gsLogin(t, "Joel's MacBook Pro")
	u := waitURL(t, urls)
	id := strings.TrimPrefix(u, serverURL+"/login/cli?h=")

	victim := newJarClient(t)
	devSignIn(t, victim, "gsloginvictim")
	res, html := browserGet(t, victim, serverURL+"/auth/github/start?cli="+url.QueryEscape(id))
	if res.Request.URL.Path != "/login/cli" || !strings.Contains(html, `data-cli-login="confirm"`) {
		t.Fatalf("old-style link landed on %s, not the confirm page; body=%s", res.Request.URL, html)
	}
	if !strings.Contains(html, "Joel&#39;s MacBook Pro") || !strings.Contains(html, "Device calls itself") {
		t.Errorf("confirm page does not show the device's own name as such; body=%s", html)
	}
	assertStillPolling(t, done, 500*time.Millisecond)

	if out := browserDecide(t, victim, html, "deny", ""); !strings.Contains(out, `data-cli-login="denied"`) {
		t.Errorf("deny page = %s; want the denied state", out)
	}
	r := waitDone(t, done)
	if r.err == nil || r.token != "" {
		t.Fatalf("gs login after deny = (token %t, %v); want a refusal", r.token != "", r.err)
	}
	if !strings.Contains(r.err.Error(), "denied in the browser") {
		t.Errorf("gs error = %v; want it to say the login was denied in the browser", r.err)
	}
	// Nothing to approve any more.
	if _, html := browserGet(t, victim, u); !strings.Contains(html, `data-cli-login="gone"`) {
		t.Errorf("denied link is not the expired page; body=%s", html)
	}
}

// Device-code phishing: an attacker starts gs login and sends someone the
// link. That person, signed in, cannot approve without the code the
// attacker's terminal shows; guessing locks the login after a few tries,
// and the attacker's gs stops with no token.
func TestGSLoginPhishedLinkNeedsTheTerminalsCode(t *testing.T) {
	urls, done, out := gsLogin(t, "attacker-laptop")
	u := waitURL(t, urls)
	code := printedCode(t, out)

	victim := newJarClient(t)
	devSignIn(t, victim, "gsloginphished")
	_, html := browserGet(t, victim, serverURL+"/login/continue?next="+url.QueryEscape(strings.TrimPrefix(u, serverURL)))
	if !strings.Contains(html, `data-cli-login="confirm"`) {
		t.Fatalf("not the confirm page; body=%s", html)
	}
	if page := browserDecide(t, victim, html, "approve", ""); !strings.Contains(page, "Enter the code from your terminal.") {
		t.Errorf("approve with no code = %s; want the enter-the-code note", page)
	}
	var page string
	for i := 0; i < 5; i++ {
		page = browserDecide(t, victim, html, "approve", wrongCode(code))
	}
	if !strings.Contains(page, `data-cli-login="locked"`) {
		t.Fatalf("after 5 wrong codes: not the locked page; body=%s", page)
	}
	r := waitDone(t, done)
	if r.err == nil || r.token != "" {
		t.Fatalf("attacker gs = (token %t, %v); want a refusal", r.token != "", r.err)
	}
	if !strings.Contains(r.err.Error(), "too many wrong codes") {
		t.Errorf("gs error = %v; want it to say too many wrong codes", r.err)
	}
}
