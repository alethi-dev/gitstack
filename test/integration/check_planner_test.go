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

// plannerDelivery is what a webhook builder reads of a check request
// GitStack sends it, or of its cancel.
type plannerDelivery struct {
	Request string `json:"request"`
	Event   string `json:"event"`
	Target  struct {
		Kind, SHA, Stack string
	} `json:"target"`
	Checks []struct{ Name string } `json:"checks"`
}

// The planner end to end: a pushed stack of drafts asks a webhook builder
// for nothing; marking it ready sends one check request for the batch
// check on the line's tip; moving the line down sends one on the new tip
// and, inside the undo window, no cancel of the old one.
func TestPlannerAsksTheBuilderAsTheReadyLineMoves(t *testing.T) {
	var mu sync.Mutex
	var deliveries []plannerDelivery
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d plannerDelivery
		_ = json.Unmarshal(b, &d)
		mu.Lock()
		deliveries = append(deliveries, d)
		mu.Unlock()
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)

	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("test")`)})
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": builder.URL + "/build"}}, nil)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	commitNewFile(t, clone, "b.txt", "b\n", "add b")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add a")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add b")
	mustGS(t, clone, "push")
	r1, r2 := serverReviewTip(t, repo, "R1"), serverReviewTip(t, repo, "R2")

	time.Sleep(4 * time.Second) // a pass of the policy-eval job
	mu.Lock()
	if len(deliveries) != 0 {
		mu.Unlock()
		t.Fatalf("drafts asked for %+v", deliveries)
	}
	mu.Unlock()

	mustGS(t, clone, "stack", "ready")
	first := waitDeliveries(t, &mu, &deliveries, 1)[0]
	if first.Event != "checks" || first.Target.Kind != "batch" || first.Target.SHA != r2 || first.Target.Stack != "feat" ||
		len(first.Checks) != 1 || first.Checks[0].Name != "test" {
		t.Fatalf("ready asked for %+v; want test on R2's tip", first)
	}

	mustGS(t, clone, "stack", "draft", "R2")
	second := waitDeliveries(t, &mu, &deliveries, 2)[1]
	if second.Event != "checks" || second.Target.Kind != "batch" || second.Target.SHA != r1 {
		t.Fatalf("the line moved down asked for %+v; want test on R1's tip", second)
	}
	time.Sleep(4 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	for _, d := range deliveries {
		if d.Event == "cancel" {
			t.Fatalf("cancelled %s inside the undo window", d.Request)
		}
	}
	if len(deliveries) != 2 {
		t.Fatalf("deliveries = %+v; want the two requests", deliveries)
	}
}

// recordingBuilder is a webhook builder that keeps every delivery.
func recordingBuilder(t *testing.T) (url string, mu *sync.Mutex, got *[]plannerDelivery) {
	t.Helper()
	mu = &sync.Mutex{}
	got = &[]plannerDelivery{}
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d plannerDelivery
		_ = json.Unmarshal(b, &d)
		mu.Lock()
		*got = append(*got, d)
		mu.Unlock()
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)
	return builder.URL + "/build", mu, got
}

// A ready line below the stack's top asks for the batch check on the
// line's tip, not the stack branch's head, and that request's result is
// what lets the line land.
func TestPlannerBatchBelowTheTopGatesItsLine(t *testing.T) {
	url, mu, deliveries := recordingBuilder(t)
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("test")`)})
	var conn struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": url}}, &conn)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	commitNewFile(t, clone, "b.txt", "b\n", "add b")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add a")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add b")
	mustGS(t, clone, "push")
	r1 := serverReviewTip(t, repo, "R1")

	mustGS(t, clone, "stack", "ready", "R1")
	d := waitDeliveries(t, mu, deliveries, 1)[0]
	if d.Event != "checks" || d.Target.Kind != "batch" || d.Target.SHA != r1 {
		t.Fatalf("a ready line at R1 asked for %+v; want test on R1's tip %s", d, r1)
	}
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land R1 before the result = %d %+v; want checks_pending", status, r)
	}
	if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+r1+"/checks",
		map[string]string{"request": d.Request, "name": "test", "outcome": "pass"}); status != 201 {
		t.Fatalf("pass = %d %s", status, body)
	}
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land R1 after its line's pass = %d %+v", status, r)
	}
}

