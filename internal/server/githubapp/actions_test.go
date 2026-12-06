package githubapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// fakeActions is a fake GitHub serving what a re-run needs: the token
// mint (with the permissions it lists), the check run lookup, the job
// lookup and the two rerun endpoints, plus workflow dispatches.
type fakeActions struct {
	mu    sync.Mutex
	mints int
	// grantOn: from this mint on (1-based), the token lists Actions write.
	grantOn     int
	rerunBody   string
	permissions string // the token response's "permissions" JSON, "" for none
	apps        map[string]string
	jobStatus   int
	// jobSteps is the job's "steps" JSON, "" for none.
	jobSteps    string
	rerunStatus int
	runStatus   string
	reruns      []string
	// dispatchStatus answers a dispatch (204 when 0); dispatches records
	// each as "<workflow> <content type> <body>".
	dispatchStatus int
	dispatches     []string
	// listStatus answers the runs list (200 when 0).
	listStatus int
}

func (f *fakeActions) server(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.mints++
		perms := f.permissions
		if f.grantOn > 0 && f.mints >= f.grantOn {
			perms = `{"actions":"write"}`
		}
		f.mu.Unlock()
		w.WriteHeader(201)
		body := `{"token":"itok","expires_at":"2999-01-01T00:00:00Z"`
		if perms != "" {
			body += `,"permissions":` + perms
		}
		_, _ = w.Write([]byte(body + "}"))
	})
	mux.HandleFunc("/repos/acme/site/check-runs/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/repos/acme/site/check-runs/")
		app, ok := f.apps[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"id":` + id + `,"app":{"slug":"` + app + `"}}`))
	})
	mux.HandleFunc("/repos/acme/site/commits/abc123/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter") != "all" {
			http.Error(w, "want filter=all", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"total_count":2,"check_runs":[
			{"id":11,"name":"build","head_sha":"abc123","status":"completed","conclusion":"skipped","completed_at":"2026-10-18T06:17:00Z","app":{"slug":"github-actions"},"check_suite":{"id":9001}},
			{"id":10,"name":"build","head_sha":"abc123","status":"completed","conclusion":"success","completed_at":"2026-10-17T21:00:00Z","app":{"slug":"github-actions"},"check_suite":{"id":9001}}]}`))
	})
	mux.HandleFunc("/repos/acme/site/actions/jobs/", func(w http.ResponseWriter, r *http.Request) {
		switch f.jobStatus {
		case 0:
		case http.StatusNotFound, http.StatusBadGateway:
			w.WriteHeader(f.jobStatus)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		default:
			w.WriteHeader(f.jobStatus)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/repos/acme/site/actions/jobs/")
		steps := ""
		if f.jobSteps != "" {
			steps = `,"steps":` + f.jobSteps
		}
		_, _ = w.Write([]byte(`{"id":` + id + `,"run_id":5000,"run_attempt":1` + steps + `}`))
	})
	mux.HandleFunc("/repos/acme/site/actions/runs/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			status := f.runStatus
			if status == "" {
				status = "completed"
			}
			_, _ = w.Write([]byte(`{"id":5000,"status":"` + status + `"}`))
			return
		}
		f.mu.Lock()
		f.reruns = append(f.reruns, strings.TrimPrefix(r.URL.Path, "/repos/acme/site/actions/runs/"))
		f.mu.Unlock()
		if f.rerunStatus != 0 {
			w.WriteHeader(f.rerunStatus)
			body := f.rerunBody
			if body == "" {
				body = `{"message":"Resource not accessible by integration"}`
			}
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/repos/acme/site/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		if r.URL.Query().Get("head_sha") != "abc123" {
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[
			{"id":7001,"name":"CI","path":".github/workflows/ci.yml","workflow_id":55,"event":"workflow_dispatch","status":"in_progress","head_branch":"feat","head_sha":"abc123","html_url":"https://github.com/acme/site/actions/runs/7001"},
			{"id":7000,"name":"CI","path":".github/workflows/ci.yml","workflow_id":55,"event":"push","status":"completed","conclusion":"cancelled","head_branch":"feat","head_sha":"abc123","check_suite_id":9001,"head_repository":{"id":4242},"repository":{"id":4242}}]}`))
	})
	mux.HandleFunc("/repos/acme/site/actions/workflows/", func(w http.ResponseWriter, r *http.Request) {
		workflow, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/site/actions/workflows/"), "/dispatches")
		if !ok || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.dispatches = append(f.dispatches, workflow+" "+r.Header.Get("Content-Type")+" "+string(body))
		f.mu.Unlock()
		switch f.dispatchStatus {
		case 0:
			w.WriteHeader(http.StatusNoContent)
		case http.StatusNotFound:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		default:
			w.WriteHeader(f.dispatchStatus)
			_, _ = w.Write([]byte(`{"message":"No ref found for: nope"}`))
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

var actionsLink = registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}

func TestActionsRerunFailedJobs(t *testing.T) {
	f := &fakeActions{permissions: `{"actions":"write","checks":"read"}`, apps: map[string]string{"77": "github-actions"}}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	job, err := p.ActionsJobForCheckRun(ctx, actionsLink, 77)
	if err != nil || job.RunID != 5000 || job.JobID != 77 || job.RunAttempt != 1 || !job.RunCompleted {
		t.Fatalf("ActionsJobForCheckRun = %+v, %v", job, err)
	}
	f.runStatus = "in_progress"
	if job, err := p.ActionsJobForCheckRun(ctx, actionsLink, 77); err != nil || job.RunCompleted {
		t.Fatalf("a running workflow run reads complete: %+v, %v", job, err)
	}
	f.runStatus = ""
	if err := p.RerunActionsRun(ctx, actionsLink, job.RunID, true); err != nil {
		t.Fatal(err)
	}
	if err := p.RerunActionsRun(ctx, actionsLink, job.RunID, false); err != nil {
		t.Fatal(err)
	}
	if err := p.CancelActionsRun(ctx, actionsLink, job.RunID); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.reruns, ",") != "5000/rerun-failed-jobs,5000/rerun,5000/cancel" {
		t.Fatalf("posts = %v", f.reruns)
	}
}

// A dispatch POSTs the branch as the workflow's ref; GitHub's 404 (and a
// 403 that is not the token's missing permission) reads as the workflow
// being unavailable, and any other refusal keeps GitHub's message.
func TestActionsDispatchWorkflow(t *testing.T) {
	f := &fakeActions{permissions: `{"actions":"write"}`}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat/x", nil); err != nil {
		t.Fatal(err)
	}
	if want := `ci.yml application/json {"ref":"feat/x"}`; len(f.dispatches) != 1 || f.dispatches[0] != want {
		t.Fatalf("dispatches = %q; want [%q]", f.dispatches, want)
	}
	// A builder's check request passes its inputs.
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat/x", map[string]string{"request": "01REQ", "checks": `["lint"]`}); err != nil {
		t.Fatal(err)
	}
	if want := `ci.yml application/json {"inputs":{"checks":"[\"lint\"]","request":"01REQ"},"ref":"feat/x"}`; len(f.dispatches) != 2 || f.dispatches[1] != want {
		t.Fatalf("dispatches = %q; want [_, %q]", f.dispatches, want)
	}
	f.dispatchStatus = http.StatusNotFound
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "gone.yml", "feat/x", nil); !errors.Is(err, ErrWorkflowUnavailable) || !strings.Contains(err.Error(), "gone.yml") {
		t.Fatalf("404: %v; want ErrWorkflowUnavailable naming the workflow", err)
	}
	f.dispatchStatus = http.StatusUnprocessableEntity
	var refusal *ActionsRefusal
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "nope", nil); !errors.As(err, &refusal) || refusal.Message != "No ref found for: nope" {
		t.Fatalf("422: %v; want GitHub's message", err)
	}

	// The token's listed permissions lack Actions write: nothing is sent.
	f = &fakeActions{permissions: `{"checks":"read"}`}
	p = newTestGHProvider(t, f.server(t).URL)
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat/x", nil); !errors.Is(err, ErrActionsForbidden) || len(f.dispatches) != 0 {
		t.Fatalf("dispatch without Actions write: %v (dispatches %q)", err, f.dispatches)
	}
}

func TestActionsNotAnActionsJob(t *testing.T) {
	f := &fakeActions{apps: map[string]string{"88": "buildkite"}}
	p := newTestGHProvider(t, f.server(t).URL)
	if _, err := p.ActionsJobForCheckRun(context.Background(), actionsLink, 88); !errors.Is(err, ErrNotActionsJob) {
		t.Fatalf("third-party check: %v; want ErrNotActionsJob", err)
	}
	if _, err := p.ActionsJobForCheckRun(context.Background(), actionsLink, 99); !errors.Is(err, ErrNotActionsJob) {
		t.Fatalf("unknown check run: %v; want ErrNotActionsJob", err)
	}
}

func TestActionsForbidden(t *testing.T) {
	// The token's listed permissions lack Actions write: no Actions call.
	f := &fakeActions{permissions: `{"checks":"read","contents":"write"}`, apps: map[string]string{"77": "github-actions"}}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	if _, err := p.ActionsJobForCheckRun(ctx, actionsLink, 77); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("job lookup without Actions write: %v", err)
	}
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.Is(err, ErrActionsForbidden) || len(f.reruns) != 0 {
		t.Fatalf("rerun without Actions write: %v (reruns %v)", err, f.reruns)
	}

	// No permissions listed: GitHub's 403 decides.
	f = &fakeActions{apps: map[string]string{"77": "github-actions"}, jobStatus: http.StatusForbidden}
	p = newTestGHProvider(t, f.server(t).URL)
	if _, err := p.ActionsJobForCheckRun(ctx, actionsLink, 77); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("job lookup 403: %v", err)
	}
	f.rerunStatus = http.StatusForbidden
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("rerun 403: %v", err)
	}

	// Not every 403 is a missing permission: a run still going waits, and
	// any other refusal carries GitHub's own message.
	f.rerunBody = `{"message":"This workflow is already running"}`
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.Is(err, ErrRunInProgress) {
		t.Fatalf("rerun of a running run: %v; want ErrRunInProgress", err)
	}
	f.rerunBody = `{"message":"Unable to re-run this workflow run because it was created over a month ago"}`
	var refusal *ActionsRefusal
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "over a month ago") {
		t.Fatalf("rerun of an old run: %v; want GitHub's message", err)
	}
	f.rerunStatus, f.rerunBody = http.StatusConflict, `{"message":"conflict"}`
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); err == nil || errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("rerun 409: %v", err)
	}
}

// A permission granted after the cached token was minted counts once the
// token is a few minutes old: the next check mints a fresh one.
func TestActionsPermissionGrantedLater(t *testing.T) {
	f := &fakeActions{permissions: `{"checks":"read"}`, grantOn: 2, apps: map[string]string{"77": "github-actions"}}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("fresh token without the grant: %v", err)
	}
	// Still fresh: no new mint.
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); !errors.Is(err, ErrActionsForbidden) || f.mints != 1 {
		t.Fatalf("fresh token, again: %v (mints %d)", err, f.mints)
	}
	// Age the cached token past staleTokenAge: the next call re-mints, and
	// the new token carries the grant.
	key := tokenCacheKey(actionsLink.InstallationID, []int64{actionsLink.RepoID})
	p.mu.Lock()
	c := p.tokens[key]
	c.mintedAt = c.mintedAt.Add(-2 * staleTokenAge)
	p.tokens[key] = c
	p.mu.Unlock()
	if err := p.RerunActionsRun(ctx, actionsLink, 5000, true); err != nil || f.mints != 2 {
		t.Fatalf("after the grant: %v (mints %d)", err, f.mints)
	}
}

func TestLocalActions(t *testing.T) {
	root := t.TempDir()
	p := &localProvider{root: root}
	ctx := context.Background()
	job, err := p.ActionsJobForCheckRun(ctx, actionsLink, 41)
	if err != nil || job.RunID != 41 {
		t.Fatalf("local job = %+v, %v", job, err)
	}
	if err := p.RerunActionsRun(ctx, actionsLink, 41, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "acme", "site.actions")
	if b, _ := os.ReadFile(filepath.Join(dir, "reruns")); string(b) != "41 failed\n" {
		t.Fatalf("reruns log = %q", b)
	}
	if err := p.CancelActionsRun(ctx, actionsLink, 41); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "cancels")); string(b) != "41\n" {
		t.Fatalf("cancels log = %q", b)
	}
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat", nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "dispatches")); string(b) != "ci.yml feat\n" {
		t.Fatalf("dispatches log = %q", b)
	}
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat", map[string]string{"request": "01REQ"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "dispatch-inputs")); string(b) != `{"inputs":{"request":"01REQ"},"ref":"feat","workflow":"ci.yml"}`+"\n" {
		t.Fatalf("dispatch-inputs log = %q", b)
	}
	if err := os.WriteFile(filepath.Join(dir, "third-party"), []byte("41\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ActionsJobForCheckRun(ctx, actionsLink, 41); !errors.Is(err, ErrNotActionsJob) {
		t.Fatalf("listed third-party: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forbidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.RerunActionsRun(ctx, actionsLink, 41, true); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("local forbidden: %v", err)
	}
	if err := p.DispatchWorkflowInputs(ctx, actionsLink, "ci.yml", "feat", nil); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("local forbidden dispatch: %v", err)
	}
}

var (
	_ ActionsRunner    = (*gitHubProvider)(nil)
	_ ActionsRunner    = (*localProvider)(nil)
	_ ActionsRunLister = (*gitHubProvider)(nil)
	_ ActionsRunLister = (*localProvider)(nil)
)

// The runs on a commit come from the runs list filtered by head_sha; a
// token without Actions is ErrActionsForbidden.
func TestListActionsRuns(t *testing.T) {
	f := &fakeActions{permissions: `{"actions":"write"}`}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	got, err := p.ListActionsRuns(ctx, actionsLink, "abc123")
	if err != nil || len(got) != 2 || got[0].ID != 7001 || got[0].Event != "workflow_dispatch" || got[0].Status != "in_progress" ||
		got[0].Path != ".github/workflows/ci.yml" || got[0].HeadBranch != "feat" || got[0].HTMLURL == "" || got[1].Conclusion != "cancelled" {
		t.Fatalf("ListActionsRuns = %+v, %v", got, err)
	}
	if got, err := p.ListActionsRuns(ctx, actionsLink, "def456"); err != nil || len(got) != 0 {
		t.Fatalf("no runs: %+v, %v", got, err)
	}
	f.listStatus = http.StatusForbidden
	if _, err := p.ListActionsRuns(ctx, actionsLink, "abc123"); !errors.Is(err, ErrActionsForbidden) {
		t.Fatalf("403: %v; want ErrActionsForbidden", err)
	}
}

func TestLocalListActionsRuns(t *testing.T) {
	root := t.TempDir()
	p := &localProvider{root: root}
	ctx := context.Background()
	if got, err := p.ListActionsRuns(ctx, actionsLink, "abc123"); err != nil || got != nil {
		t.Fatalf("no file: %+v, %v", got, err)
	}
	dir := filepath.Join(root, "acme", "site.actions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs-abc123.json"), []byte(`[{"id":9,"status":"queued","head_sha":"abc123"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := p.ListActionsRuns(ctx, actionsLink, "abc123"); err != nil || len(got) != 1 || got[0].Status != "queued" {
		t.Fatalf("listed: %+v, %v", got, err)
	}
	if err := p.CancelActionsRun(ctx, actionsLink, 9); err != nil {
		t.Fatal(err)
	}
	if got, err := p.ListActionsRuns(ctx, actionsLink, "abc123"); err != nil || len(got) != 1 || got[0].Status != "completed" || got[0].Conclusion != "cancelled" {
		t.Fatalf("after cancel: %+v, %v", got, err)
	}
}

func TestListAllCheckRuns(t *testing.T) {
	f := &fakeActions{}
	p := newTestGHProvider(t, f.server(t).URL)
	got, err := p.ListAllCheckRuns(context.Background(), actionsLink, "abc123")
	if err != nil || len(got) != 2 || got[1].Conclusion != "success" || got[1].ID != 10 || got[1].FromFork {
		t.Fatalf("ListAllCheckRuns = %+v, %v", got, err)
	}
}

// A job's steps come from the jobs API; no job is ErrNotActionsJob, and
// any other refusal keeps its status for the caller to sort.
func TestActionsJobSteps(t *testing.T) {
	f := &fakeActions{permissions: `{"actions":"write"}`, jobSteps: `[
		{"number":1,"name":"Set up job","status":"completed","conclusion":"success"},
		{"number":12,"name":"Run sqlc-dev/setup-sqlc@v5","status":"completed","conclusion":"failure"}]`}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	got, err := p.ActionsJobSteps(ctx, actionsLink, 77)
	if err != nil || len(got) != 2 || got[1] != (ActionsStep{Number: 12, Name: "Run sqlc-dev/setup-sqlc@v5", Status: "completed", Conclusion: "failure"}) {
		t.Fatalf("ActionsJobSteps = %+v, %v", got, err)
	}
	f.jobStatus = http.StatusNotFound
	if _, err := p.ActionsJobSteps(ctx, actionsLink, 77); !errors.Is(err, ErrNotActionsJob) {
		t.Fatalf("404: %v; want ErrNotActionsJob", err)
	}
	f.jobStatus = http.StatusBadGateway
	var refusal *ActionsRefusal
	if _, err := p.ActionsJobSteps(ctx, actionsLink, 77); !errors.As(err, &refusal) || refusal.Status != http.StatusBadGateway {
		t.Fatalf("502: %v; want an ActionsRefusal with the status", err)
	}
}

// In local mode a job's steps come from a file a test writes; without one
// there are none to read, and an empty list is a job that never ran.
func TestLocalActionsJobSteps(t *testing.T) {
	root := t.TempDir()
	p := &localProvider{root: root}
	ctx := context.Background()
	if _, err := p.ActionsJobSteps(ctx, actionsLink, 41); !errors.Is(err, ErrNotActionsJob) {
		t.Fatalf("no steps file: %v; want ErrNotActionsJob", err)
	}
	dir := filepath.Join(root, "acme", "site.actions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "steps-41.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := p.ActionsJobSteps(ctx, actionsLink, 41); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty steps file: %#v, %v; want an empty list", got, err)
	}
}

var (
	_ CheckRunHistory       = (*gitHubProvider)(nil)
	_ CheckRunHistory       = (*localProvider)(nil)
	_ ActionsJobStepsReader = (*gitHubProvider)(nil)
	_ ActionsJobStepsReader = (*localProvider)(nil)
)
