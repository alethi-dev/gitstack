package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

// railwayEndpoint is Railway's public GraphQL API.
const railwayEndpoint = "https://backboard.railway.com/graphql/v2"

// Railway talks to one service in one environment through Railway's public
// GraphQL API, authenticated by a project token
// (https://docs.railway.com/integrations/api#project-token).
type Railway struct {
	Endpoint      string
	Token         string
	ProjectID     string
	EnvironmentID string
	ServiceID     string
	HTTP          *http.Client
}

// Deployment is the part of a Railway deployment the deploy reads.
type Deployment struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Meta      struct {
		CommitHash string `json:"commitHash"`
	} `json:"meta"`
}

// Commit is the commit the deployment was built from.
func (d Deployment) Commit() string { return d.Meta.CommitHash }

// Deployment statuses (Railway's DeploymentStatus enum) the wait treats as
// final. Every other status (INITIALIZING, QUEUED, WAITING, BUILDING,
// DEPLOYING, NEEDS_APPROVAL) is still on its way.
const (
	statusSuccess = "SUCCESS"
	statusFailed  = "FAILED"
	statusCrashed = "CRASHED"
)

// gone are the statuses of a deployment that will never run because
// another one replaced it or Railway dropped it.
var gone = []string{"REMOVED", "REMOVING", "SKIPPED"}

// beforeLive are the statuses of a deployment that has not started its
// server yet: cancelling it leaves production as it was. From DEPLOYING
// on, Railway is starting the new server, and with a volume attached it
// has already stopped the old one.
var beforeLive = []string{"INITIALIZING", "QUEUED", "WAITING", "BUILDING", "NEEDS_APPROVAL"}

// do runs one GraphQL operation and decodes its data into out.
func (r *Railway) do(ctx context.Context, query string, vars map[string]any, out any) error {
	return r.call(ctx, query, vars, out, true)
}

// call is do; echo false keeps the response body out of every error,
// for a response that may hold variable values.
func (r *Railway) call(ctx context.Context, query string, vars map[string]any, out any, echo bool) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// Project tokens use this header, not Authorization: Bearer.
	req.Header.Set("Project-Access-Token", r.Token)
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	shown := func() string {
		if !echo {
			return "(response body withheld: it may hold variable values)"
		}
		return fmt.Sprintf("%.200s", raw)
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("railway: HTTP %d: %s", resp.StatusCode, shown())
	}
	if len(env.Errors) > 0 {
		msgs := make([]string, 0, len(env.Errors))
		for _, e := range env.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("railway: HTTP %d: %v", resp.StatusCode, msgs)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("railway: HTTP %d: %s", resp.StatusCode, shown())
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		// A type error names a field, never the data; say so plainly.
		return fmt.Errorf("railway: unexpected response data (HTTP %d)", resp.StatusCode)
	}
	return nil
}

const tokenQuery = `query { projectToken { projectId environmentId } }`

// CheckToken confirms the token is a project token for this project and
// environment, so a wrong token fails with a message that says so instead
// of a bare authorization error later.
func (r *Railway) CheckToken(ctx context.Context) error {
	var out struct {
		ProjectToken struct {
			ProjectID     string `json:"projectId"`
			EnvironmentID string `json:"environmentId"`
		} `json:"projectToken"`
	}
	if err := r.do(ctx, tokenQuery, nil, &out); err != nil {
		return fmt.Errorf("railway did not accept RAILWAY_TOKEN as a project token: %w", err)
	}
	if got := out.ProjectToken; got.ProjectID != r.ProjectID || got.EnvironmentID != r.EnvironmentID {
		return fmt.Errorf("RAILWAY_TOKEN is for project %s, environment %s; the deploy needs a token for project %s, environment %s",
			got.ProjectID, got.EnvironmentID, r.ProjectID, r.EnvironmentID)
	}
	return nil
}

func (r *Railway) listInput(statuses []string) map[string]any {
	in := map[string]any{
		"projectId":     r.ProjectID,
		"environmentId": r.EnvironmentID,
		"serviceId":     r.ServiceID,
	}
	if len(statuses) > 0 {
		in["status"] = map[string]any{"in": statuses}
	}
	return in
}

const deploymentsQuery = `query deployments($input: DeploymentListInput!, $first: Int) {
  deployments(input: $input, first: $first) {
    edges { node { id status createdAt meta } }
  }
}`

// Deployments lists the service's newest deployments, newest first,
// optionally only those in the given statuses.
func (r *Railway) Deployments(ctx context.Context, first int, statuses ...string) ([]Deployment, error) {
	var out struct {
		Deployments struct {
			Edges []struct {
				Node Deployment `json:"node"`
			} `json:"edges"`
		} `json:"deployments"`
	}
	if err := r.do(ctx, deploymentsQuery, map[string]any{"input": r.listInput(statuses), "first": first}, &out); err != nil {
		return nil, err
	}
	ds := make([]Deployment, 0, len(out.Deployments.Edges))
	for _, e := range out.Deployments.Edges {
		ds = append(ds, e.Node)
	}
	return ds, nil
}

// ProductionCommit is the commit production runs: that of the newest
// deployment that is up (SUCCESS, or SLEEPING) or was up and crashed.
// A FAILED deployment never replaced the one before it, and one still
// building has not yet, so neither counts. "" means Railway has none.
func (r *Railway) ProductionCommit(ctx context.Context) (string, error) {
	ds, err := r.Deployments(ctx, 1, statusSuccess, "SLEEPING", statusCrashed)
	if err != nil {
		return "", err
	}
	if len(ds) == 0 {
		return "", nil
	}
	if ds[0].Commit() == "" {
		return "", fmt.Errorf("railway: deployment %s names no commit", ds[0].ID)
	}
	return ds[0].Commit(), nil
}

