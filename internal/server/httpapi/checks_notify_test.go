package httpapi

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A CI run reports many checks within a second; the pages hear them as one
// checks.updated naming every commit, not one event a check.
func TestChecksUpdatedFoldsABurst(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	sub := srv.bus.Subscribe(events.RepoTopic(repotest.ID("tester", "demo")))
	defer sub.Close()
	tipA, tipB := strings.Repeat("a", 40), strings.Repeat("b", 40)

	ctx := context.Background()
	srv.publishChecksUpdated(ctx, "tester", "demo", tipA)
	srv.publishChecksUpdated(ctx, "tester", "demo", tipB)
	srv.publishChecksUpdated(ctx, "tester", "demo", tipA)

	payload := awaitEvent(t, sub, "checks.updated")
	got, _ := payload["commit_shas"].([]any)
	if len(got) != 2 || got[0] != tipA || got[1] != tipB {
		t.Fatalf("commit_shas = %v, want [%s %s]", got, tipA, tipB)
	}
	select {
	case ev := <-sub.Ch():
		t.Fatalf("a second %q for the same burst", ev.Name)
	case <-time.After(2 * checksNotifyDelay):
	}
}

// A commit's checks change at each step of a check request: asked for,
// reported, cancelled, timed out. Each step tells the pages.
func TestCheckRequestChangesPublishChecksUpdated(t *testing.T) {
	t.Parallel()
	c, id, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	sub := c.srv.bus.Subscribe(events.RepoTopic(rec.ID))
	defer sub.Close()
	heard := func(what string) {
		t.Helper()
		payload := awaitEvent(t, sub, "checks.updated")
		if got, _ := payload["commit_shas"].([]any); !slices.Contains(got, any(main)) {
			t.Fatalf("%s: commit_shas = %v, want %s", what, got, main)
		}
	}
	target := connect.Target{Kind: connect.TargetReview, Review: "R7", Base: main, SHA: main, Stack: "dana/tagline"}
	specs := []connect.CheckSpec{{Name: "lint"}}

	r, err := c.srv.RequestChecks(ctx, rec, id, target, specs)
	if err != nil {
		t.Fatal(err)
	}
	heard("request")
	in, _, err := c.srv.integrations.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	c.srv.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: main, CheckName: "lint", Outcome: checks.OutcomeRunning,
		ExternalID: "build-1", UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	heard("result")
	if _, err := c.srv.CancelChecks(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	heard("cancel")

	r2, err := c.srv.RequestChecks(ctx, rec, id, target, specs)
	if err != nil {
		t.Fatal(err)
	}
	heard("second request")
	if _, err := c.db.ExecContext(ctx, `UPDATE check_requests SET deadline = '2000-01-01T00:00:00Z' WHERE id = $1`, r2.ID); err != nil {
		t.Fatal(err)
	}
	c.srv.expireCheckRequests(ctx, time.Now())
	heard("deadline")
}
