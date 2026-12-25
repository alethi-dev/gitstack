package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/release"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Begin answers with the confirm page's URL on the host the CLI called,
// and records the caller's address for that page to show.
func TestCLIHandshakeBeginReturnsHandshakeIDAndBrowserURL(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	body := `{"code_challenge":"` + sha256Hex("v") + `","device_name":"joel-mbp"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
	req.Host = "gitstack.dev"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	var out struct {
		HandshakeID string `json:"handshake_id"`
		BrowserURL  string `json:"browser_url"`
	}
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.HandshakeID == "" {
		t.Errorf("empty handshake_id")
	}
	wantURL := "http://gitstack.dev/login/cli?h=" + out.HandshakeID
	if out.BrowserURL != wantURL {
		t.Errorf("browser_url = %q; want %q", out.BrowserURL, wantURL)
	}
	p, ok, _ := store.Lookup(context.Background(), out.HandshakeID)
	if !ok {
		t.Fatal("handshake not stored")
	}
	if p.StartIP != "192.0.2.1" || p.StartedAt.IsZero() {
		t.Errorf("StartIP = %q, StartedAt = %v; want the request's address (192.0.2.1) and a start time", p.StartIP, p.StartedAt)
	}
}

// A login denied in the browser ends the CLI's polling: its next claim
// gets 410 handshake_cancelled, which every gs (old ones included) stops
// on, and the claim after that finds nothing.
func TestCLIHandshakeClaimAfterCancelReturns410(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := store.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if err := store.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	claim := func() *httptest.ResponseRecorder {
		body := `{"handshake_id":"` + id + `","code_verifier":"` + verifier + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}
	w := claim()
	if w.Code != http.StatusGone {
		t.Fatalf("status = %d; want 410; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "handshake_cancelled") {
		t.Errorf("body = %s; want handshake_cancelled", w.Body.String())
	}
	if w := claim(); w.Code != http.StatusNotFound {
		t.Errorf("second claim status = %d; want 404", w.Code)
	}
}

func TestCLIHandshakeBeginRejectsEmptyChallenge(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithCLIHandshake(clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t))))

	body := `{"code_challenge":"","device_name":"joel-mbp"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400", w.Code)
	}
}

func TestCLIHandshakeClaimBeforeMarkReadyReturns425(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	id, _, err := store.Begin(context.Background(), sha256Hex("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"handshake_id":"` + id + `","code_verifier":"v"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusTooEarly {
		t.Errorf("status = %d; want 425 Too Early", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After = %q; want 2", got)
	}
}

func TestCLIHandshakeClaimWrongVerifierReturns401AndDeletesRow(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := store.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	_ = store.MarkReady(context.Background(), id, "u", "d", "tok")

	body := `{"handshake_id":"` + id + `","code_verifier":"wrong-verifier"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401", w.Code)
	}

	// Second claim with the right verifier must now 404 — the row was
	// deleted on the proof-mismatch as a brute-force guard.
	body2 := `{"handshake_id":"` + id + `","code_verifier":"` + verifier + `"}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body2))
	w2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w2, req2)
	if w2.Code != http.StatusNotFound {
		t.Errorf("post-mismatch claim status = %d; want 404", w2.Code)
	}
}

func TestCLIHandshakeClaimUnknownIDReturns404(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithCLIHandshake(clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t))))

	body := `{"handshake_id":"never-existed","code_verifier":"v"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d; want 404", w.Code)
	}
}

func TestCLIHandshakeClaimHappyPathReturnsTokenAndUser(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := store.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	_ = store.MarkReady(context.Background(), id, srv.testUserULID, "device-ulid", "plaintext-tok")

	body := `{"handshake_id":"` + id + `","code_verifier":"` + verifier + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	var out struct {
		Token string `json:"token"`
		User  struct {
			ULID   string `json:"ulid"`
			Handle string `json:"handle"`
		} `json:"user"`
	}
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Token != "plaintext-tok" {
		t.Errorf("token = %q; want plaintext-tok", out.Token)
	}
	if out.User.Handle != "joel" {
		t.Errorf("user.handle = %q; want joel", out.User.Handle)
	}
	if out.User.ULID != srv.testUserULID {
		t.Errorf("user.ulid = %q; want %q", out.User.ULID, srv.testUserULID)
	}
}

