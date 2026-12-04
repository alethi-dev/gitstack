package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// protectionTestProvider serves the token endpoint plus routes, keyed by
// "METHOD path?query".
func protectionTestProvider(t *testing.T, routes map[string]func(w http.ResponseWriter)) (*gitHubProvider, *atomic.Int32) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"tok","expires_at":"2099-01-01T00:00:00Z"}`))
			return
		}
		calls.Add(1)
		route := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			route += "?" + r.URL.RawQuery
		}
		h, ok := routes[route]
		if !ok {
			t.Errorf("unexpected GitHub API request %s", route)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		h(w)
	}))
	t.Cleanup(ts.Close)
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev", PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p.(*gitHubProvider), &calls
}

func respond(status int, s string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(s))
	}
}

var protectionLink = registry.GitHubLink{Owner: "alice", Repo: "site", InstallationID: 42, RepoID: 7}

func TestBranchProtectionReadsRulesetsAndClassic(t *testing.T) {
	p, calls := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(200, `[
			{"type":"pull_request","ruleset_id":1},
			{"type":"required_status_checks","ruleset_id":1,"parameters":{"required_status_checks":[{"context":"build"},{"context":"lint"}]}},
			{"type":"deletion","ruleset_id":1},
			{"type":"required_signatures","ruleset_id":2}
		]`),
		"GET /repos/alice/site/rulesets/1?includes_parents=true": respond(200, `{"name":"Protect main","current_user_can_bypass":"never"}`),
		"GET /repos/alice/site/rulesets/2?includes_parents=true": respond(200, `{"name":"Signed","current_user_can_bypass":"always"}`),
		"GET /repos/alice/site/branches/main/protection": respond(200, `{
			"required_status_checks":{"contexts":["build"],"checks":[{"context":"build"},{"context":"e2e"}]},
			"required_pull_request_reviews":{"bypass_pull_request_allowances":{"apps":[{"slug":"gitstack-dev"}]}},
			"required_linear_history":{"enabled":true},
			"allow_force_pushes":{"enabled":true}
		}`),
	})
	bp, err := p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		kind, source   string
		blocks, bypass bool
	}
	var got []row
	for _, r := range bp.Rules {
		got = append(got, row{r.Kind, r.Source, r.Blocks, r.Bypassed})
	}
	want := []row{
		{"pull_request", `ruleset "Protect main"`, true, false},
		{"required_status_checks", `ruleset "Protect main"`, true, false},
		// deletion is dropped: it never refuses a land.
		{"required_signatures", `ruleset "Signed"`, true, true},
		{"required_status_checks", "branch protection", true, false},
		// the app is on the pull request bypass list
		{"pull_request", "branch protection", true, true},
		{"required_linear_history", "branch protection", false, false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("rules =\n%v\nwant\n%v", got, want)
	}
	if n := len(bp.Blocking()); n != 3 {
		t.Errorf("blocking = %d; want 3 (both status check rules and the ruleset's pull request)", n)
	}
	if got := bp.RequiredChecks(); !slices.Equal(got, []string{"build", "e2e", "lint"}) {
		t.Errorf("required checks = %v", got)
	}
	if bp.ClassicUnreadable {
		t.Error("classic protection was readable")
	}

	// A second read inside the TTL is served from cache; Peek sees it.
	before := calls.Load()
	if _, err := p.BranchProtection(context.Background(), protectionLink, "main"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Errorf("cached read called GitHub %d more times", calls.Load()-before)
	}
	if peek, ok := p.PeekBranchProtection(protectionLink, "main"); !ok || len(peek.Rules) != len(bp.Rules) {
		t.Errorf("peek = %+v, %v", peek, ok)
	}
}

func TestBranchProtectionUnprotectedAndUnreadable(t *testing.T) {
	p, _ := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(200, `[]`),
		"GET /repos/alice/site/branches/main/protection":         respond(404, `{"message":"Branch not protected"}`),
		"GET /repos/alice/site/rules/branches/dev?per_page=100":  respond(200, `[]`),
		"GET /repos/alice/site/branches/dev/protection":          respond(403, `{"message":"Resource not accessible by integration"}`),
	})
	bp, err := p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil || len(bp.Rules) != 0 || bp.ClassicUnreadable {
		t.Errorf("unprotected main = %+v, %v", bp, err)
	}
	bp, err = p.BranchProtection(context.Background(), protectionLink, "dev")
	if err != nil || len(bp.Rules) != 0 || !bp.ClassicUnreadable {
		t.Errorf("403 on classic protection should read as unreadable, not fail: %+v, %v", bp, err)
	}
	if _, ok := p.PeekBranchProtection(protectionLink, "other"); ok {
		t.Error("peek of an unread branch returned a reading")
	}
}

func TestProtectionRuleSummary(t *testing.T) {
	for _, tc := range []struct {
		rule ProtectionRule
		want string
	}{
		{ProtectionRule{Kind: "required_status_checks", Checks: []string{"build", "lint"}}, "requires status checks to pass (build, lint)"},
		{ProtectionRule{Kind: "pull_request"}, "requires a pull request before merging"},
		{ProtectionRule{Kind: "code_scanning"}, "requires code scanning results on every commit"},
		{ProtectionRule{Kind: "committer_email_pattern"}, "restricts committer emails, which GitStack's commits may not match"},
	} {
		if got := tc.rule.Summary(); got != tc.want {
			t.Errorf("%s: %q; want %q", tc.rule.Kind, got, tc.want)
		}
	}
}

func TestIsProtectedBranchRejection(t *testing.T) {
	for text, want := range map[string]bool{
		"git push mirror: exit status 1: remote: error: GH006: Protected branch update failed for refs/heads/main.": true,
		"remote: error: GH013: Repository rule violations found for refs/heads/main.":                               true,
		"! [remote rejected] main -> main (protected branch hook declined)":                                         true,
		"! [rejected] main -> main (stale info)":                                                                    false,
		"remote: Permission to alice/site.git denied to gitstack[bot].":                                             false,
	} {
		if got := IsProtectedBranchRejection(text); got != want {
			t.Errorf("%q = %v; want %v", text, got, want)
		}
	}
}

func TestProtectionCacheForget(t *testing.T) {
	site := protectionLink
	other := registry.GitHubLink{Owner: "alice", Repo: "other", InstallationID: 42}
	elsewhere := registry.GitHubLink{Owner: "bob", Repo: "site", InstallationID: 43}
	fill := func() *protectionCache {
		c := &protectionCache{}
		for _, key := range []string{
			protectionKey(site, "main"), protectionKey(site, "dev"),
			protectionKey(other, "main"), protectionKey(elsewhere, "main"),
		} {
			c.put(key, protectionEntry{})
		}
		return c
	}
	has := func(c *protectionCache, link registry.GitHubLink, branch string) bool {
		_, ok := c.get(protectionKey(link, branch))
		return ok
	}

	// A repository event drops that repo's branches only, whatever the case
	// GitHub spells its name in.
	c := fill()
	c.forget(42, "Alice", "SITE")
	if has(c, site, "main") || has(c, site, "dev") {
		t.Error("forget left a reading for the changed repo")
	}
	if !has(c, other, "main") || !has(c, elsewhere, "main") {
		t.Error("forget dropped a reading for an unchanged repo")
	}

	// An organization event (no repository) drops the whole installation.
	c = fill()
	c.forget(42, "", "")
	if has(c, site, "main") || has(c, other, "main") {
		t.Error("installation-wide forget left a reading")
	}
	if !has(c, elsewhere, "main") {
		t.Error("installation-wide forget dropped another installation's reading")
	}
}

// GitHub's 403 for rulesets and branch protection on a private repo of a
// free account, which can have neither.
const upgradeToProBody = `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature.","documentation_url":"https://docs.github.com/rest/repos/rules#get-rules-for-a-branch","status":"403"}`

