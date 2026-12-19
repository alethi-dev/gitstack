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
// waits for a provisional one to settle. main's script asks triage-bot
// for a triage check on each review and reads it: once the review is
// ready the check is requested, the verdict waits on it until the
// builder answers, and then reads what it needs now.
func TestPushPrintsVerdictsAndWaits(t *testing.T) {
	builder, requests := triageBuilder(t)
	main := "def review(r):\n    reqs = [check(\"triage\", by = \"triage-bot\", per = \"review\")]\n" +
		"    if r.checks[\"triage\"].state == \"done\":\n        return reqs\n    return reqs + [lgtms(1)]\n"
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": main})
	var created struct {
		Token string `json:"token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/builders", map[string]any{"name": "triage-bot", "kind": "webhook",
		"settings": map[string]string{"url": builder.URL + "/build"}}, &created)

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-triage")
	commitNewFile(t, clone, "README.md", "# demo\n\nHow to run it.\n", "docs")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "docs")
	if out := mustGS(t, clone, "push"); !strings.Contains(out, "R1  draft") {
		t.Fatalf("gs push of a draft:\n%s", out)
	}
	mustGS(t, clone, "stack", "ready")

	// Ready, the review's triage goes to its builder.
	request := requests.first(t)
	// Back to draft and ready again on the same tip asks nothing twice.
	mustGS(t, clone, "stack", "draft", "r1")
	mustGS(t, clone, "stack", "ready")
	time.Sleep(time.Second)
	if asked := requests.count(); asked != 1 {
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
	// Settled: triage passed, and main's script asks nothing more, so
	// no one's approval is needed.
	out := mustGS(t, clone, "push", "--wait")
	if !strings.HasSuffix(out, "R1  no approval needed\n") {
		t.Fatalf("gs push --wait:\n%s", out)
	}
}

// A review whose own policy.star asks for a triage check that main's
// never asks for gets it as advisory (decision 17), but main's script
// reads only the checks it asks for itself: its read of
// r.checks["triage"] can never be answered, so it never makes the verdict
// provisional, before the advisory result or after.
func TestPushVerdictIgnoresAnAdvisoryCheckMainReads(t *testing.T) {
	builder, requests := triageBuilder(t)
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
	mustGS(t, clone, "push")
	mustGS(t, clone, "stack", "ready")

	request := requests.first(t)
	// The review changes policy.star, an owner-controlled file.
	if out := mustGS(t, clone, "push", "--wait"); !strings.HasSuffix(out, "R1  needs an owner's LGTM\n") {
		t.Fatalf("gs push while the advisory triage runs:\n%s", out)
	}
	tip := serverReviewTip(t, repo, "R1")
	apiCallRaw(t, "POST", created.Token, "/repos/"+repo+"/commits/"+tip+"/checks",
		map[string]string{"request": request, "name": "triage", "outcome": "pass"})
	if out := mustGS(t, clone, "push", "--wait"); !strings.HasSuffix(out, "R1  needs an owner's LGTM\n") {
		t.Fatalf("gs push after the advisory triage passed:\n%s", out)
	}
}

// triageRequests are the triage requests a test builder received.
type triageRequests struct {
	mu  sync.Mutex
	ids []string
}

func (r *triageRequests) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ids)
}

// first waits for the first triage request and answers its id.
func (r *triageRequests) first(t *testing.T) string {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; {
		r.mu.Lock()
		if len(r.ids) > 0 {
			id := r.ids[0]
			r.mu.Unlock()
			return id
		}
		r.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("the triage check was never requested")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// triageBuilder is a webhook builder's URL that records each request for
// triage alone and answers 202.
func triageBuilder(t *testing.T) (*httptest.Server, *triageRequests) {
	reqs := &triageRequests{}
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
			reqs.mu.Lock()
			reqs.ids = append(reqs.ids, body.Request)
			reqs.mu.Unlock()
		}
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)
	return builder, reqs
}