const variablesQuery = `query variables($projectId: String!, $environmentId: String!, $serviceId: String) {
  variables(projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId)
}`

// Variables are the service's variables in the environment, with
// references resolved, as the next deployment gets them
// (https://docs.railway.com/integrations/api/manage-variables). They hold
// secrets: the deploy keeps them in this process and hands them only to
// the config check's environment, never to its output.
//
// Railway lists a sealed variable by name with a null value. It is left
// out here, so the config check gives it a placeholder (withSealed): read
// into a string, the null would be an empty value, which the check would
// take for a variable that is set and empty.
func (r *Railway) Variables(ctx context.Context) (map[string]string, error) {
	var out struct {
		Variables map[string]*string `json:"variables"`
	}
	err := r.call(ctx, variablesQuery, map[string]any{
		"projectId":     r.ProjectID,
		"environmentId": r.EnvironmentID,
		"serviceId":     r.ServiceID,
	}, &out, false)
	if err != nil {
		return nil, err
	}
	if len(out.Variables) == 0 {
		return nil, errors.New("railway: the service has no variables")
	}
	vars := make(map[string]string, len(out.Variables))
	for k, v := range out.Variables {
		if v != nil {
			vars[k] = *v
		}
	}
	return vars, nil
}

const deployMutation = `mutation serviceInstanceDeployV2($serviceId: String!, $environmentId: String!, $commitSha: String!) {
  serviceInstanceDeployV2(serviceId: $serviceId, environmentId: $environmentId, commitSha: $commitSha)
}`

// Deploy builds and deploys commit sha from the service's connected GitHub
// repo and returns the new deployment's id
// (https://docs.railway.com/integrations/api/manage-services#deploy-a-service).
// Railway refuses a SHA its GitHub repo does not have.
func (r *Railway) Deploy(ctx context.Context, sha string) (string, error) {
	var out struct {
		ID string `json:"serviceInstanceDeployV2"`
	}
	err := r.do(ctx, deployMutation, map[string]any{
		"serviceId":     r.ServiceID,
		"environmentId": r.EnvironmentID,
		"commitSha":     sha,
	}, &out)
	if err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("railway: deploy returned no deployment id")
	}
	return out.ID, nil
}

const cancelMutation = `mutation deploymentCancel($id: String!) {
  deploymentCancel(id: $id)
}`

// Cancel stops deployment id, which ends a build before it goes live.
func (r *Railway) Cancel(ctx context.Context, id string) error {
	var out struct {
		OK bool `json:"deploymentCancel"`
	}
	if err := r.do(ctx, cancelMutation, map[string]any{"id": id}, &out); err != nil {
		return err
	}
	if !out.OK {
		return fmt.Errorf("railway: deploymentCancel %s returned false", id)
	}
	return nil
}

const deploymentQuery = `query deployment($id: String!) {
  deployment(id: $id) { id status createdAt meta }
}`

// Deployment reads one deployment.
func (r *Railway) Deployment(ctx context.Context, id string) (Deployment, error) {
	var out struct {
		Deployment Deployment `json:"deployment"`
	}
	err := r.do(ctx, deploymentQuery, map[string]any{"id": id}, &out)
	return out.Deployment, err
}

// Wait is how a deploy waits for its deployment.
type Wait struct {
	Timeout time.Duration
	Poll    time.Duration
	// Log gets one line per status change.
	Log func(format string, args ...any)
	// OnStatus, when set, gets each new status after Log.
	OnStatus func(status string)
}

// maxReadFailures is how many reads in a row may fail before the wait
// gives up. A deployment takes minutes; one dropped poll says nothing.
const maxReadFailures = 5

// WaitFor waits until deployment id is up. It fails when the deployment
// fails, crashes or is replaced before it comes up, or when the timeout
// passes.
func (r *Railway) WaitFor(ctx context.Context, id string, w Wait) error {
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	last, failures := "", 0
	for {
		d, err := r.Deployment(ctx, id)
		switch {
		case err != nil && ctx.Err() != nil:
			return stopped(ctx, id, last, w.Timeout)
		case err != nil:
			failures++
			if failures >= maxReadFailures {
				return fmt.Errorf("reading deployment %s: %w", id, err)
			}
			w.Log("reading deployment %s failed (%d of %d): %v", id, failures, maxReadFailures, err)
		default:
			failures = 0
			if d.Status != last {
				w.Log("deployment %s: %s", id, d.Status)
				last = d.Status
				if w.OnStatus != nil {
					w.OnStatus(d.Status)
				}
			}
			switch {
			case d.Status == statusSuccess:
				return nil
			case d.Status == statusFailed || d.Status == statusCrashed:
				return fmt.Errorf("deployment %s %s", id, d.Status)
			case slices.Contains(gone, d.Status):
				return fmt.Errorf("deployment %s was %s before it came up; another deploy replaced it", id, d.Status)
			}
		}
		select {
		case <-ctx.Done():
			return stopped(ctx, id, last, w.Timeout)
		case <-time.After(w.Poll):
		}
	}
}

// stopped is the error for a wait cut short: by its timeout, or by the job
// being cancelled.
func stopped(ctx context.Context, id, last string, timeout time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("deployment %s still %s after %s", id, orNone(last), timeout)
	}
	return fmt.Errorf("stopped waiting for deployment %s (still %s): %w", id, orNone(last), ctx.Err())
}

func orNone(status string) string {
	if status == "" {
		return "unread"
	}
	return status
}
