package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRailway answers the GraphQL operations proddeploy sends.
type fakeRailway struct {
	t *testing.T

	mu sync.Mutex
	// prod is the commit of the newest up deployment ("" for none).
	prod string
	// statuses are the statuses each deployment reports, one per read; the
	// last one repeats.
	statuses map[string][]string
	// commits are the deployments' commits.
	commits map[string]string
	// recent is the newest-first deployment list, for replacement lookups.
	recent []string
	// deployed are the commits deploy was asked for.
	deployed []string
	// cancelled are the deployments cancel was asked for.
	cancelled []string
	// served are the statuses each deployment's reads were answered with.
	served map[string][]string
	// failDeploy makes the deploy mutation return a GraphQL error.
	failDeploy string
	// readErrors makes the next N deployment reads fail with HTTP 502.
	readErrors int
	// tokenEnv is the environment the token belongs to ("" means "env").
	tokenEnv string
	// vars are the service's variables; varsErr makes their query fail.
	// sealed are listed too, with a null value, as Railway lists them.
	vars    map[string]string
	sealed  []string
	varsErr string
	// varsRaw, when set, is answered as is with HTTP 502.
	varsRaw string
}

func newFakeRailway(t *testing.T) (*fakeRailway, *Railway) {
	f := &fakeRailway{t: t, statuses: map[string][]string{}, commits: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &Railway{
		Endpoint: srv.URL, Token: "tok",
		ProjectID: "proj", EnvironmentID: "env", ServiceID: "svc",
	}
}

func (f *fakeRailway) node(id string) map[string]any {
	st := f.statuses[id]
	status := "SUCCESS"
	if len(st) > 0 {
		status = st[0]
	}
	return map[string]any{
		"id": id, "status": status, "createdAt": time.Now().Format(time.RFC3339),
		"meta": map[string]any{"commitHash": f.commits[id]},
	}
}

func (f *fakeRailway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := r.Header.Get("Project-Access-Token"); got != "tok" {
		http.Error(w, `{"errors":[{"message":"Not Authorized"}]}`, http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("a project token must not be sent as Authorization")
	}
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Fatalf("decode request: %v", err)
	}
	reply := func(data any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	switch {
	case strings.Contains(req.Query, "projectToken"):
		env := "env"
		if f.tokenEnv != "" {
			env = f.tokenEnv
		}
		reply(map[string]any{"projectToken": map[string]any{"projectId": "proj", "environmentId": env}})
	case strings.Contains(req.Query, "variables("):
		for k, want := range map[string]string{"projectId": "proj", "environmentId": "env", "serviceId": "svc"} {
			if req.Variables[k] != want {
				f.t.Errorf("variables %s = %v, want %s", k, req.Variables[k], want)
			}
		}
		if f.varsRaw != "" {
			http.Error(w, f.varsRaw, http.StatusBadGateway)
			return
		}
		if f.varsErr != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": f.varsErr}}})
			return
		}
		listed := map[string]any{}
		for k, v := range f.vars {
			listed[k] = v
		}
		for _, k := range f.sealed {
			listed[k] = nil
		}
		if f.vars == nil && f.sealed == nil {
			listed = nil
		}
		reply(map[string]any{"variables": listed})
	case strings.Contains(req.Query, "serviceInstanceDeployV2("):
		for k, want := range map[string]string{"serviceId": "svc", "environmentId": "env"} {
			if req.Variables[k] != want {
				f.t.Errorf("deploy %s = %v, want %s", k, req.Variables[k], want)
			}
		}
		if f.failDeploy != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": f.failDeploy}}})
			return
		}
		sha, _ := req.Variables["commitSha"].(string)
		f.deployed = append(f.deployed, sha)
		id := fmt.Sprintf("dep-%d", len(f.deployed))
		f.commits[id] = sha
		f.recent = append([]string{id}, f.recent...)
		reply(map[string]any{"serviceInstanceDeployV2": id})
	case strings.Contains(req.Query, "deploymentCancel("):
		id, _ := req.Variables["id"].(string)
		f.cancelled = append(f.cancelled, id)
		f.statuses[id] = []string{"REMOVED"}
		reply(map[string]any{"deploymentCancel": true})
	case strings.Contains(req.Query, "deployment(id:"):
		if f.readErrors > 0 {
			f.readErrors--
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		id, _ := req.Variables["id"].(string)
		n := f.node(id)
		if f.served == nil {
			f.served = map[string][]string{}
		}
		f.served[id] = append(f.served[id], n["status"].(string))
		if st := f.statuses[id]; len(st) > 1 {
			f.statuses[id] = st[1:]
		}
		reply(map[string]any{"deployment": n})
	case strings.Contains(req.Query, "deployments("):
		in, _ := req.Variables["input"].(map[string]any)
		for k, want := range map[string]string{"projectId": "proj", "environmentId": "env", "serviceId": "svc"} {
			if in[k] != want {
				f.t.Errorf("deployments input %s = %v, want %s", k, in[k], want)
			}
		}
		var edges []map[string]any
		if _, filtered := in["status"]; filtered {
			if f.prod != "" {
				edges = append(edges, map[string]any{"node": map[string]any{
					"id": "prod", "status": "SUCCESS", "createdAt": time.Now().Format(time.RFC3339),
					"meta": map[string]any{"commitHash": f.prod},
				}})
			}
		} else {
			for _, id := range f.recent {
				edges = append(edges, map[string]any{"node": f.node(id)})
			}
		}
		reply(map[string]any{"deployments": map[string]any{"edges": edges}})
	default:
		f.t.Errorf("unexpected query %q", req.Query)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}
}

// sawServed waits until a read of deployment id was answered with
// status. With then, it waits for the next read after that one too: the
// wait handles a status (Log, OnStatus) before it reads again, so by then
// the status has been acted on.
func (f *fakeRailway) sawServed(id, status string, then bool) {
	for {
		f.mu.Lock()
		served := f.served[id]
		f.mu.Unlock()
		if i := slices.Index(served, status); i >= 0 && (!then || len(served) > i+1) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// setStatuses sets the statuses deployment id reports.
func (f *fakeRailway) setStatuses(id string, statuses ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[id] = statuses
}

// takeCancelled returns the deployments cancelled so far and forgets them.
func (f *fakeRailway) takeCancelled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cancelled
	f.cancelled = nil
	return c
}

func quickWait(t *testing.T) Wait {
	return Wait{Timeout: 5 * time.Second, Poll: time.Millisecond, Log: t.Logf}
}

func TestProductionCommit(t *testing.T) {
	f, rw := newFakeRailway(t)
	got, err := rw.ProductionCommit(context.Background())
	if err != nil || got != "" {
		t.Fatalf("no deployments: got %q, %v", got, err)
	}
	f.prod = shaProd
	got, err = rw.ProductionCommit(context.Background())
	if err != nil || got != shaProd {
		t.Fatalf("got %q, %v; want %s", got, err, shaProd)
	}
}

func TestProductionCommitBadToken(t *testing.T) {
	_, rw := newFakeRailway(t)
	rw.Token = "wrong"
	if _, err := rw.ProductionCommit(context.Background()); err == nil || !strings.Contains(err.Error(), "Not Authorized") {
		t.Fatalf("err = %v, want the API's refusal", err)
	}
}

func TestVariables(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.vars = map[string]string{"GITSTACK_STORAGE": "off", "GITSTACK_SECRET_KEY": "k"}
	got, err := rw.Variables(context.Background())
	if err != nil || len(got) != 2 || got["GITSTACK_STORAGE"] != "off" {
		t.Fatalf("got %v, %v", got, err)
	}
	// A sealed variable comes back as a null; it is left out, so the
	// config check fills it in rather than reading it as empty.
	f.sealed = []string{"GITSTACK_SECRET_KEY"}
	f.vars = map[string]string{"GITSTACK_STORAGE": "off"}
	got, err = rw.Variables(context.Background())
	if _, listed := got["GITSTACK_SECRET_KEY"]; err != nil || listed || got["GITSTACK_STORAGE"] != "off" {
		t.Fatalf("sealed: got %v, %v", got, err)
	}
	f.vars, f.sealed = nil, nil
	if _, err := rw.Variables(context.Background()); err == nil {
		t.Fatal("no variables: want an error")
	}
	f.varsErr = "Not Authorized"
	if _, err := rw.Variables(context.Background()); err == nil || !strings.Contains(err.Error(), "Not Authorized") {
		t.Fatalf("refused: err = %v", err)
	}
	// A body that is not GraphQL is never echoed: it may hold values.
	f.varsRaw = `GITSTACK_SECRET_KEY=leaked-value`
	if _, err := rw.Variables(context.Background()); err == nil || strings.Contains(err.Error(), "leaked-value") || !strings.Contains(err.Error(), "withheld") {
		t.Fatalf("raw body: err = %v", err)
	}
}

func TestCheckToken(t *testing.T) {
	f, rw := newFakeRailway(t)
	if err := rw.CheckToken(context.Background()); err != nil {
		t.Fatalf("matching token: %v", err)
	}
	f.tokenEnv = "staging"
	if err := rw.CheckToken(context.Background()); err == nil || !strings.Contains(err.Error(), "environment staging") {
		t.Fatalf("token for another environment: err = %v", err)
	}
	rw.Token = "wrong"
	if err := rw.CheckToken(context.Background()); err == nil || !strings.Contains(err.Error(), "not accept") {
		t.Fatalf("rejected token: err = %v", err)
	}
}

func TestDeployAndWait(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.statuses["dep-1"] = []string{"INITIALIZING", "BUILDING", "DEPLOYING", "SUCCESS"}
	id, err := rw.Deploy(context.Background(), shaTip)
	if err != nil {
		t.Fatal(err)
	}
	if id != "dep-1" || len(f.deployed) != 1 || f.deployed[0] != shaTip {
		t.Fatalf("deploy: id %q, deployed %v", id, f.deployed)
	}
	if err := rw.WaitFor(context.Background(), id, quickWait(t)); err != nil {
		t.Fatalf("wait: %v", err)
	}
}

func TestDeployRefused(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.failDeploy = "Commit not found"
	if _, err := rw.Deploy(context.Background(), shaTip); err == nil || !strings.Contains(err.Error(), "Commit not found") {
		t.Fatalf("err = %v, want Railway's message", err)
	}
}

func TestWaitFailures(t *testing.T) {
	for _, final := range []string{"FAILED", "CRASHED"} {
		t.Run(final, func(t *testing.T) {
			f, rw := newFakeRailway(t)
			f.statuses["dep-1"] = []string{"BUILDING", final}
			f.commits["dep-1"] = shaTip
			err := rw.WaitFor(context.Background(), "dep-1", quickWait(t))
			if err == nil || !strings.Contains(err.Error(), final) {
				t.Fatalf("err = %v, want %s", err, final)
			}
		})
	}
}

func TestWaitTimeout(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.statuses["dep-1"] = []string{"BUILDING"}
	w := quickWait(t)
	w.Timeout = 50 * time.Millisecond
	err := rw.WaitFor(context.Background(), "dep-1", w)
	if err == nil || !strings.Contains(err.Error(), "still BUILDING") {
		t.Fatalf("err = %v, want a timeout naming the status", err)
	}
}

func TestWaitCancelled(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.statuses["dep-1"] = []string{"BUILDING"}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	err := rw.WaitFor(ctx, "dep-1", quickWait(t))
	if err == nil || !strings.Contains(err.Error(), "stopped waiting") {
		t.Fatalf("err = %v, want a cancellation, not a timeout", err)
	}
}

func TestWaitRidesOutReadErrors(t *testing.T) {
	f, rw := newFakeRailway(t)
	f.statuses["dep-1"] = []string{"BUILDING", "SUCCESS"}
	f.readErrors = maxReadFailures - 1
	if err := rw.WaitFor(context.Background(), "dep-1", quickWait(t)); err != nil {
		t.Fatalf("wait: %v", err)
	}
	f.statuses["dep-2"] = []string{"BUILDING"}
	f.readErrors = maxReadFailures
	if err := rw.WaitFor(context.Background(), "dep-2", quickWait(t)); err == nil {
		t.Fatal("wait succeeded through more failed reads than allowed")
	}
}

func TestWaitReplaced(t *testing.T) {
	for _, status := range gone {
		t.Run(status, func(t *testing.T) {
			f, rw := newFakeRailway(t)
			f.statuses["dep-1"] = []string{"BUILDING", status}
			err := rw.WaitFor(context.Background(), "dep-1", quickWait(t))
			if err == nil || !strings.Contains(err.Error(), status) {
				t.Fatalf("err = %v, want a failure naming %s", err, status)
			}
		})
	}
}
