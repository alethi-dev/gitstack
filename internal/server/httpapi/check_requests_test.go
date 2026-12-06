package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// ciEventsServer is newCITestServer with the request queue, a connected
// Buildkite integration, and main holding a policy.toml with no gate keys.
func ciEventsServer(t *testing.T) (ciTestServer, string, string) {
	t.Helper()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	id := c.connect(t)["id"].(string)
	bare := registeredBare(t, c.srv, "tester", "demo")
	base, _, _, _ := seedTwoCommits(t, bare)
	main := commitFile(t, bare, base, ".gitstack/policy.toml", "[prune]\nkeep = [\"release/*\"]\n")
	mustUpdateRef(t, bare, "refs/heads/main", main)
	return c, id, main
}

// zeroCommit is git's id for no commit.
const zeroCommit = "0000000000000000000000000000000000000000"

func TestCheckRequestsDeliverCancelAndExpire(t *testing.T) {
	t.Parallel()
	c, id, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	target := connect.Target{Kind: connect.TargetReview, Review: "R7", Base: main, SHA: main, Stack: "dana/tagline"}
	specs := []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "lint"}}

	// Refused: another repo's builder, an incomplete target, no checks.
	var bad *ErrCheckRequest
	if _, err := c.srv.RequestChecks(ctx, rec, "01NOPE", target, specs); !errors.As(err, &bad) {
		t.Fatalf("unknown builder: %v", err)
	}
	if _, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, SHA: main, Stack: "s"}, specs); !errors.As(err, &bad) {
		t.Fatalf("review target with no review: %v", err)
	}
	if _, err := c.srv.RequestChecks(ctx, rec, id, target, nil); !errors.As(err, &bad) {
		t.Fatalf("no checks: %v", err)
	}

	r, err := c.srv.RequestChecks(ctx, rec, id, target, specs)
	if err != nil {
		t.Fatal(err)
	}
	if r.Ref != "refs/heads/dana/tagline" || r.Deadline.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("queued = %+v", r)
	}
	c.srv.deliverCIRequests(ctx)
	builds := c.fake.Builds()
	if len(builds) != 1 {
		t.Fatalf("builds = %+v", builds)
	}
	b := builds[0]
	if b.Env["GITSTACK_REQUEST"] != r.ID || b.Env["GITSTACK_CHECKS"] != `["triage","lint"]` || b.Env["GITSTACK_TARGET"] != "review" ||
		b.Env["GITSTACK_REVIEW"] != "R7" || b.Branch != "dana/tagline" || b.MetaData["gitstack_request"] != r.ID || b.Commit != main {
		t.Fatalf("build = %+v", b)
	}
	got, _, _ := c.srv.ciRequests.GetCheckRequest(ctx, r.ID)
	if got.State != cirequests.StateSent || got.ExternalID == "" {
		t.Fatalf("after delivery = %+v", got)
	}

	// Cancelling asks Buildkite to cancel the build.
	if got, err = c.srv.CancelChecks(ctx, r.ID); err != nil || got.CancelState != cirequests.StatePending {
		t.Fatalf("cancel = %+v %v", got, err)
	}
	c.srv.deliverCIRequests(ctx)
	if b := c.fake.Builds()[0]; b.State != "canceled" && b.State != "canceling" {
		t.Fatalf("build after cancel = %+v; calls %s", b, strings.Join(c.fake.Calls(), ", "))
	}
	if got, _, _ = c.srv.ciRequests.GetCheckRequest(ctx, r.ID); got.CancelState != cirequests.StateSent {
		t.Fatalf("after the cancel = %+v", got)
	}

	// Past the deadline, a listed check that never reported is an error;
	// a cancelled request's checks are left alone.
	r2, err := c.srv.RequestChecks(ctx, rec, id, target, specs)
	if err != nil {
		t.Fatal(err)
	}
	results := c.srv.checkResults()
	if err := results.RecordResult(ctx, checks.Result{RequestID: r2.ID, CheckName: "triage", RepoID: rec.ID, IntegrationID: id,
		CommitSHA: main, Outcome: checks.OutcomePass}); err != nil {
		t.Fatal(err)
	}
	c.srv.expireCheckRequests(ctx, time.Now().Add(2*time.Hour))
	if _, err := c.db.ExecContext(ctx, `UPDATE check_requests SET deadline = '2000-01-01T00:00:00Z' WHERE id IN ($1, $2)`, r.ID, r2.ID); err != nil {
		t.Fatal(err)
	}
	c.srv.expireCheckRequests(ctx, time.Now())
	by, err := results.ResultsForRequests(ctx, []string{r.ID, r2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(by[r.ID]) != 0 {
		t.Fatalf("the cancelled request's results = %+v", by[r.ID])
	}
	if res := by[r2.ID]; len(res) != 2 || res[0].CheckName != "lint" || res[0].Outcome != checks.OutcomeError ||
		!strings.Contains(res[0].Summary, "did not report lint") || res[1].Outcome != checks.OutcomePass {
		t.Fatalf("results after the deadline = %+v", res)
	}
}

// A Buildkite build a check request started reports, through the
// builder's webhook, as the request's result.
func TestBuildkiteBuildAnswersItsRequest(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	connected := c.connect(t)
	id := connected["id"].(string)
	c.fake.SetWebhook(c.ts.URL+"/hooks/buildkite/"+id, connected["webhook_secret"].(string))
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	r, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetBatch, SHA: testSHA, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "api"}})
	if err != nil {
		t.Fatal(err)
	}
	c.srv.deliverCIRequests(ctx)
	if err := c.fake.SetState(ctx, "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	if err := c.fake.LastDeliveryErr(); err != nil {
		t.Fatal(err)
	}
	res, ok, err := c.srv.checkResults().Result(ctx, r.ID, "api")
	if err != nil || !ok || res.Outcome != checks.OutcomeFail || res.IntegrationID != id {
		t.Fatalf("result = %+v %v %v", res, ok, err)
	}
}
