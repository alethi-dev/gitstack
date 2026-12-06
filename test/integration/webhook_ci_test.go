//go:build integration

package integration_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A builder GitStack has no named connector for: a land asks it for a
// build with a signed POST, the builder reports the check through the
// checks API with the integration's token, and the land completes.
func TestWebhookBuilderEndToEnd(t *testing.T) {
	var mu sync.Mutex
	type got struct {
		sig  string
		body []byte
	}
	var deliveries []got
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		deliveries = append(deliveries, got{r.Header.Get("X-GitStack-Signature"), b})
		mu.Unlock()
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)

	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("webhook:test")`)})
	var conn struct {
		ID            string `json:"id"`
		WebhookSecret string `json:"webhook_secret"`
		FetchToken    string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": builder.URL + "/build"}}, &conn)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	tip := serverReviewTip(t, repo, "R1")

	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_started" {
		t.Fatalf("first land = %d %+v", status, r)
	} else if builds, _ := r.Error.Details["builds"].([]any); len(builds) != 1 || builds[0].(map[string]any)["name"] != "test" {
		t.Fatalf("the started build = %v, want it named after the check it reports", r.Error.Details["builds"])
	}
	mu.Lock()
	if len(deliveries) != 1 {
		mu.Unlock()
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	d := deliveries[0]
	mu.Unlock()
	var payload map[string]any
	_ = json.Unmarshal(d.body, &payload)
	if payload["sha"] != tip || payload["event"] != "review" || payload["review"] != "R1" || payload["integration"] != conn.ID {
		t.Fatalf("delivery = %v", payload)
	}
	parts := strings.SplitN(d.sig, ",", 2)
	mac := hmac.New(sha256.New, []byte(conn.WebhookSecret))
	mac.Write([]byte(strings.TrimPrefix(parts[0], "t=") + "."))
	mac.Write(d.body)
	if len(parts) != 2 || parts[1] != "v1="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signature does not verify: %q", d.sig)
	}

	// The builder reports through the checks API with its token.
	checks := "/repos/" + repo + "/commits/" + tip + "/checks"
	if status, out := apiCallRaw(t, "POST", conn.FetchToken, checks, map[string]string{"name": "test", "outcome": "running"}); status != 201 {
		t.Fatalf("running = %d %s", status, out)
	}
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land while running = %d %+v", status, r)
	}
	if status, _ := apiCallRaw(t, "POST", conn.FetchToken, checks, map[string]string{"name": "test", "outcome": "nope"}); status != 422 {
		t.Fatalf("a bad outcome = %d, want 422", status)
	}
	if status, _ := apiCallRaw(t, "POST", aliceToken, checks, map[string]string{"name": "test", "outcome": "pass"}); status != 403 {
		t.Fatalf("a person posting a check = %d, want 403", status)
	}
	// main's tip predates the integration: GitStack never asked about it.
	base := revParse(t, clone, "origin/main")
	if status, out := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+base+"/checks", map[string]string{"name": "test", "outcome": "pass"}); status != 409 {
		t.Fatalf("a check on a commit never requested = %d %s, want 409", status, out)
	}
	if status, out := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+strings.Repeat("ab", 20)+"/checks", map[string]string{"name": "test", "outcome": "pass"}); status != 404 {
		t.Fatalf("a check on a commit the repo lacks = %d %s, want 404", status, out)
	}
	time.Sleep(10 * time.Millisecond)
	if status, out := apiCallRaw(t, "POST", conn.FetchToken, checks, map[string]string{"name": "test", "outcome": "pass", "summary": "340 passed"}); status != 201 {
		t.Fatalf("pass = %d %s", status, out)
	}
	// A rebase land puts the reported tip itself on main.
	if status, out := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R1/land", map[string]any{"merge_kind": "rebase"}); status != 200 {
		t.Fatalf("land after the pass = %d %s", status, out)
	}

	// The commit's checks read back, by a person who reads the repo and by
	// the integration's own token (what cmd/proddeploy does before it
	// deploys). Under a policy.star they are the checks its land was held
	// to.
	type commitChecks struct {
		State    string `json:"state"`
		Required []struct {
			Name, State, Summary string
		} `json:"required"`
	}
	for _, token := range []string{aliceToken, conn.FetchToken} {
		status, out := apiCallRaw(t, "GET", token, checks, nil)
		var got commitChecks
		_ = json.Unmarshal([]byte(out), &got)
		if status != 200 || got.State != "success" || len(got.Required) != 1 || got.Required[0].Name != "webhook:test" ||
			got.Required[0].State != "passing" || got.Required[0].Summary != "340 passed" {
			t.Fatalf("GET %s = %d %s", checks, status, out)
		}
	}
}
