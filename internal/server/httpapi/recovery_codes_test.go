package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// codesEnv is the recovery env with its server's recovery code store.
type codesEnv struct {
	*recoveryEnv
	codes *recoverycodes.Store
}

func newCodesEnv(t *testing.T) *codesEnv {
	t.Helper()
	e := newRecoveryEnv(t)
	// The codes reference users, so they live beside them.
	codes := recoverycodes.NewStore(e.db)
	e.srv.WithRecoveryCodes(codes)
	return &codesEnv{recoveryEnv: e, codes: codes}
}

// set makes u a set of codes.
func (e *codesEnv) set(t *testing.T, u *users.User) []string {
	t.Helper()
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.codes.Replace(context.Background(), u.ULID, codes); err != nil {
		t.Fatal(err)
	}
	return codes
}

// useCode is the code page's form: POST /auth/recovery-code from addr
// ("" for a fresh one), with the browser's cookies.
func (e *codesEnv) useCode(t *testing.T, addr, handle, code string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/recovery-code", strings.NewReader(url.Values{"handle": {handle}, "code": {code}}.Encode()))
	if addr == "" {
		addr = nextClientAddr()
	}
	req.RemoteAddr = addr
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// refusal is where a refused code sends the browser.
func refusal(code, handle string) string {
	return recoveryCodePagePath + "?" + url.Values{"err": {code}, "handle": {handle}}.Encode()
}

// failures are the auth.recovery_code_failed rows' reasons, oldest first.
func (e *codesEnv) failures(t *testing.T) []string {
	t.Helper()
	rows, err := adminstate.ListAudit(context.Background(), db.New(e.audits), adminstate.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Action == "auth.recovery_code_failed" {
			out = append(out, rows[i].TargetID+":"+rows[i].Args)
		}
	}
	return out
}

// A code, typed loosely, opens a recovery session as a link does: it
// reaches only the recovery page, and adding a passkey completes the
// recovery, signing out other browsers and devices. The code works once.
func TestRecoveryCodeOpensRecoverySession(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	e.addDevice(t, e.ana, "laptop")
	codes := e.set(t, e.ana)
	e.signIn(e.ana.ULID, "ana-other", time.Now())

	// A browser holding another account's session may use a code too: the
	// form is anonymous, so no CSRF header is asked of it.
	typed := " " + strings.ToLower(strings.ReplaceAll(codes[2], "-", " ")) + " "
	w := e.useCode(t, "", " ANA ", typed, &http.Cookie{Name: sessions.CookieName, Value: "ben-sid"})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != recoverPath {
		t.Fatalf("use: %d to %q; want 303 to %s", w.Code, w.Header().Get("Location"), recoverPath)
	}
	sid := sessionCookie(w)
	sess, ok := e.srv.sessions.Get(context.Background(), sid)
	if !ok || sess.UserULID != e.ana.ULID || sess.Restricted != sessions.RestrictedRecovery {
		t.Fatalf("session = %+v, %v; want ana's recovery session", sess, ok)
	}
	if acts := e.actions(t); !slices.Contains(acts, "auth.recovery_code_used") {
		t.Errorf("audit = %v, want auth.recovery_code_used", acts)
	}
	if st, _ := e.codes.Status(context.Background(), e.ana.ULID); st.Left != 9 {
		t.Errorf("left = %d, want 9", st.Left)
	}

	// Restricted: pages go to the recovery page, the API refuses, and the
	// code page itself is no way out.
	for _, path := range []string{"/dashboard", "/settings", "/settings/recovery-codes", recoveryCodePagePath} {
		if w := e.get(t, path, sid, nil); w.Code != http.StatusFound || w.Header().Get("Location") != recoverPath {
			t.Errorf("GET %s: %d to %q; want 302 to %s", path, w.Code, w.Header().Get("Location"), recoverPath)
		}
	}
	if w := e.get(t, "/api/v1/me", sid, nil); w.Code != http.StatusForbidden || pkErrCode(t, w) != codeRecoveryIncomplete {
		t.Errorf("API: %d %s", w.Code, w.Body.String())
	}
	// Nor can it approve a gs login: the confirm page and its Approve go
	// to the recovery page too.
	if w := e.get(t, "/login/cli?h=abc", sid, nil); w.Code != http.StatusFound || w.Header().Get("Location") != recoverPath {
		t.Errorf("gs login confirm: %d to %q", w.Code, w.Header().Get("Location"))
	}
	approve := e.do(t, call{path: "/login/cli/approve", body: map[string]string{}, sid: sid, header: map[string]string{"HX-Request": "true"}})
	if approve.Code != http.StatusNoContent || approve.Header().Get("HX-Redirect") != recoverPath {
		t.Errorf("gs login approve: %d, HX-Redirect %q", approve.Code, approve.Header().Get("HX-Redirect"))
	}

	// Spent: the same code again signs in no one.
	again := e.useCode(t, "", "ana", codes[2])
	if again.Header().Get("Location") != refusal(codeRecoveryCodeInvalid, "ana") || sessionCookie(again) != "" {
		t.Fatalf("second use: %d to %q", again.Code, again.Header().Get("Location"))
	}

	// Adding a passkey completes it, as after a link.
	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: sid, header: e.csrf(sid)})
	if begin.Code != http.StatusOK {
		t.Fatalf("register begin: %d %s", begin.Code, begin.Body.String())
	}
	_, resp := newAuthenticator().create(t, begin)
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: sid, key: ceremonyKey(t, begin),
		body: map[string]any{"name": "New", "credential": resp}, header: e.csrf(sid)})
	if fin.Code != http.StatusOK {
		t.Fatalf("register finish: %d %s", fin.Code, fin.Body.String())
	}
	next := sessionCookie(fin)
	if s, ok := e.srv.sessions.Get(context.Background(), next); !ok || next == sid || s.Restricted != "" {
		t.Fatalf("session after completion = %q %+v; want a new ordinary one", next, s)
	}
	for _, old := range []string{sid, "ana-other"} {
		if _, ok := e.srv.sessions.Get(context.Background(), old); ok {
			t.Errorf("session %s survived the recovery", old)
		}
	}
	if left := e.srv.devices.ByUser(context.Background(), e.ana.ULID); len(left) != 0 {
		t.Errorf("devices = %v, want none", left)
	}
	if !slices.Contains(e.actions(t), "auth.recovery_complete") {
		t.Errorf("audit = %v, want auth.recovery_complete", e.actions(t))
	}
}

