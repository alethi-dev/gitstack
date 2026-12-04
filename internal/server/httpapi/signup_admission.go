package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
)

// defaultSignupHourlyCap mirrors the GITSTACK_SIGNUP_HOURLY_CAP envconfig
// default, applied when the server is constructed without a runtime
// config (tests, minimal embedders) so the fail-safe posture matches
// production.
const defaultSignupHourlyCap = 60

// signupThrottleFromConfig resolves the operator's account-creation cap
// (#201). A nil cfg (tests) uses the same default as the env knob; an
// explicit 0 disables.
func signupThrottleFromConfig(cfg *config.Config) *signup.Throttle {
	hourly := defaultSignupHourlyCap
	if cfg != nil {
		hourly = cfg.Auth.SignupHourlyCap
	}
	return signup.NewThrottle(time.Now, hourly)
}

// signupAdmission is everything that decides whether a new account may be
// created on this request: the gate, invites when the service is wired, and
// the account-creation throttle.
func (s *Server) signupAdmission(ctx context.Context) signup.Admission {
	a := signup.Admission{
		Gate: s.signupGate(ctx),
		// Safe to pass when nil (disabled): the nil receiver admits
		// everything.
		Throttle: s.signupThrottle,
	}
	if s.invites != nil {
		a.Invites = inviteRedeemer{svc: s.invites}
	}
	return a
}

// signupGate builds the per-request signup gate: the operator's mode
// (signupMode) and allowlist (cfg.Auth), plus whether the user cap is
// currently reached (#249).
func (s *Server) signupGate(ctx context.Context) signup.Gate {
	g := signup.Gate{
		Mode: s.signupMode(),
		Full: s.signupCapReached(ctx),
	}
	if s.cfg != nil {
		g.Allowlist = s.cfg.Auth.Allowlist
	}
	return g
}

// signupCapReached reports whether the configured user cap
// (GITSTACK_SIGNUP_USER_CAP) is reached, from the cached user count. False
// when no cap is set or the count cache is unwired; see signup.Cap.
func (s *Server) signupCapReached(ctx context.Context) bool {
	limit := 0
	if s.cfg != nil {
		limit = s.cfg.Auth.SignupUserCap
	}
	return signup.Cap{Limit: limit, Count: s.userCount.Count}.Reached(ctx)
}

// signupsOpen reports whether an arbitrary new visitor could sign up
// right now: GitHub OAuth is configured, the signup mode admits unknown
// users (open), and the user cap has headroom (#249). The admin overview
// reports it. Allowlist and closed modes report false because a random
// visitor cannot sign up.
func (s *Server) signupsOpen(ctx context.Context) bool {
	if s.oauthClient() == nil {
		return false
	}
	if !(signup.Gate{Mode: s.signupMode()}).OpenMode() {
		return false
	}
	return !s.signupCapReached(ctx)
}