// TestCLIHandshakeBeginOverloadedReturns503AndRecovers proves the public
// begin endpoint returns an explicit overload response at the store cap
// and serves again once rows expire.
func TestCLIHandshakeBeginOverloadedReturns503AndRecovers(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	clk := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	store := clihandshake.NewStore(func() time.Time { return clk }, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	// Fill the store directly (an HTTP flood would also trip the per-IP
	// rate limit; the cap is what's under test here).
	for i := 0; i < clihandshake.MaxPending; i++ {
		if _, _, err := store.Begin(context.Background(), sha256Hex("v"), "flood", fmt.Sprintf("198.51.%d.%d", i/256, i%256), clihandshake.BeginOptions{}); err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
	}

	body := `{"code_challenge":"` + sha256Hex("v") + `","device_name":"joel-mbp"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "handshake_overloaded") {
		t.Errorf("body = %s; want handshake_overloaded envelope", w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}

	// Recovery: expire everything, sweep, and the endpoint serves again.
	clk = clk.Add(clihandshake.TTL + time.Minute)
	store.Sweep(context.Background())
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
	w2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("post-recovery status = %d; want 200; body=%s", w2.Code, w2.Body.String())
	}
}

// Begin refuses an oversized or malformed challenge or device name with
// invalid_request, so an anonymous caller cannot park a large row.
func TestCLIHandshakeBeginBoundsInputs(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithCLIHandshake(clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t))))
	for name, body := range map[string]string{
		"challenge too long":     `{"code_challenge":"` + strings.Repeat("a", 4096) + `","device_name":"joel-mbp"}`,
		"challenge not RFC 7636": `{"code_challenge":"` + strings.Repeat("%", 64) + `","device_name":"joel-mbp"}`,
		"device name too long":   `{"code_challenge":"` + sha256Hex("v") + `","device_name":"` + strings.Repeat("d", 4096) + `"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_request") {
			t.Errorf("%s: %d %s; want 400 invalid_request", name, w.Code, w.Body.String())
		}
	}
}

