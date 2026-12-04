package httpapi

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// protectionProvider answers BranchProtection with a fixed reading.
type protectionProvider struct {
	githubapp.Provider
	bp  githubapp.BranchProtection
	err error
}

func (p protectionProvider) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	return p.bp, p.err
}

// A link response warns when GitHub's rules on the base branch would refuse
// GitStack's pushes, and links the settings section with the details.
func TestGitHubProtectionWarnings(t *testing.T) {
	t.Parallel()
	link := registry.GitHubLink{Owner: "alice", Repo: "site", InstallationID: 42, MirrorEnabled: true}
	blocked := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "pull_request", Source: `ruleset "Protect main"`, Blocks: true},
		{Kind: "required_signatures", Source: `ruleset "Signed"`, Blocks: true, Bypassed: true},
	}}
	r := httptest.NewRequest("POST", "https://forge.example/api/v1/repos/import/github", nil)
	r.Host = "forge.example"

	srv := &Server{ghAppProvider: protectionProvider{bp: blocked}}
	got := srv.githubProtectionWarnings(r, "alice", "site", link, "main")
	if len(got) != 1 {
		t.Fatalf("warnings = %q; want one", got)
	}
	for _, want := range []string{
		`GitHub will refuse GitStack's pushes to main: ruleset "Protect main" requires a pull request before merging.`,
		"[checks] table of .gitstack/policy.toml",
		"Details: https://forge.example/alice/site/settings#github",
	} {
		if !strings.Contains(got[0], want) {
			t.Errorf("warning missing %q:\n%s", want, got[0])
		}
	}
	if strings.Contains(got[0], "Signed") {
		t.Errorf("a ruleset the app bypasses was listed:\n%s", got[0])
	}

	for name, s := range map[string]*Server{
		"unprotected": {ghAppProvider: protectionProvider{bp: githubapp.BranchProtection{Branch: "main"}}},
		"read failed": {ghAppProvider: protectionProvider{err: errors.New("boom")}},
		"no app":      {},
	} {
		if got := s.githubProtectionWarnings(r, "alice", "site", link, "main"); len(got) != 0 {
			t.Errorf("%s: warnings = %q; want none", name, got)
		}
	}
}
