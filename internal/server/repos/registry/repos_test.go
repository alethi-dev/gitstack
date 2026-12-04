package registry

import (
	"errors"
	"testing"
)

func TestValidateNamespace_AllowsRegularHandles(t *testing.T) {
	for _, ns := range []string{"joel", "alice-bob", "user1", "a"} {
		if err := ValidateNamespace(ns); err != nil {
			t.Errorf("ValidateNamespace(%q) = %v, want nil", ns, err)
		}
	}
}

func TestValidateNamespace_RejectsReservedExactMatches(t *testing.T) {
	for _, ns := range []string{"login", "logout", "api", "assets", "static", "health", "admin", "dashboard", "logos", "settings", "buy", "docs", "blog", "changelog", "terms", "privacy", "dmca", "marketing", "go", "_"} {
		err := ValidateNamespace(ns)
		if !errors.Is(err, ErrReservedNamespace) {
			t.Errorf("ValidateNamespace(%q) = %v, want ErrReservedNamespace", ns, err)
		}
	}
}

func TestValidateNamespace_RejectsUnderscorePrefix(t *testing.T) {
	for _, ns := range []string{"_internal", "_admin", "_foo"} {
		err := ValidateNamespace(ns)
		if !errors.Is(err, ErrReservedNamespace) {
			t.Errorf("ValidateNamespace(%q) = %v, want ErrReservedNamespace", ns, err)
		}
	}
}

func TestValidateNamespace_RejectsInvalidShape(t *testing.T) {
	for _, ns := range []string{"", "UPPER", "has space", "-leading-dash"} {
		err := ValidateNamespace(ns)
		if !errors.Is(err, ErrInvalidNS) {
			t.Errorf("ValidateNamespace(%q) = %v, want ErrInvalidNS", ns, err)
		}
	}
}

// The demo seed's namespace and the routes that skip the auth or CSRF
// middleware are no new handle's.
func TestValidateNewHandle(t *testing.T) {
	for _, h := range []string{"demo", "auth", "hooks", "setup", "og", "admin", "_x"} {
		if err := ValidateNewHandle(h); !errors.Is(err, ErrReservedNamespace) {
			t.Errorf("ValidateNewHandle(%q) = %v, want ErrReservedNamespace", h, err)
		}
	}
	for _, h := range []string{"joel", "demos", "authors"} {
		if err := ValidateNewHandle(h); err != nil {
			t.Errorf("ValidateNewHandle(%q) = %v, want nil", h, err)
		}
	}
}

// TestDemoNamespaceNotReserved pins that "demo" is a normal, valid namespace:
// the seeded demo repo (demo/acme-pay) lives there, owned by the seeded "demo"
// user, so the namespace must validate and render like any other handle. It is
// no longer in the reserved set (the reservation was vestigial from the removed
// iframe /demo route).
func TestDemoNamespaceNotReserved(t *testing.T) {
	if err := ValidateNamespace("demo"); err != nil {
		t.Fatalf("ValidateNamespace(demo) = %v; want nil (demo is a normal namespace)", err)
	}
}