// An unknown handle and a wrong code get the same answer, and both are
// audited; a malformed code is a wrong one.
func TestRecoveryCodeGenericRefusal(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	e.set(t, e.ana)
	for _, c := range []struct{ handle, code string }{
		{"nobody", "ABCD-EFGH-JKMN-PQRS"},
		{"ana", "ABCD-EFGH-JKMN-PQRS"},
		{"ana", "not a code"},
		{"ben", "ABCD-EFGH-JKMN-PQRS"}, // ben has no set
	} {
		w := e.useCode(t, "", c.handle, c.code)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != refusal(codeRecoveryCodeInvalid, c.handle) || sessionCookie(w) != "" {
			t.Errorf("%s / %q: %d to %q; want the generic refusal", c.handle, c.code, w.Code, w.Header().Get("Location"))
		}
	}
	got := e.failures(t)
	if len(got) != 4 || !strings.HasPrefix(got[0], ":") || !strings.Contains(got[0], "unknown_handle") ||
		!strings.HasPrefix(got[1], e.ana.ULID+":") || !strings.Contains(got[1], "wrong_code") {
		t.Errorf("failures = %v; want one row per attempt, unknown_handle then wrong_code", got)
	}
}

// Attempts are limited per handle from one address, and per address
// across handles. A limited attempt spends nothing, even with a good code,
// and another address's attempts never lock the owner out.
func TestRecoveryCodeRateLimit(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	codes := e.set(t, e.ana)
	const attacker = "203.0.113.7:4242"
	for i := range recoveryCodeHandleBurst {
		if w := e.useCode(t, attacker, "ana", "WRNG-WRNG-WRNG-WRNG"); w.Header().Get("Location") != refusal(codeRecoveryCodeInvalid, "ana") {
			t.Fatalf("attempt %d: to %q", i, w.Header().Get("Location"))
		}
	}
	w := e.useCode(t, attacker, "ana", codes[0])
	if w.Header().Get("Location") != refusal("rate_limited", "ana") || sessionCookie(w) != "" {
		t.Fatalf("over the handle limit: to %q; want rate_limited", w.Header().Get("Location"))
	}
	if ok, _ := e.codes.Valid(context.Background(), e.ana.ULID, codes[0]); !ok {
		t.Fatal("a limited attempt spent the code")
	}
	// The owner, from another address, still gets in.
	if w := e.useCode(t, "", "ana", codes[0]); w.Header().Get("Location") != recoverPath || sessionCookie(w) == "" {
		t.Fatalf("owner after the attacker's burst: to %q; want the recovery page", w.Header().Get("Location"))
	}

	const addr = "203.0.113.9:4242"
	for i := range recoveryCodeIPBurst {
		h := "probe" + string(rune('a'+i))
		if w := e.useCode(t, addr, h, "WRNG-WRNG-WRNG-WRNG"); w.Header().Get("Location") != refusal(codeRecoveryCodeInvalid, h) {
			t.Fatalf("address attempt %d: to %q", i, w.Header().Get("Location"))
		}
	}
	if w := e.useCode(t, addr, "ben", "WRNG-WRNG-WRNG-WRNG"); w.Header().Get("Location") != refusal("rate_limited", "ben") {
		t.Fatalf("over the address limit: to %q; want rate_limited", w.Header().Get("Location"))
	}
	if e.srv.recoveryCodeIPLimiter.Rejected() != 1 || e.srv.recoveryCodeHandleLimiter.Rejected() != 1 {
		t.Errorf("rejected = %d by address, %d by handle; want 1 each",
			e.srv.recoveryCodeIPLimiter.Rejected(), e.srv.recoveryCodeHandleLimiter.Rejected())
	}
}

