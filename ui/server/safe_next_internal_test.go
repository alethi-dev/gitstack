package server

import "testing"

// TestSafeNextRefusesBackslashPaths pins the login flow's ?next to the
// shared rule: a path a browser would read as another host falls back
// to /dashboard, a plain same-origin path passes through.
func TestSafeNextRefusesBackslashPaths(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`/\evil.com`:        "/dashboard",
		`/\/evil.com`:       "/dashboard",
		`\\evil.com`:        "/dashboard",
		"/\t/evil.com":      "/dashboard",
		"/%5Cevil.com":      "/%5Cevil.com",
		"/ok/path?x=1#frag": "/ok/path?x=1#frag",
		"/":                 "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}
