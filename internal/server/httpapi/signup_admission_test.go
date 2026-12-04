package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// testAuth is the signup posture s reads (cfg.Auth), for a test to set;
// a server built without a config gets an empty one.
func (s *Server) testAuth() *config.AuthConfig {
	if s.cfg == nil {
		s.cfg = &config.Config{}
	}
	return &s.cfg.Auth
}

// TestSignupModeFromServerSettings: with the settings store wired, as
// production always is, the mode is the store's: GITSTACK_SIGNUP_MODE
// when set, else closed. cfg.Auth's mode is not consulted then.
func TestSignupModeFromServerSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, env, want string
	}{
		{name: "nothing set: closed", want: "closed"},
		{name: "env allowlist", env: "allowlist", want: "allowlist"},
		{name: "env open", env: "open", want: "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := func(name string) (string, bool) {
				if name == "GITSTACK_SIGNUP_MODE" && tc.env != "" {
					return tc.env, true
				}
				return "", false
			}
			st, err := settings.Open(t.Context(), dbtest.Open(t), "srv-token", settings.Options{Env: env})
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{cfg: &config.Config{Auth: config.AuthConfig{SignupMode: "open"}}}
			s.WithServerSettings(st)
			if got := s.signupMode(); got != tc.want {
				t.Fatalf("signupMode = %q; want %q", got, tc.want)
			}
			if tc.want == "closed" {
				if err := s.signupGate(t.Context()).Decide(signup.Request{Method: signup.MethodGitHub, GitHubLogin: "newbie"}); !errors.Is(err, signup.ErrSignupClosed) {
					t.Fatalf("gate.Decide = %v; want ErrSignupClosed", err)
				}
			}
		})
	}
}

// TestSignupGateAllowlistFromAuthConfig: in allowlist mode the gate
// admits only the GitHub logins in cfg.Auth.Allowlist, case-insensitively.
func TestSignupGateAllowlistFromAuthConfig(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: &config.Config{Auth: config.AuthConfig{SignupMode: "allowlist", Allowlist: []string{"Listed"}}}}
	g := s.signupGate(t.Context())
	for login, want := range map[string]error{
		"listed": nil,
		"LISTED": nil,
		"other":  signup.ErrNotAllowed,
		"":       signup.ErrNotAllowed,
	} {
		if err := g.Decide(signup.Request{Method: signup.MethodGitHub, GitHubLogin: login}); !errors.Is(err, want) {
			t.Errorf("Decide(%q) = %v; want %v", login, err, want)
		}
	}
}

// TestSignupCapReachedAndSignupsOpen pins the httpapi glue around the
// user cap (#249): the n >= limit threshold in signupCapReached, its
// fail-open edges (no cap, unwired cache, erroring fetch), and the
// signupsOpen branches the admin overview reports.
func TestSignupCapReachedAndSignupsOpen(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// server construction
		userCap    int
		signupMode string
		ghClient   githuboauth.Client
		nilCache   bool
		fetch      *fakeCountFetch
		// which method to drive and what it must report
		checkOpen bool // false: signupCapReached, true: signupsOpen
		want      bool
		// wantFetchCalls, when >= 0, asserts the fetch call count after
		// the check.
		wantFetchCalls int
	}{
		{
			name:           "no cap set: not reached and fetch never called",
			userCap:        0,
			fetch:          &fakeCountFetch{counts: []int64{99}},
			want:           false,
			wantFetchCalls: 0,
		},
		{
			name:           "count one under the cap: not reached",
			userCap:        5,
			fetch:          &fakeCountFetch{counts: []int64{4}},
			want:           false,
			wantFetchCalls: 1,
		},
		{
			name:           "count exactly at the cap: reached",
			userCap:        5,
			fetch:          &fakeCountFetch{counts: []int64{5}},
			want:           true,
			wantFetchCalls: 1,
		},
		{
			name:           "count over the cap: reached",
			userCap:        5,
			fetch:          &fakeCountFetch{counts: []int64{6}},
			want:           true,
			wantFetchCalls: 1,
		},
		{
			name:           "cache unwired (nil): fails open",
			userCap:        5,
			nilCache:       true,
			want:           false,
			wantFetchCalls: -1,
		},
		{
			name:           "first fetch errors: fails open",
			userCap:        5,
			fetch:          &fakeCountFetch{counts: []int64{0}, errs: []error{errors.New("db down")}},
			want:           false,
			wantFetchCalls: 1,
		},
		{
			name:           "signupsOpen: no gh client: closed",
			userCap:        5,
			signupMode:     "open",
			fetch:          &fakeCountFetch{counts: []int64{0}},
			checkOpen:      true,
			want:           false,
			wantFetchCalls: 0,
		},
		{
			name:           "signupsOpen: gh client set, mode closed: closed",
			userCap:        5,
			signupMode:     "closed",
			ghClient:       &fakeOAuthClient{},
			fetch:          &fakeCountFetch{counts: []int64{0}},
			checkOpen:      true,
			want:           false,
			wantFetchCalls: 0,
		},
		{
			name:           "signupsOpen: mode open, count under cap: open",
			userCap:        5,
			signupMode:     "open",
			ghClient:       &fakeOAuthClient{},
			fetch:          &fakeCountFetch{counts: []int64{4}},
			checkOpen:      true,
			want:           true,
			wantFetchCalls: 1,
		},
		{
			name:           "signupsOpen: mode open, count at cap: closed",
			userCap:        5,
			signupMode:     "open",
			ghClient:       &fakeOAuthClient{},
			fetch:          &fakeCountFetch{counts: []int64{5}},
			checkOpen:      true,
			want:           false,
			wantFetchCalls: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{
				cfg:      &config.Config{Auth: config.AuthConfig{SignupMode: tc.signupMode, SignupUserCap: tc.userCap}},
				ghClient: tc.ghClient,
			}
			if !tc.nilCache {
				s.userCount = newUserCountCache(tc.fetch.fetch, time.Hour, time.Now)
			}

			var got bool
			if tc.checkOpen {
				got = s.signupsOpen(context.Background())
			} else {
				got = s.signupCapReached(context.Background())
			}
			if got != tc.want {
				t.Errorf("got %v; want %v", got, tc.want)
			}
			if tc.wantFetchCalls >= 0 && tc.fetch.calls != tc.wantFetchCalls {
				t.Errorf("fetch calls = %d; want %d", tc.fetch.calls, tc.wantFetchCalls)
			}
		})
	}
}

func TestSignupThrottleFromConfig(t *testing.T) {
	t.Parallel()
	// Nil config (tests, minimal embedders) uses the production default.
	if th := signupThrottleFromConfig(nil); th == nil {
		t.Error("nil config produced a disabled throttle; want default cap")
	}
	// An explicit 0 disables.
	cfg := &config.Config{}
	cfg.Auth.SignupHourlyCap = 0
	if th := signupThrottleFromConfig(cfg); th != nil {
		t.Error("cap 0 produced an enabled throttle; want disabled")
	}
	cfg.Auth.SignupHourlyCap = 5
	if th := signupThrottleFromConfig(cfg); th == nil {
		t.Error("cap 5 produced a disabled throttle")
	}
}
