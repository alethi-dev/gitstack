//go:build integration

package integration_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
