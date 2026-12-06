package httpapi

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// Under a policy.star only a result that answers a request GitStack sent
// meets a check (checkpolicy.EvaluateRequested). These helpers let a test
// seed such results beside the checks the GitHub mirror reports.

// requestedReader is a test server's reader of GitHub's reported checks
// that also reads builders' requests and results from st.
type requestedReader struct {
	ghCheckReader
	st *checks.Store
}

func (r requestedReader) BuilderRequests(ctx context.Context, ns, name string, shas []string) (checks.BuilderRequests, error) {
	return r.st.BuilderRequests(ctx, ns, name, shas)
}

func (r requestedReader) ReviewChecksVersion(ctx context.Context, repoID string, reviewIDs []string) (string, error) {
	return r.st.ReviewChecksVersion(ctx, repoID, reviewIDs)
}

// wireRequested makes srv keep check requests in db and read builders'
// results from it, beside its reported checks.
func wireRequested(srv *Server, db *sql.DB) {
	if srv.ciRequests == nil {
		srv.WithCIRequests(cirequests.NewStore(db, db))
	}
	if srv.integrations == nil {
		srv.WithIntegrations(integrations.NewStore(db, db, "server-secret"))
	}
	st := checks.NewStore(db)
	if gh, ok := srv.checks.(ghCheckReader); ok {
		srv.checks = requestedReader{ghCheckReader: gh, st: st}
	}
	requestedStores.Store(srv, st)
}

// serverDBs is a test server's database, for a test that wires it
// later (dbOf).
var serverDBs sync.Map

// dbOf is srv's database as its constructor recorded it in serverDBs.
func dbOf(t *testing.T, srv *Server) *sql.DB {
	t.Helper()
	v, ok := serverDBs.Load(srv)
	if !ok {
		t.Fatal("the server's constructor did not record its database")
	}
	return v.(*sql.DB)
}

// requestedStores is each wired server's checks store.
var requestedStores sync.Map

// requestedResult records check's outcome on sha in ns/name as the result
// of a request GitStack sent to the repo's builder "ci" (made on first
// use, a webhook): what a policy.star check() with no by= gates on.
func requestedResult(t *testing.T, srv *Server, ns, name, sha, check string, outcome checks.Outcome) {
	t.Helper()
	ctx := context.Background()
	v, ok := requestedStores.Load(srv)
	if !ok {
		t.Fatal("requestedResult on a server wireRequested never wired")
	}
	rec, ok := srv.repos.Get(ctx, ns, name)
	if !ok {
		t.Fatalf("no repo %s/%s", ns, name)
	}
	b, found, err := srv.integrations.Builder(ctx, rec.ID, "ci")
	if err != nil {
		t.Fatal(err)
	}
	builderID := b.ID
	if !found {
		in, err := srv.integrations.Create(ctx, integrations.Integration{RepoID: rec.ID, Kind: "webhook", Job: integrations.JobCI, Name: "ci",
			Status: integrations.StatusActive, Settings: map[string]string{"url": "https://ci.invalid/build"}})
		if err != nil {
			t.Fatal(err)
		}
		builderID = in.ID
	}
	req, err := srv.ciRequests.EnqueueCheckRequest(ctx, cirequests.CheckRequest{RepoID: rec.ID, IntegrationID: builderID,
		Target: connect.TargetBatch, SHA: sha, Stack: "feat", Checks: []connect.CheckSpec{{Name: check}}})
	if err != nil {
		t.Fatal(err)
	}
	// Sent, as the delivery job would have.
	if err := srv.ciRequests.FinishCheckRequest(ctx, req.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := v.(*checks.Store).RecordResult(ctx, checks.Result{RequestID: req.ID, CheckName: check, RepoID: rec.ID,
		IntegrationID: builderID, CommitSHA: sha, Outcome: outcome}); err != nil {
		t.Fatal(err)
	}
}

// outcomeOf is a GitHub conclusion as a result's outcome.
func outcomeOf(conclusion string) checks.Outcome {
	switch conclusion {
	case "success", "neutral":
		return checks.OutcomePass
	case "cancelled":
		return checks.OutcomeCancelled
	case "skipped":
		return checks.OutcomeSkipped
	case "":
		return checks.OutcomeRunning
	}
	return checks.OutcomeFail
}