// What the handle field held is recorded only when it could be a handle:
// a code typed there, or anything a handle cannot be, is a placeholder in
// the audit row and is not carried back in the page's URL.
func TestRecoveryCodeHandleFieldNotRecorded(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	codes := e.set(t, e.ana)
	for _, typed := range []string{codes[1], strings.ReplaceAll(codes[1], "-", ""), "Not A Handle!", "admin"} {
		w := e.useCode(t, "", typed, codes[2])
		if got := w.Header().Get("Location"); got != recoveryCodePagePath+"?err="+codeRecoveryCodeInvalid {
			t.Errorf("handle %q: to %q; want no handle carried", typed, got)
		}
	}
	for _, row := range e.failures(t) {
		if !strings.Contains(row, notAHandle) {
			t.Errorf("audit row %s; want the placeholder", row)
		}
		for _, c := range codes {
			canon, _ := recoverycodes.Normalize(c)
			if strings.Contains(strings.ToUpper(strings.ReplaceAll(row, "-", "")), canon) {
				t.Fatalf("audit row %s records a code", row)
			}
		}
	}
	// A real handle is recorded as typed.
	e.useCode(t, "", "nobody", codes[2])
	got := e.failures(t)
	if last := got[len(got)-1]; !strings.Contains(last, `"handle":"nobody"`) {
		t.Errorf("last failure = %s; want handle nobody", last)
	}
	if ok, _ := e.codes.Valid(context.Background(), e.ana.ULID, codes[2]); !ok {
		t.Error("a refused attempt spent a code")
	}
}

// The form refuses a cross-site POST before it reads anything.
func TestRecoveryCodeCrossOrigin(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	codes := e.set(t, e.ana)
	req := httptest.NewRequest(http.MethodPost, "/auth/recovery-code", strings.NewReader(url.Values{"handle": {"ana"}, "code": {codes[0]}}.Encode()))
	req.RemoteAddr = nextClientAddr()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || pkErrCode(t, w) != "cross_origin" || sessionCookie(w) != "" {
		t.Fatalf("cross-site POST = %d %s; want 403 cross_origin", w.Code, w.Body.String())
	}
	if ok, _ := e.codes.Valid(context.Background(), e.ana.ULID, codes[0]); !ok {
		t.Error("the refused POST spent the code")
	}
}

// A disabled account is refused. Only a good code learns it is disabled,
// and the code stays unspent.
func TestRecoveryCodeDisabledAccount(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	codes := e.set(t, e.ben)
	yes := true
	if _, err := e.users.SetAccess(context.Background(), e.ben.ULID, users.AccessChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if w := e.useCode(t, "", "ben", "WRNG-WRNG-WRNG-WRNG"); w.Header().Get("Location") != refusal(codeRecoveryCodeInvalid, "ben") {
		t.Errorf("wrong code: to %q; want the generic refusal", w.Header().Get("Location"))
	}
	w := e.useCode(t, "", "ben", codes[0])
	if w.Header().Get("Location") != refusal("account_disabled", "ben") || sessionCookie(w) != "" {
		t.Fatalf("good code: to %q; want account_disabled and no session", w.Header().Get("Location"))
	}
	if ok, _ := e.codes.Valid(context.Background(), e.ben.ULID, codes[0]); !ok {
		t.Error("the refusal spent the code")
	}
}