// push(p) asks for main's checks on each landed commit: a newer land
// before the first request ran leaves the first asking for the commit it
// landed, never main's newer head.
func TestPushChecksTestTheLandedCommit(t *testing.T) {
	url, mu, deliveries := recordingBuilder(t)
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(``) +
		"\ndef push(p):\n    if p.kind == \"base\":\n        return [check(\"test\")]\n    return []\n"})
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": url}}, nil)
	land := func(file, review string) string {
		t.Helper()
		mustGitIn(t, clone, "fetch", "-q", "origin")
		mustGitIn(t, clone, "checkout", "-q", "-B", "feat-"+file, "origin/main")
		commitNewFile(t, clone, file, file+"\n", "add "+file)
		mustGS(t, clone, "push")
		reviewCreate(t, clone, "HEAD~1..HEAD", "add "+file)
		mustGS(t, clone, "push")
		if status, r := landAPI(t, repo, review); status != 200 {
			t.Fatalf("land %s = %d %+v", review, status, r)
		}
		mustGitIn(t, clone, "fetch", "-q", "origin")
		return revParse(t, clone, "origin/main")
	}
	first := land("one.txt", "R1")
	second := land("two.txt", "R2")
	// The deliveries also hold the push of the repo's first commit and
	// cancels, in no fixed order: wait for both landed commits' requests.
	deadline := time.Now().Add(30 * time.Second)
	for n := 2; ; n++ {
		got := waitDeliveries(t, mu, deliveries, n)
		asked := map[string]bool{}
		for _, d := range got {
			if d.Event == "checks" && d.Target.Kind == "push" {
				asked[d.Target.SHA] = true
			}
		}
		if asked[first] && asked[second] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("push(p) asked for %+v; want %s and %s, each landed commit", got, first, second)
		}
	}
}

// A rebase keeps a per-review check's result (decision 5): R1's triage
// passes on its first tip; main moves on and R1 is rebased onto it, the
// same diff. The planner asks for nothing new, and R1 lands on the result
// it already has.
func TestPerReviewResultSurvivesARebase(t *testing.T) {
	url, mu, deliveries := recordingBuilder(t)
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": "def review(r):\n" +
		"    if r.touches(\"src/**\"):\n        return [check(\"triage\", per = \"review\")]\n    return []\n"})
	var conn struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": url}}, &conn)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "src/a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	t1 := serverReviewTip(t, repo, "R1")

	mustGS(t, clone, "stack", "ready")
	d := waitDeliveries(t, mu, deliveries, 1)[0]
	if d.Event != "checks" || d.Target.Kind != "review" || d.Target.SHA != t1 {
		t.Fatalf("ready asked for %+v; want triage on R1's tip %s", d, t1)
	}
	if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+t1+"/checks",
		map[string]string{"request": d.Request, "name": "triage", "outcome": "pass"}); status != 201 {
		t.Fatalf("pass = %d %s", status, body)
	}

	landOnMainFromSecondClone(t, repo, "other.txt")
	mustGS(t, clone, "review", "rebase", "--stack", "--onto", "main")
	if t2 := serverReviewTip(t, repo, "R1"); t2 == t1 {
		t.Fatalf("R1 is still at %s after the rebase", t1)
	}
	time.Sleep(4 * time.Second) // a pass of the policy-eval job
	mu.Lock()
	for _, d := range *deliveries {
		if d.Event == "checks" && d.Target.Kind == "review" && d.Target.SHA != t1 {
			mu.Unlock()
			t.Fatalf("the rebase asked for triage again: %+v", d)
		}
	}
	mu.Unlock()
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land R1 after the rebase = %d %+v; want the triage pass on its first tip to count", status, r)
	}
}

// A required check that failed on a ready review's tip goes back to its
// builder through gs checks rerun, on the same commit, and the gate then
// waits on the new request. gs checks run asks for nothing new there, and
// gs stack points at the failure instead of offering to start the checks.
func TestChecksRerunAsksAgainForAFailedCheck(t *testing.T) {
	url, mu, deliveries := recordingBuilder(t)
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("test")`)})
	var conn struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": url}}, &conn)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	tip := serverReviewTip(t, repo, "R1")

	mustGS(t, clone, "stack", "ready")
	first := waitDeliveries(t, mu, deliveries, 1)[0]
	if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+tip+"/checks",
		map[string]string{"request": first.Request, "name": "test", "outcome": "fail"}); status != 201 {
		t.Fatalf("fail = %d %s", status, body)
	}

	if out := mustGS(t, clone, "stack"); !strings.Contains(out, "next: gs checks R1  (see what failed; fix and push, or gs checks rerun R1 if flaky)") {
		t.Fatalf("gs stack after a failed check:\n%s", out)
	}
	if out := mustGS(t, clone, "checks", "run"); !strings.Contains(out, "checks already started on R1") {
		t.Fatalf("gs checks run after a failed check:\n%s", out)
	}

	out := mustGS(t, clone, "checks", "rerun")
	if !strings.Contains(out, "rerunning on R1: test") {
		t.Fatalf("gs checks rerun:\n%s", out)
	}
	second := waitDeliveries(t, mu, deliveries, 2)[1]
	if second.Event != "checks" || second.Request == first.Request || second.Target.SHA != tip ||
		len(second.Checks) != 1 || second.Checks[0].Name != "test" {
		t.Fatalf("rerun asked for %+v; want test again on R1's tip %s", second, tip)
	}
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land R1 while the rerun runs = %d %+v; want checks_pending", status, r)
	}

	// With nothing failed, a rerun has nothing to send.
	if out, err := runGS(clone, "checks", "rerun"); err == nil || !strings.Contains(out, "no check of R1 failed or errored") {
		t.Fatalf("gs checks rerun with the check running = %v\n%s", err, out)
	}
}
