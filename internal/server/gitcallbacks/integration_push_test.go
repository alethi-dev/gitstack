package gitcallbacks

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

func TestIntegrationRefRule(t *testing.T) {
	sha := strings.Repeat("a", 40)
	all := integrations.Token{Scopes: []string{"fetch", "tags", "branches"}, Branches: []string{"release/*", "docs"}}
	fetchOnly := integrations.Token{Scopes: []string{"fetch"}}
	stacks := []string{"feature"}
	for _, tc := range []struct {
		name string
		tok  integrations.Token
		u    gitserver.RefUpdate
		ok   bool
	}{
		{"create a tag", all, gitserver.RefUpdate{Ref: "refs/tags/v1", Old: zeroRef, New: sha}, true},
		{"tag without the scope", fetchOnly, gitserver.RefUpdate{Ref: "refs/tags/v1", Old: zeroRef, New: sha}, false},
		{"delete a tag", all, gitserver.RefUpdate{Ref: "refs/tags/v1", Old: sha, New: zeroRef}, false},
		{"move a tag", all, gitserver.RefUpdate{Ref: "refs/tags/v1", Old: sha, New: sha}, false},
		{"push a matching branch", all, gitserver.RefUpdate{Ref: "refs/heads/release/1", Old: zeroRef, New: sha}, true},
		{"move a matching branch", all, gitserver.RefUpdate{Ref: "refs/heads/docs", Old: sha, New: sha}, true},
		{"branch without the scope", fetchOnly, gitserver.RefUpdate{Ref: "refs/heads/release/1", Old: zeroRef, New: sha}, false},
		{"unmatched branch", all, gitserver.RefUpdate{Ref: "refs/heads/release/1/hot", Old: zeroRef, New: sha}, false},
		{"the base branch", integrations.Token{Scopes: []string{"branches"}, Branches: []string{"*"}}, gitserver.RefUpdate{Ref: "refs/heads/main", Old: sha, New: sha}, false},
		{"a stack branch", integrations.Token{Scopes: []string{"branches"}, Branches: []string{"*"}}, gitserver.RefUpdate{Ref: "refs/heads/feature", Old: sha, New: sha}, false},
		{"delete a branch", all, gitserver.RefUpdate{Ref: "refs/heads/release/1", Old: sha, New: zeroRef}, false},
		{"a manifest", all, gitserver.RefUpdate{Ref: "refs/gitstack/branches/release/1/manifest", Old: zeroRef, New: sha}, false},
	} {
		if got := integrationRefRule(tc.tok, "main", stacks, tc.u) == ""; got != tc.ok {
			t.Errorf("%s: allowed = %v, want %v (%q)", tc.name, got, tc.ok, integrationRefRule(tc.tok, "main", stacks, tc.u))
		}
	}
}
