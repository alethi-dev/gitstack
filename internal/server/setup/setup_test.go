package setup

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// testEnvToken is a GITSTACK_SETUP_TOKEN long enough to be taken.
const testEnvToken = "secret-token-secret-token-secret-token"

func TestTokenMatchesOnlyItself(t *testing.T) {
	tok, err := NewToken("")
	if err != nil {
		t.Fatal(err)
	}
	if tok.FromEnv || len(tok.Value) < 30 || !tok.Matches(tok.Value) || !tok.Matches("  "+tok.Value+"\n") {
		t.Fatalf("made token %+v does not match itself", tok)
	}
	if tok.Matches("") || tok.Matches(tok.Value+"x") {
		t.Errorf("token matches what it is not")
	}
	const fromEnv = "from-env-from-env-from-env-from-env"
	env, err := NewToken(fromEnv)
	if err != nil || !env.FromEnv || env.Value != "" || !env.Matches(fromEnv) {
		t.Errorf("env token %+v, %v", env, err)
	}
}

// An operator's token shorter than MinTokenLen is refused, so a server is
// never claimable by guessing a short one: it matches nothing, itself
// included, and says why without quoting it. The server still starts; the
// made token is that long.
func TestNewTokenRefusesAShortEnvToken(t *testing.T) {
	for _, short := range []string{"x", "secret-token", strings.Repeat("a", MinTokenLen-1), "  " + strings.Repeat("a", MinTokenLen-1) + "  "} {
		tok, err := NewToken(short)
		if err != nil || tok == nil || tok.Refused == "" || !tok.FromEnv {
			t.Errorf("NewToken(%q) = %+v, %v; want a refused token", short, tok, err)
			continue
		}
		if tok.Matches(short) || tok.Matches(strings.TrimSpace(short)) || tok.Matches("") {
			t.Errorf("the refused token %q matches", short)
		}
		if v := strings.TrimSpace(short); len(v) >= 4 && strings.Contains(tok.Refused, v) {
			t.Errorf("the refusal quotes the token: %v", tok.Refused)
		}
		if !strings.Contains(tok.Refused, "GITSTACK_SETUP_TOKEN") {
			t.Errorf("the refusal does not name the variable: %v", tok.Refused)
		}
	}
	if tok, err := NewToken(strings.Repeat("a", MinTokenLen)); err != nil || tok.Refused != "" || !tok.Matches(strings.Repeat("a", MinTokenLen)) {
		t.Errorf("a token of exactly %d characters: %+v, %v", MinTokenLen, tok, err)
	}
	made, err := NewToken("")
	if err != nil || len(made.Value) < MinTokenLen {
		t.Errorf("made token %q (%v) is shorter than MinTokenLen", made.Value, err)
	}
}

func TestOpenUntilAUserExists(t *testing.T) {
	n, fail := int64(0), false
	s := New(&Token{}, func(context.Context) (int64, error) {
		if fail {
			return 0, errors.New("db down")
		}
		return n, nil
	})
	ctx := context.Background()
	if !s.Open(ctx) {
		t.Fatal("empty server not open")
	}
	fail = true
	if s.Open(ctx) {
		t.Error("open on a count it could not read")
	}
	fail, n = false, 1
	if s.Open(ctx) {
		t.Error("open with a user")
	}
	n = 0
	if s.Open(ctx) {
		t.Error("open again after a user existed")
	}
	var none *Setup
	if none.Open(ctx) || none.Authorized(httptest.NewRequest("GET", "/setup", nil)) {
		t.Error("a nil setup (the hosted service) opens")
	}
}

func TestAuthorizedReadsTheCookie(t *testing.T) {
	tok, _ := NewToken(testEnvToken)
	s := New(tok, nil)
	r := httptest.NewRequest("GET", "/setup", nil)
	if s.Authorized(r) {
		t.Error("authorized without the cookie")
	}
	w := httptest.NewRecorder()
	SetCookie(w, r, testEnvToken)
	r.AddCookie(w.Result().Cookies()[0])
	if !s.Authorized(r) {
		t.Error("not authorized with the cookie")
	}
}

// The setup cookie is Secure exactly when the session cookies are
// (clientip.Secure): X-Forwarded-Proto counts only from a proxy
// GITSTACK_TRUSTED_PROXIES lists, so a client reaching the server
// directly over http cannot claim https.
func TestSetCookieSecureFollowsTheTrustedProxies(t *testing.T) {
	proxies, err := clientip.ParseProxies([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	defer clientip.Use(proxies)()
	for _, tc := range []struct {
		name, peer, proto string
		want              bool
	}{
		{name: "the proxy, over https", peer: "10.0.0.2:4000", proto: "https", want: true},
		{name: "the proxy, over http", peer: "10.0.0.2:4000", proto: "http"},
		{name: "a client claiming https", peer: "203.0.113.9:4000", proto: "https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/setup", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-Proto", tc.proto)
			w := httptest.NewRecorder()
			SetCookie(w, r, "secret-token")
			if got := w.Result().Cookies()[0].Secure; got != tc.want || got != clientip.Secure(r) {
				t.Errorf("Secure = %v; want %v, as clientip.Secure says %v", got, tc.want, clientip.Secure(r))
			}
		})
	}
}
