package gitcmd

import "testing"

func TestValidateRemoteAccepts(t *testing.T) {
	cases := []string{
		"https://github.com/owner/repo.git",
		"https://x-access-token:ghs_secrettoken@github.com/owner/repo.git",
		"https://git.example.com:8443/owner/repo.git",
		"/srv/gitstack/repos/owner/repo.git", // configured local provider path
		"/tmp/some/local/repo.git",
	}
	for _, remote := range cases {
		if err := ValidateRemote(remote); err != nil {
			t.Errorf("ValidateRemote(%q) = %v, want nil", remote, err)
		}
	}
}

func TestValidateRemoteRejects(t *testing.T) {
	cases := []struct {
		name   string
		remote string
	}{
		{"empty", ""},
		{"option-shaped", "--upload-pack=payload"},
		{"leading-dash", "-oProxyCommand=payload"},
		{"ext-helper", "ext::sh -c 'touch /tmp/pwned'"},
		{"custom-helper", "myhelper::whatever"},
		{"transport-helper-scheme", "fd::17"},
		{"scp-syntax", "git@github.com:owner/repo.git"},
		{"scp-syntax-no-user", "github.com:owner/repo.git"},
		{"file-url", "file:///etc/passwd"},
		{"http", "http://github.com/owner/repo.git"},
		{"ssh", "ssh://git@github.com/owner/repo.git"},
		{"git-proto", "git://github.com/owner/repo.git"},
		{"ftp", "ftp://example.com/repo.git"},
		{"relative-path", "relative/repo.git"},
		{"bare-word", "justaword"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRemote(tc.remote); err == nil {
				t.Errorf("ValidateRemote(%q) = nil, want rejection", tc.remote)
			}
		})
	}
}
