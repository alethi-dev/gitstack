package serverurl

import (
	"strings"
	"testing"
)

func TestCheckPage(t *testing.T) {
	cases := []struct {
		server, url string
		ok          bool
	}{
		{"https://gitstack.sh", "https://gitstack.sh/login/cli?h=1", true},
		{"https://gitstack.sh", "https://GitStack.sh:443/login/cli?h=1", true},
		{"https://forge.example:8443/gs", "https://forge.example:8443/login/cli?h=1", true},
		{"http://127.0.0.1:20001", "http://127.0.0.1:20001/login/cli?h=1", true},
		{"https://127.0.0.1:20001", "http://127.0.0.1:20001/login/cli?h=1", true},
		{"http://forge.lan", "http://forge.lan/login/cli?h=1", true},
		{"http://forge.lan", "https://forge.lan/login/cli?h=1", true},

		{"https://gitstack.sh", "http://gitstack.sh/login/cli?h=1", false},
		{"https://gitstack.sh", "https://evil.example/login/cli?h=1", false},
		{"https://gitstack.sh", "https://gitstack.sh.evil.example/x", false},
		{"https://gitstack.sh", "https://gitstack.sh:8443/x", false},
		{"https://gitstack.sh", "https://user@gitstack.sh/x", false},
		{"https://gitstack.sh", "file:///etc/passwd", false},
		{"https://gitstack.sh", "/Applications/Calculator.app", false},
		{"https://gitstack.sh", "-a Terminal", false},
		{"https://gitstack.sh", "x-help-action://openApp", false},
		{"https://gitstack.sh", "javascript:alert(1)", false},
		{"https://gitstack.sh", "https://gitstack.sh/\x1b[2Jx", false},
		{"https://gitstack.sh", "", false},
	}
	for _, tc := range cases {
		err := CheckPage(tc.server, tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("CheckPage(%q, %q) = %v; want ok=%v", tc.server, tc.url, err, tc.ok)
		}
	}
}

func TestCheckClone(t *testing.T) {
	cases := []struct {
		server, url string
		ok          bool
	}{
		{"https://gitstack.sh", "https://gitstack.sh/acme/web.git", true},
		{"https://gitstack.sh", "ssh://git@gitstack.sh/acme/web.git", true},
		{"https://gitstack.sh", "git@gitstack.sh:acme/web.git", true},
		{"http://127.0.0.1:20001", "http://127.0.0.1:20001/dev/demo.git", true},
		{"https://127.0.0.1:20001", "http://127.0.0.1:20001/dev/demo.git", true},

		{"https://gitstack.sh", "--upload-pack=touch /tmp/x", false},
		{"https://gitstack.sh", "-uhttps://gitstack.sh/x", false},
		{"https://gitstack.sh", "ext::sh -c touch% /tmp/x", false},
		{"https://gitstack.sh", "file:///etc", false},
		{"https://gitstack.sh", "/srv/repo.git", false},
		{"https://gitstack.sh", "git://gitstack.sh/acme/web.git", false},
		{"https://gitstack.sh", "https://evil.example/acme/web.git", false},
		{"https://gitstack.sh", "https://token@gitstack.sh/acme/web.git", false},
		{"https://gitstack.sh", "http://gitstack.sh/acme/web.git", false},
		{"https://gitstack.sh", "ssh://evil.example/acme/web.git", false},
		{"https://gitstack.sh", "git@-oProxyCommand=x:acme/web.git", false},
		{"https://gitstack.sh", "evil.example:acme/web.git", false},
		{"https://gitstack.sh", "https://gitstack.sh/a\nb", false},
		{"https://gitstack.sh", "", false},
	}
	for _, tc := range cases {
		err := CheckClone(tc.server, tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("CheckClone(%q, %q) = %v; want ok=%v", tc.server, tc.url, err, tc.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "the server sent the clone URL") {
			t.Errorf("CheckClone(%q) error does not name the server: %v", tc.url, err)
		}
	}
}
