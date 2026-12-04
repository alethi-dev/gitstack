package repo

import "testing"

func TestMovedPath(t *testing.T) {
	for _, tc := range []struct {
		path, prefix, want string
		ok                 bool
	}{
		{"/acme/web", "/", "/acme/web-archive", true},
		{"/acme/web/reviews/R1", "/", "/acme/web-archive/reviews/R1", true},
		{"/acme/web.git/info/refs", "/", "/acme/web-archive.git/info/refs", true},
		{"/api/v1/repos/acme/web/reviews", "/api/v1/repos/", "/api/v1/repos/acme/web-archive/reviews", true},
		{"/acme/website", "/", "", false},
		{"/acme/we", "/", "", false},
		{"/other/web", "/", "", false},
		{"/api/v1/repos/acme/web", "/", "", false},
	} {
		got, ok := MovedPath(tc.path, tc.prefix, "acme", "web", "web-archive")
		if got != tc.want || ok != tc.ok {
			t.Errorf("MovedPath(%q, %q) = %q, %v; want %q, %v", tc.path, tc.prefix, got, ok, tc.want, tc.ok)
		}
	}
}
