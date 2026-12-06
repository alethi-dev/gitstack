package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/actionsoidc"
	"github.com/alethi-dev/gitstack/internal/server/actionsoidc/actionsoidctest"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// A GitHub builder's workflow posts with its run's GitHub Actions OIDC
// token, and the checks API takes it only for the one request the run
// answers: the token's repository is the linked one, its commit and
// workflow are the request's and the builder's, and its ref is the
// request's own branch, or for a push of main dispatched on main, the run
// GitStack ties to the request. The builder's own token can't post.
func TestChecksAPITakesActionsTokensForTheirOwnRequest(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	linkGitHub(t, c)
	const aud = "https://gitstack.test"
	iss := actionsoidctest.New(t)
	c.srv.WithActionsOIDC(iss.Verifier(aud))
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": "gha", "kind": "github",
		"settings": map[string]string{"workflow": "checks.yml"}})
	if status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	id := got["builder"].(map[string]any)["id"].(string)
	builderToken, _ := got["token"].(string)
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	ask := func(target connect.Target) string {
		t.Helper()
		req, err := c.srv.RequestChecks(ctx, rec, id, target, []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}})
		if err != nil {
			t.Fatal(err)
		}
		return req.ID
	}
	r7 := ask(connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"})
	r8 := ask(connect.Target{Kind: connect.TargetReview, Review: "R8", SHA: main, Stack: "dana/y"})
	runOn := func(ref string) actionsoidc.Claims {
		return actionsoidc.Claims{Repository: "acme/demo", RepositoryID: "77", Ref: ref, SHA: main, RunID: "500",
			WorkflowRef: "acme/demo/.github/workflows/checks.yml@" + ref, EventName: "workflow_dispatch"}
	}
	token := func(c actionsoidc.Claims, edit func(map[string]any)) string {
		claims := actionsoidctest.Claims(c, aud, time.Now().Add(5*time.Minute))
		if edit != nil {
			edit(claims)
		}
		return iss.Sign(claims)
	}
	path := "/api/v1/repos/tester/demo/commits/" + main + "/checks"
	post := func(tok, request string) (int, map[string]any) {
		t.Helper()
		return c.do(t, "POST", tok, path, map[string]any{"request": request, "name": "triage", "outcome": "pass", "labels": []string{"docs-only"}})
	}
	code := func(got map[string]any) string {
		e, _ := got["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}
	own := runOn(githubapp.CheckRequestRef(r7))

	// A GitHub builder's token lacks the checks scope, and one given it
	// still can't post.
	if status, got := post(builderToken, r7); status != 403 || code(got) != "token_scope" {
		t.Fatalf("the builder's token = %d %v", status, got)
	}
	owner, _ := c.srv.users.ByHandle(ctx, "tester")
	checksToken, err := c.srv.NewCIFetchToken(ctx, owner, rec, id, integrations.TokenSpec{Scopes: []string{integrations.ScopeFetch, integrations.ScopeChecks}})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		tok     string
		request string
		status  int
		code    string
	}{
		{"wrong repo", token(own, func(m map[string]any) { m["repository"] = "evil/demo" }), r7, 401, ""},
		{"wrong repo id", token(own, func(m map[string]any) { m["repository_id"] = "78" }), r7, 401, ""},
		{"expired", token(own, func(m map[string]any) { m["exp"] = time.Now().Add(-time.Minute).Unix() }), r7, 401, ""},
		{"wrong aud", token(own, func(m map[string]any) { m["aud"] = "https://elsewhere.test" }), r7, 401, ""},
		{"wrong ref", token(runOn("refs/heads/feature"), nil), r7, 403, "oidc_mismatch"},
		{"another request's id", token(runOn(githubapp.CheckRequestRef(r8)), nil), r7, 403, "oidc_mismatch"},
		{"wrong commit", token(own, func(m map[string]any) { m["sha"] = strings.Repeat("2", 40) }), r7, 403, "oidc_mismatch"},
		{"another workflow", token(own, func(m map[string]any) {
			m["workflow_ref"] = "acme/demo/.github/workflows/evil.yml@" + githubapp.CheckRequestRef(r7)
		}), r7, 403, "oidc_mismatch"},
		{"no request", token(own, nil), "", 422, "invalid_check"},
		{"unknown request", token(own, nil), "01JZZZZZZZZZZZZZZZZZZZZZZZ", 404, "unknown_request"},
		{"the builder's token with checks", checksToken, r7, 403, "oidc_required"},
	} {
		status, got := post(tc.tok, tc.request)
		if status != tc.status || (tc.code != "" && code(got) != tc.code) {
			t.Errorf("%s: %d %v, want %d %s", tc.name, status, got, tc.status, tc.code)
		}
	}
	if by, _ := c.srv.checkResults().ResultsForRequests(ctx, []string{r7, r8}); len(by[r7])+len(by[r8]) != 0 {
		t.Fatalf("a refused post answered a request: %+v", by)
	}

	status, got = post(token(own, nil), r7)
	if status != 201 || got["answered"] != true {
		t.Fatalf("the run's own post = %d %v", status, got)
	}
	res, ok, err := c.srv.checkResults().Result(ctx, r7, "triage")
	if err != nil || !ok || res.IntegrationID != id || len(res.Labels) != 1 || res.Labels[0] != "docs-only" {
		t.Fatalf("result = %+v %v %v", res, ok, err)
	}

	// A push of main dispatched on main: the token is main's, and counts
	// only for the run GitHub lists under the request's run-name.
	push := ask(connect.Target{Kind: connect.TargetPush, Ref: "refs/heads/main", Before: strings.Repeat("0", 40), SHA: main})
	c.srv.ghAppProvider = stubActions{runs: []githubapp.ActionsRun{{ID: 900, DisplayTitle: "gitstack " + push, HeadBranch: "main", HeadSHA: main,
		HeadRepository: &struct {
			ID int64 `json:"id"`
		}{ID: 77}}}}
	onMain := runOn("refs/heads/main")
	onMain.RunID = "901"
	if status, got := post(token(onMain, nil), push); status != 403 || code(got) != "oidc_mismatch" {
		t.Fatalf("another run on main = %d %v", status, got)
	}
	if status, got := post(token(onMain, nil), r7); status != 403 || code(got) != "oidc_mismatch" {
		t.Fatalf("a run on main for a review's request = %d %v", status, got)
	}
	onMain.RunID = "900"
	if status, got := post(token(onMain, nil), push); status != 201 || got["answered"] != true {
		t.Fatalf("the request's run on main = %d %v", status, got)
	}
}
