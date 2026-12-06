package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// GitHub reads Actions runs through the REST API with the job's
// GITHUB_TOKEN (actions: read).
type GitHub struct {
	API   string // https://api.github.com, or GITHUB_API_URL
	Repo  string // owner/name
	Token string
	HTTP  *http.Client
}

type workflowRun struct {
	ID         int64  `json:"id"`
	Event      string `json:"event"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunAttempt int    `json:"run_attempt"`
}

// ciEvents are the ci runs on main that test the commit: a dispatch, which
// is GitStack's request for main's push(p) checks after a land
// (.gitstack/policy.star) or a person running ci on main by hand, and the
// push runs ci.yml started before requests. A scheduled run only scans
// dependencies, so its success says nothing about the commit.
var ciEvents = map[string]bool{"push": true, "workflow_dispatch": true}

// CIState is where a commit's ci runs on main stand.
type CIState int

const (
	// CIFailed: no run passed and none is still going, or there is no run.
	CIFailed CIState = iota
	// CIRunning: no run passed yet, and one is queued or in progress.
	CIRunning
	// CIPassed: a run passed, in some attempt.
	CIPassed
)

// CIStatus reads sha's ci.yml runs on main. A run passes if any attempt
// did: a run whose latest attempt failed still counts if an earlier
// attempt of it passed.
func (g *GitHub) CIStatus(ctx context.Context, sha string) (CIState, error) {
	q := url.Values{"head_sha": {sha}, "branch": {"main"}, "per_page": {"100"}}
	var list struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	if err := g.get(ctx, "/repos/"+g.Repo+"/actions/workflows/ci.yml/runs?"+q.Encode(), &list); err != nil {
		return CIFailed, err
	}
	state := CIFailed
	for _, run := range list.Runs {
		if run.HeadSHA != sha || run.HeadBranch != "main" || !ciEvents[run.Event] {
			continue
		}
		if run.Conclusion == "success" {
			return CIPassed, nil
		}
		for n := 1; n < run.RunAttempt; n++ {
			var attempt workflowRun
			if err := g.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d", g.Repo, run.ID, n), &attempt); err != nil {
				return CIFailed, err
			}
			if attempt.Conclusion == "success" {
				return CIPassed, nil
			}
		}
		if run.Status != "" && run.Status != "completed" {
			state = CIRunning
		}
	}
	return state, nil
}

// CIWait is how WaitForCI polls.
type CIWait struct {
	Timeout time.Duration
	Poll    time.Duration
	Log     func(string, ...any)
}

// WaitForCI reports whether sha's ci on main passed. While a run is still
// going it waits for it, so a deploy started right after a land deploys
// once CI is green instead of refusing. It gives up after w.Timeout and
// reports false.
func WaitForCI(ctx context.Context, status func(context.Context, string) (CIState, error), sha string, w CIWait) (bool, error) {
	deadline := time.Now().Add(w.Timeout)
	logged := false
	for {
		state, err := status(ctx, sha)
		if err != nil {
			return false, err
		}
		switch {
		case state == CIPassed:
			return true, nil
		case state == CIFailed:
			return false, nil
		case time.Now().After(deadline):
			w.Log("::warning::ci on main for %s is still running after %s; giving up", short(sha), w.Timeout)
			return false, nil
		}
		if !logged {
			w.Log("ci on main for %s is still running; waiting up to %s for it", short(sha), w.Timeout)
			logged = true
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(w.Poll):
		}
	}
}

func (g *GitHub) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.API+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	client := g.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github: GET %s: HTTP %d: %.200s", path, resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}
