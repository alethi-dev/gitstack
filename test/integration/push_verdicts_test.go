//go:build integration

package integration_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// gs push prints each review's verdict in the web's words, and --wait
// waits for a provisional one to settle. The review changes policy.star
// to ask for a triage check from a webhook builder: once ready, that
// check is requested as advisory (decision 17). main's script reads
// r.checks["triage"], so the verdict waits on it until the builder
// answers the request, and then reads what it needs now.
func TestPushPrintsVerdictsAndWaits(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Request string `json:"request"`
			Checks  []struct {
				Name string `json:"name"`
			} `json:"checks"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if body.Request != "" && len(body.Checks) == 1 && body.Checks[0].Name == "triage" {
			mu.Lock()
			requests = append(requests, body.Request)
			mu.Unlock()
		}
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)

	main := "def review(r):\n    if r.checks[\"triage\"].state == \"done\":\n        return []\n    return [lgtms(1)]\n"
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": main})
	var created struct {
		Token string `json:"token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/builders", map[string]any{"name": "triage-bot", "kind": "webhook",
		"settings": map[string]string{"url": builder.URL + "/build"}}, &created)

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-triage")
	own := strings.Replace(main, "return [lgtms(1)]", "return [lgtms(1), check(\"triage\", by = \"triage-bot\", per = \"review\")]", 1)
	commitNewFile(t, clone, ".gitstack/policy.star", own, "ask for triage")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "ask for triage")
	if out := mustGS(t, clone, "push"); !strings.Contains(out, "R1  draft") {
		t.Fatalf("gs push of a draft:\n%s", out)
	}
	mustGS(t, clone, "stack", "ready")

	// Ready, the review's own script's triage goes to its builder.
	var request string
	for deadline := time.Now().Add(20 * time.Second); request == ""; {
		mu.Lock()
		if len(requests) > 0 {
			request = requests[0]
		}
		mu.Unlock()
		if request == "" {
			if time.Now().After(deadline) {
				t.Fatal("the advisory triage check was never requested")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// Back to draft and ready again on the same tip asks nothing twice.
	mustGS(t, clone, "stack", "draft", "r1")
	mustGS(t, clone, "stack", "ready")
	time.Sleep(time.Second)
	mu.Lock()
	asked := len(requests)
	mu.Unlock()
	if asked != 1 {
		t.Fatalf("triage requested %d times on one tip, want once", asked)
	}
	if out := mustGS(t, clone, "push"); !strings.Contains(out, "R1  waiting on triage") {
		t.Fatalf("gs push while triage runs:\n%s", out)
	}

	tip := serverReviewTip(t, repo, "R1")
	go func() {
		time.Sleep(3 * time.Second)
		apiCallRaw(t, "POST", created.Token, "/repos/"+repo+"/commits/"+tip+"/checks",
			map[string]string{"request": request, "name": "triage", "outcome": "pass"})
	}()
	// Settled, main's script asks nothing more; the review still changes
	// policy.star, an owner-controlled file.
	out := mustGS(t, clone, "push", "--wait")
	if !strings.HasSuffix(out, "R1  needs an owner's LGTM\n") {
		t.Fatalf("gs push --wait:\n%s", out)
	}
}
