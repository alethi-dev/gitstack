package users

import "testing"

// A passkey signup has no GitHub at all and is asked to Connect, as is one
// that only installed the App; a connected account (an id, a login) or an
// App authorization makes the ask Reconnect.
func TestGitHubUnconnected(t *testing.T) {
	cases := []struct {
		name string
		u    *User
		want bool
		verb string
	}{
		{"nil", nil, false, "Reconnect"},
		{"passkey signup", &User{Handle: "pk"}, true, "Connect"},
		{"github login", &User{Handle: "gh", GitHubID: 7, GitHubLogin: "octo"}, false, "Reconnect"},
		{"app authorization", &User{Handle: "tok", GitHubAppAccessToken: "sealed"}, false, "Reconnect"},
		{"github id only", &User{Handle: "id", GitHubID: 7}, false, "Reconnect"},
		{"installations only", &User{Handle: "inst", GitHubInstallations: []int64{7}}, true, "Connect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.u.GitHubUnconnected(); got != c.want {
				t.Errorf("GitHubUnconnected = %v; want %v", got, c.want)
			}
			if got := c.u.GitHubConnectVerb(); got != c.verb {
				t.Errorf("GitHubConnectVerb = %q; want %q", got, c.verb)
			}
		})
	}
}