// cliBegin posts a begin as gs version clientVersion ("" sends no version
// header, as a non-gs client does).
func cliBegin(t *testing.T, srv *testServer, clientVersion string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"code_challenge":"` + sha256Hex("v") + `","device_name":"joel-mbp"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if clientVersion != "" {
		req.Header.Set(protocol.HeaderClient, clientVersion)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

// Begin hands gs the login's user code to print; it is the code the
// confirm page takes.
func TestCLIHandshakeBeginReturnsTheUserCode(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	w := cliBegin(t, srv, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	var out struct {
		HandshakeID string `json:"handshake_id"`
		UserCode    string `json:"user_code"`
	}
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.UserCode == "" {
		t.Fatal("begin answered no user_code")
	}
	if err := store.CheckCode(context.Background(), out.HandshakeID, out.UserCode); err != nil {
		t.Errorf("CheckCode(user_code %q) = %v; want the login's own code", out.UserCode, err)
	}
}

// A gs too old to print the code could never finish a login, so begin
// refuses it with the 426 every gs turns into "upgrade gs", naming the
// first gs that prints codes. Newer gs, dev builds and non-gs clients
// begin as before.
func TestCLIHandshakeBeginAsksAnOldGSToUpgrade(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithRelease(release.NewStatic("0.18.1"))
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	w := cliBegin(t, srv, "0.18.0")
	if w.Code != http.StatusUpgradeRequired {
		t.Fatalf("gs 0.18.0: status = %d; want 426; body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get(protocol.HeaderMinClient); got != loginCodeMinClient {
		t.Errorf("%s = %q; want %q", protocol.HeaderMinClient, got, loginCodeMinClient)
	}
	if n, _ := store.Len(context.Background()); n != 0 {
		t.Errorf("refused begin stored %d handshakes; want 0", n)
	}
	for _, v := range []string{loginCodeMinClient, "0.19.0", "dev", ""} {
		if w := cliBegin(t, srv, v); w.Code != http.StatusOK {
			t.Errorf("gs %q: status = %d; want 200; body=%s", v, w.Code, w.Body.String())
		}
	}
}

// Until the server's release check sees a gs that prints the code, an
// older gs begins a login as before, marked code-optional. Every other
// begin (a gs that prints codes, a dev build, a non-gs client) still
// needs the code.
func TestCLIHandshakeBeginLetsAnOldGSInBeforeTheRelease(t *testing.T) {
	t.Parallel()
	for name, checker := range map[string]*release.Checker{
		"no release check":     nil,
		"0.18.0 is the latest": release.NewStatic("0.18.0"),
	} {
		srv := newTestServerWithSeed(t)
		if checker != nil {
			srv.WithRelease(checker)
		}
		store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
		srv.WithCLIHandshake(store)

		for _, tc := range []struct {
			version      string
			codeOptional bool
		}{
			{"0.18.0", true},
			{"dev", false},
			{"", false},
			{"0.18.1", false},
		} {
			w := cliBegin(t, srv, tc.version)
			if w.Code != http.StatusOK {
				t.Errorf("%s: gs %q: status = %d; want 200; body=%s", name, tc.version, w.Code, w.Body.String())
				continue
			}
			var out struct {
				HandshakeID string `json:"handshake_id"`
			}
			if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
			p, ok, err := store.Lookup(context.Background(), out.HandshakeID)
			if err != nil || !ok {
				t.Fatalf("%s: gs %q: Lookup = (%v, %v); want the login", name, tc.version, ok, err)
			}
			if p.CodeOptional != tc.codeOptional {
				t.Errorf("%s: gs %q: CodeOptional = %v; want %v", name, tc.version, p.CodeOptional, tc.codeOptional)
			}
		}
	}
}

// The gate holds only once the release check knows a gs that prints the
// code; an unknown or unparseable latest release never enforces it.
func TestLoginCodeEnforced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		latest string
		want   bool
	}{
		{"", false},
		{"0.18.0", false},
		{"0.18.1", true},
		{"0.19.0", true},
		{"garbage", false},
	} {
		if got := loginCodeEnforced(tc.latest); got != tc.want {
			t.Errorf("loginCodeEnforced(%q) = %v; want %v", tc.latest, got, tc.want)
		}
	}
}

// A login locked by too many wrong codes ends gs's polling with 410
// handshake_locked, once.
func TestCLIHandshakeClaimAfterLockReturns410(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := store.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	for i := 0; i < clihandshake.MaxWrongCodes; i++ {
		_ = store.CheckCode(context.Background(), id, "wrong")
	}
	body := `{"handshake_id":"` + id + `","code_verifier":"` + verifier + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "handshake_locked") {
		t.Errorf("claim after lock = %d %s; want 410 handshake_locked", w.Code, w.Body.String())
	}
}

// Begin records whether gs asked for an agent's token (gs login --agent),
// and a body without the field begins a person's login.
func TestCLIHandshakeBeginRecordsTheAgentFlag(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	store := clihandshake.NewStore(time.Now, devices.NewPostgresStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)

	for _, tc := range []struct {
		extra string
		want  bool
	}{{`,"agent":true`, true}, {``, false}} {
		body := `{"code_challenge":"` + sha256Hex("v") + `","device_name":"joel-mbp"` + tc.extra + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body))
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
		}
		var out struct {
			HandshakeID string `json:"handshake_id"`
		}
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		p, ok, _ := store.Lookup(context.Background(), out.HandshakeID)
		if !ok || p.Agent != tc.want {
			t.Errorf("body %s: Agent = %v (ok %v); want %v", body, p.Agent, ok, tc.want)
		}
	}
}
