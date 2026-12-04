package signup

import (
	"errors"
	"testing"
)

// gh is a GitHub signup by login.
func gh(login string) Request { return Request{Method: MethodGitHub, GitHubLogin: login} }

func TestGateOpenAllowsAll(t *testing.T) {
	g := Gate{Mode: "open"}
	if err := g.Decide(gh("newbie")); err != nil {
		t.Errorf("open + new user: err=%v; want nil", err)
	}
}

func TestGateClosedRejectsNewUsers(t *testing.T) {
	g := Gate{Mode: "closed"}
	if err := g.Decide(gh("newbie")); !errors.Is(err, ErrSignupClosed) {
		t.Errorf("closed + new user: err=%v; want ErrSignupClosed", err)
	}
}

func TestGateAllowlistMatchesCaseInsensitive(t *testing.T) {
	g := Gate{Mode: "allowlist", Allowlist: []string{"alice", "bob"}}
	if err := g.Decide(gh("Alice")); err != nil {
		t.Errorf("allowlist + match (case-fold): err=%v; want nil", err)
	}
	if err := g.Decide(gh("eve")); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("allowlist + miss: err=%v; want ErrNotAllowed", err)
	}
}

func TestGateEmptyModeTreatedAsOpen(t *testing.T) {
	g := Gate{}
	if err := g.Decide(gh("newbie")); err != nil {
		t.Errorf("empty mode + new user: err=%v; want nil (open default)", err)
	}
}

func TestGateFullRefusesModeAdmittedSignups(t *testing.T) {
	// Open mode at the cap: the otherwise-admitted new user is refused
	// with the capacity-specific error.
	g := Gate{Mode: "open", Full: true}
	if err := g.Decide(gh("newbie")); !errors.Is(err, ErrServerFull) {
		t.Errorf("open + full + new user: err=%v; want ErrServerFull", err)
	}
	// The cap bounds total accounts, so an allowlist hit is refused too;
	// the operator's past-the-cap admission path is an invite.
	g = Gate{Mode: "allowlist", Allowlist: []string{"alice"}, Full: true}
	if err := g.Decide(gh("alice")); !errors.Is(err, ErrServerFull) {
		t.Errorf("allowlist hit + full: err=%v; want ErrServerFull", err)
	}
}

func TestGateModeRefusalsWinOverFull(t *testing.T) {
	// A user the mode refuses keeps the mode-specific error even at
	// capacity, so the login message stays accurate.
	g := Gate{Mode: "closed", Full: true}
	if err := g.Decide(gh("newbie")); !errors.Is(err, ErrSignupClosed) {
		t.Errorf("closed + full: err=%v; want ErrSignupClosed", err)
	}
	g = Gate{Mode: "allowlist", Allowlist: []string{"alice"}, Full: true}
	if err := g.Decide(gh("eve")); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("allowlist miss + full: err=%v; want ErrNotAllowed", err)
	}
}

func TestGateNotFullIsUnchangedBehavior(t *testing.T) {
	// Full=false (no cap configured, or headroom left) must be exactly
	// today's behavior in every mode.
	g := Gate{Mode: "open", Full: false}
	if err := g.Decide(gh("newbie")); err != nil {
		t.Errorf("open + not full: err=%v; want nil", err)
	}
	g = Gate{Mode: "allowlist", Allowlist: []string{"alice"}, Full: false}
	if err := g.Decide(gh("alice")); err != nil {
		t.Errorf("allowlist hit + not full: err=%v; want nil", err)
	}
}

func TestGateOpenMode(t *testing.T) {
	for mode, want := range map[string]bool{
		"":          true, // Decide treats "" as open
		"open":      true,
		"closed":    false,
		"allowlist": false,
		"bogus":     false, // Decide fails closed on unknown modes
	} {
		if got := (Gate{Mode: mode}).OpenMode(); got != want {
			t.Errorf("OpenMode(%q) = %v; want %v", mode, got, want)
		}
	}
}

// Open mode admits every method without an invite until the user cap,
// on hosted as on a self-host; past the cap only an invite admits
// (Admission), whatever the method.
func TestGateOpenModeAdmitsEveryMethod(t *testing.T) {
	open := Gate{Mode: "open"}
	if !open.OpenTo() {
		t.Errorf("open.OpenTo() = false; want true")
	}
	for _, m := range []Method{MethodGitHub, MethodPasskey, MethodOIDC} {
		if err := open.Decide(Request{Method: m}); err != nil {
			t.Errorf("open + %s: err=%v; want nil", m, err)
		}
		full := Gate{Mode: "open", Full: true}
		if err := full.Decide(Request{Method: m}); !errors.Is(err, ErrServerFull) {
			t.Errorf("open + full + %s: err=%v; want ErrServerFull", m, err)
		}
	}
}

func TestGateOpenTo(t *testing.T) {
	for _, tc := range []struct {
		g    Gate
		want bool
	}{
		{Gate{Mode: "open"}, true},
		{Gate{}, true},
		{Gate{Mode: "open", Full: true}, false},
		{Gate{Mode: "closed"}, false},
		// An allowlist admits only logins GitHub has vouched for, never
		// an anonymous visitor.
		{Gate{Mode: "allowlist", Allowlist: []string{"alice"}}, false},
	} {
		if got := tc.g.OpenTo(); got != tc.want {
			t.Errorf("%+v OpenTo() = %v; want %v", tc.g, got, tc.want)
		}
	}
}
