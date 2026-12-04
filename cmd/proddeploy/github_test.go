package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeGitHub serves the ci.yml run listing and run attempts.
type fakeGitHub struct {
	runs []workflowRun
	// attempts are earlier attempts' conclusions, by run id and attempt.
	attempts map[string]string
}

func newFakeGitHub(t *testing.T, f *fakeGitHub) *GitHub {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghtok" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/repos/o/r/actions/workflows/ci.yml/runs":
			if r.URL.Query().Get("branch") != "main" {
				t.Errorf("listing runs without branch=main: %s", r.URL)
			}
			sha := r.URL.Query().Get("head_sha")
			var out []workflowRun
			for _, run := range f.runs {
				if run.HeadSHA == sha {
					out = append(out, run)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": out})
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/runs/"):
			c, ok := f.attempts[strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/runs/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(workflowRun{Conclusion: c})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &GitHub{API: srv.URL, Repo: "o/r", Token: "ghtok"}
}

func pushRun(id int64, sha, conclusion string, attempt int) workflowRun {
	status := "completed"
	if conclusion == "" {
		status = "in_progress"
	}
	return workflowRun{ID: id, Event: "push", HeadBranch: "main", HeadSHA: sha, Status: status, Conclusion: conclusion, RunAttempt: attempt}
}

func TestCIStatus(t *testing.T) {
	scheduled := pushRun(9, shaTip, "success", 1)
	scheduled.Event = "schedule"
	pr := pushRun(10, shaTip, "success", 1)
	pr.Event = "pull_request"
	tests := []struct {
		name     string
		runs     []workflowRun
		attempts map[string]string
		want     CIState
	}{
		{"no runs", nil, nil, CIFailed},
		{"green push run", []workflowRun{pushRun(1, shaTip, "success", 1)}, nil, CIPassed},
		{"red push run", []workflowRun{pushRun(1, shaTip, "failure", 1)}, nil, CIFailed},
		{"cancelled push run", []workflowRun{pushRun(1, shaTip, "cancelled", 1)}, nil, CIFailed},
		{"running push run", []workflowRun{pushRun(1, shaTip, "", 1)}, nil, CIRunning},
		{"re-run in progress of a red first attempt", []workflowRun{pushRun(1, shaTip, "", 2)}, map[string]string{"1/attempts/1": "failure"}, CIRunning},
		{"a running run beside a red one", []workflowRun{pushRun(1, shaTip, "failure", 1), pushRun(2, shaTip, "", 1)}, nil, CIRunning},
		{"green re-run of a red first attempt", []workflowRun{pushRun(1, shaTip, "success", 2)}, nil, CIPassed},
		{"red re-run of a green first attempt", []workflowRun{pushRun(1, shaTip, "failure", 2)}, map[string]string{"1/attempts/1": "success"}, CIPassed},
		{"red in every attempt", []workflowRun{pushRun(1, shaTip, "failure", 3)}, map[string]string{"1/attempts/1": "failure", "1/attempts/2": "cancelled"}, CIFailed},
		{"a scheduled run does not count", []workflowRun{scheduled}, nil, CIFailed},
		{"a pull request run does not count", []workflowRun{pr}, nil, CIFailed},
		{"another commit's run does not count", []workflowRun{pushRun(1, shaNew, "success", 1)}, nil, CIFailed},
		{"one green run among red ones", []workflowRun{pushRun(1, shaTip, "failure", 1), pushRun(2, shaTip, "success", 1)}, nil, CIPassed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub(t, &fakeGitHub{runs: tt.runs, attempts: tt.attempts})
			got, err := gh.CIStatus(context.Background(), shaTip)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("CIStatus = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCIStatusBadToken(t *testing.T) {
	gh := newFakeGitHub(t, &fakeGitHub{})
	gh.Token = "wrong"
	if _, err := gh.CIStatus(context.Background(), shaTip); err == nil || !strings.Contains(err.Error(), fmt.Sprint(http.StatusUnauthorized)) {
		t.Fatalf("err = %v, want the HTTP 401", err)
	}
}

// statuses returns a CIStatus stand-in that reports states in order, then
// repeats the last one.
func statuses(states ...CIState) (func(context.Context, string) (CIState, error), *int) {
	calls := 0
	return func(context.Context, string) (CIState, error) {
		s := states[min(calls, len(states)-1)]
		calls++
		return s, nil
	}, &calls
}

func TestWaitForCI(t *testing.T) {
	tests := []struct {
		name      string
		states    []CIState
		timeout   time.Duration
		want      bool
		wantCalls int
	}{
		{"passed", []CIState{CIPassed}, time.Minute, true, 1},
		{"failed", []CIState{CIFailed}, time.Minute, false, 1},
		{"running, then passed", []CIState{CIRunning, CIRunning, CIPassed}, time.Minute, true, 3},
		{"running, then failed", []CIState{CIRunning, CIFailed}, time.Minute, false, 2},
		{"still running at the deadline", []CIState{CIRunning}, 0, false, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, calls := statuses(tt.states...)
			got, err := WaitForCI(context.Background(), status, shaTip, CIWait{Timeout: tt.timeout, Poll: time.Millisecond, Log: func(string, ...any) {}})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || *calls != tt.wantCalls {
				t.Fatalf("WaitForCI = %v after %d reads, want %v after %d", got, *calls, tt.want, tt.wantCalls)
			}
		})
	}
}