// A private repo on a free plan: the "Upgrade to GitHub Pro" 403 on both
// reads is GitHub declining to share the rules, carried as PlanUnavailable
// rather than an error or a confirmed "no rules".
func TestBranchProtectionFreePlanPrivateRepoHidesRules(t *testing.T) {
	p, _ := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(403, upgradeToProBody),
		"GET /repos/alice/site/branches/main/protection":         respond(403, upgradeToProBody),
	})
	bp, err := p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil {
		t.Fatalf("BranchProtection: %v; want no rules", err)
	}
	if !bp.PlanUnavailable || len(bp.Rules) != 0 || bp.ClassicUnreadable || bp.Warning() != "" {
		t.Fatalf("reading = %+v; want PlanUnavailable with no rules and no warning", bp)
	}
	if _, ok := p.PeekBranchProtection(protectionLink, "main"); !ok {
		t.Fatal("the no-rules reading was not cached as a reading")
	}
}

// A 403 for anything else stays what it was: a failed rulesets read is an
// error, and a classic read the app has no permission for is unreadable.
func TestBranchProtectionOtherForbiddenUnchanged(t *testing.T) {
	const noPerm = `{"message":"Resource not accessible by integration","status":"403"}`
	p, _ := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(403, noPerm),
	})
	if _, err := p.BranchProtection(context.Background(), protectionLink, "main"); err == nil {
		t.Fatal("a rulesets 403 without the plan message read as no rules")
	}
	p, _ = protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(200, `[]`),
		"GET /repos/alice/site/branches/main/protection":         respond(403, noPerm),
	})
	bp, err := p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil || !bp.ClassicUnreadable || bp.PlanUnavailable {
		t.Fatalf("classic 403 without the plan message: %+v, %v; want unreadable", bp, err)
	}
}

// Only one read refusing on plan grounds still marks the reading; a repo
// whose reads both answer normally is not marked.
func TestBranchProtectionPlanUnavailableFromEitherRead(t *testing.T) {
	p, _ := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(200, `[]`),
		"GET /repos/alice/site/branches/main/protection":         respond(403, upgradeToProBody),
	})
	bp, err := p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil || !bp.PlanUnavailable {
		t.Fatalf("classic plan 403: %+v, %v; want PlanUnavailable", bp, err)
	}
	p, _ = protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/alice/site/rules/branches/main?per_page=100": respond(200, `[]`),
		"GET /repos/alice/site/branches/main/protection":         respond(404, `{"message":"Branch not protected"}`),
	})
	bp, err = p.BranchProtection(context.Background(), protectionLink, "main")
	if err != nil || bp.PlanUnavailable || len(bp.Rules) != 0 {
		t.Fatalf("confirmed no rules: %+v, %v", bp, err)
	}
}
