package login

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
)

// loadForTest is a thin wrapper that mirrors clientconfig.Load so the
// tests don't drag the import into every test file.
func loadForTest() (struct{ Server, Token string }, error) {
	cfg, err := clientconfig.Load()
	if err != nil {
		return struct{ Server, Token string }{}, err
	}
	return struct{ Server, Token string }{Server: cfg.Server, Token: cfg.Token}, nil
}

func TestBrowserHandshakePersistsTokenOnHappyPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	var beginCalls, claimCalls int32
	var openedURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			atomic.AddInt32(&beginCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"handshake_id": "hs-1",
				"browser_url":  "http://" + r.Host + "/login/cli?h=hs-1",
			})
		case "/api/v1/auth/cli/claim":
			n := atomic.AddInt32(&claimCalls, 1)
			if n < 2 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooEarly)
				_, _ = w.Write([]byte(`{"error":{"code":"handshake_pending"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "plaintext-tok",
				"user":  map[string]string{"ulid": "u1", "handle": "joel", "display_name": "Joel"},
			})
		case "/api/v1/health":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	err := BrowserHandshake(srv.URL, "joel-mbp",
		WithBrowserOpen(func(u string) error { openedURL = u; return nil }),
		WithPollInterval(5*time.Millisecond),
		WithPollDeadline(2*time.Second),
		WithSkipGitConfig(),
	)
	if err != nil {
		t.Fatalf("BrowserHandshake: %v", err)
	}
	if atomic.LoadInt32(&beginCalls) != 1 {
		t.Errorf("begin calls = %d; want 1", beginCalls)
	}
	if openedURL != srv.URL+"/login/cli?h=hs-1" {
		t.Errorf("openedURL = %q; want the server-provided browser_url", openedURL)
	}
	// Token + server URL were persisted via clientconfig.Save.
	cfg, err := loadForTest()
	if err != nil {
		t.Fatalf("read client config: %v", err)
	}
	if cfg.Token != "plaintext-tok" {
		t.Errorf("token = %q; want plaintext-tok", cfg.Token)
	}
}

func TestBrowserHandshakeReturnsErrorOnProofMismatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"handshake_id": "hs-bad", "browser_url": "http://x",
			})
		case "/api/v1/auth/cli/claim":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"handshake_proof_mismatch"}}`))
		}
	}))
	defer srv.Close()

	err := BrowserHandshake(srv.URL, "x",
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond),
		WithPollDeadline(2*time.Second),
		WithSkipGitConfig(),
	)
	if err == nil {
		t.Errorf("nil error; want failure on 401 from /claim")
	}
}

func TestPersistAtPreservesUpdateSection(t *testing.T) {
	home := t.TempDir()
	gsDir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(gsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed a config that already carries an [update] preference.
	seed := &clientconfig.Config{
		Server: "http://old",
		Token:  "old",
		Update: &clientconfig.UpdateConfig{Nudge: "never"},
	}
	if err := clientconfig.SaveAt(gsDir, seed); err != nil {
		t.Fatal(err)
	}
	// Re-login with new creds.
	if err := PersistAt(home, "http://new", "newtok", true); err != nil {
		t.Fatal(err)
	}
	got, err := clientconfig.LoadFrom(gsDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Update == nil || got.Update.Nudge != "never" {
		t.Errorf("update section not preserved: %+v", got.Update)
	}
	if got.Server != "http://new" || got.Token != "newtok" {
		t.Errorf("creds not updated: %+v", got)
	}
}

func TestBrowserHandshakeTimesOutAfterDeadline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"handshake_id": "hs-slow", "browser_url": "http://x",
			})
		case "/api/v1/auth/cli/claim":
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooEarly)
		}
	}))
	defer srv.Close()

	err := BrowserHandshake(srv.URL, "x",
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond),
		WithPollDeadline(50*time.Millisecond),
		WithSkipGitConfig(),
	)
	if err == nil {
		t.Errorf("nil error; want deadline failure")
	}
}

// A login denied on the server's confirm page answers the claim with 410:
// gs stops polling and says the login was denied.
func TestHandshakeReportsALoginDeniedInTheBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"handshake_id": "hs-denied", "browser_url": "http://x",
			})
		case "/api/v1/auth/cli/claim":
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"error":{"code":"handshake_cancelled","message":"the login was denied in the browser"}}`))
		}
	}))
	defer srv.Close()

	_, _, _, err := Handshake(srv.URL, "x",
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond),
		WithPollDeadline(2*time.Second),
	)
	if err == nil || err.Error() != "login denied in the browser; run login again to retry" {
		t.Errorf("err = %v; want the denied message", err)
	}
}

// A browser_url gs will not open is printed, escaped, and the login still
// polls: the user can check it and open it by hand.
func TestHandshakeDoesNotOpenAForeignURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"handshake_id": "hs-1", "browser_url": "file:///Applications/Calculator.app\x1b]0;x\x07",
			})
		case "/api/v1/auth/cli/claim":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "tok", "user": map[string]string{"handle": "joel"},
			})
		}
	}))
	defer srv.Close()
	opened := false
	stdout := captureStdout(t, func() {
		if _, _, _, err := Handshake(srv.URL, "dev",
			WithBrowserOpen(func(string) error { opened = true; return nil }),
			WithPollInterval(5*time.Millisecond),
			WithPollDeadline(2*time.Second),
		); err != nil {
			t.Fatalf("Handshake: %v", err)
		}
	})
	if opened {
		t.Error("gs opened a URL that is not a page of the server")
	}
	if strings.ContainsAny(stdout, "\x1b\x07") {
		t.Errorf("stdout carries raw control characters: %q", stdout)
	}
	if !strings.Contains(stdout, "gs did not open it") {
		t.Errorf("stdout = %q; want the refusal", stdout)
	}
}

// captureStdout runs f with os.Stdout sent to a pipe and returns what f
// printed.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = orig }()
	f()
	w.Close()
	os.Stdout = orig
	return <-done
}

// codeServer is a login server whose begin answers userCode ("" sends
// none, as a server from before user codes does) and whose claim answers
// claim.
func codeServer(t *testing.T, userCode string, claim http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/cli/begin":
			body := map[string]string{"handshake_id": "hs-1", "browser_url": "http://" + r.Host + "/login/cli?h=hs-1"}
			if userCode != "" {
				body["user_code"] = userCode
			}
			_ = json.NewEncoder(w).Encode(body)
		case "/api/v1/auth/cli/claim":
			claim(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func claimOK(w http.ResponseWriter, _ *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok", "user": map[string]string{"handle": "joel"}})
}

// gs prints the login's code, the one the browser asks for, before it
// opens the browser.
func TestHandshakePrintsTheUserCode(t *testing.T) {
	srv := codeServer(t, "BCDF-GHJK", claimOK)
	var out strings.Builder
	var printedBeforeOpen bool
	if _, _, _, err := Handshake(srv.URL, "dev",
		WithOutput(&out),
		WithBrowserOpen(func(string) error { printedBeforeOpen = strings.Contains(out.String(), "BCDF-GHJK"); return nil }),
		WithPollInterval(5*time.Millisecond),
		WithPollDeadline(2*time.Second),
	); err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if !strings.Contains(out.String(), "Enter this code in your browser: BCDF-GHJK\n") {
		t.Errorf("output = %q; want the code line", out.String())
	}
	if !printedBeforeOpen {
		t.Error("gs opened the browser before printing the code")
	}
}

// The code is the server's text: gs prints it with control characters
// made harmless.
func TestHandshakeEscapesTheUserCode(t *testing.T) {
	srv := codeServer(t, "BCDF\x1b]0;x\x07-GHJK", claimOK)
	var out strings.Builder
	if _, _, _, err := Handshake(srv.URL, "dev", WithOutput(&out),
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond), WithPollDeadline(2*time.Second),
	); err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if strings.ContainsAny(out.String(), "\x1b\x07") {
		t.Errorf("output carries raw control characters: %q", out.String())
	}
}

// A server from before user codes sends none: gs signs in as it always
// did, with no code line.
func TestHandshakeWithoutAUserCode(t *testing.T) {
	srv := codeServer(t, "", claimOK)
	var out strings.Builder
	if _, tok, _, err := Handshake(srv.URL, "dev", WithOutput(&out),
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond), WithPollDeadline(2*time.Second),
	); err != nil || tok != "tok" {
		t.Fatalf("Handshake = (%q, %v); want the token", tok, err)
	}
	if strings.Contains(out.String(), "code") {
		t.Errorf("output = %q; want no code line", out.String())
	}
}

// A login locked by wrong codes in the browser stops gs with a message
// that says so.
func TestHandshakeReportsALockedLogin(t *testing.T) {
	srv := codeServer(t, "BCDF-GHJK", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"error":{"code":"handshake_locked","message":"too many wrong codes were typed in the browser"}}`))
	})
	_, _, _, err := Handshake(srv.URL, "dev", WithOutput(io.Discard),
		WithBrowserOpen(func(string) error { return nil }),
		WithPollInterval(5*time.Millisecond), WithPollDeadline(2*time.Second),
	)
	if err == nil || err.Error() != "too many wrong codes were typed in the browser; run login again" {
		t.Errorf("err = %v; want the locked message", err)
	}
}

// WithAgent asks the server for an agent's token in the begin request;
// without it the request carries no agent field.
func TestHandshakeAsksForAnAgentToken(t *testing.T) {
	for _, agent := range []bool{true, false} {
		var begin map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/auth/cli/begin":
				_ = json.NewDecoder(r.Body).Decode(&begin)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"handshake_id": "hs-1",
					"browser_url":  "http://" + r.Host + "/login/cli?h=hs-1",
				})
			case "/api/v1/auth/cli/claim":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token": "plaintext-tok",
					"user":  map[string]string{"ulid": "u1", "handle": "joel", "display_name": "Joel"},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		opts := []BrowserOption{
			WithBrowserOpen(func(string) error { return nil }),
			WithPollInterval(5 * time.Millisecond),
			WithPollDeadline(2 * time.Second),
			WithOutput(io.Discard),
		}
		if agent {
			opts = append(opts, WithAgent())
		}
		if _, _, _, err := Handshake(srv.URL, "joel-mbp", opts...); err != nil {
			t.Fatalf("Handshake: %v", err)
		}
		srv.Close()
		got, has := begin["agent"]
		if agent && got != true {
			t.Errorf("WithAgent: begin agent = %v; want true", got)
		}
		if !agent && has {
			t.Errorf("without WithAgent: begin carries agent = %v; want no field", got)
		}
	}
}
