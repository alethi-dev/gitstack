package review

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunChecksRunPrintsStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		already bool
		want    string
	}{
		{"new", false, "started checks on R12 (abcdef1)"},
		{"repeat", true, "checks already started on R12 (abcdef1)"},
		{"mirror pending", false, "checks will start on R12 (abcdef1) once GitHub receives it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v1/repos/demo/reviews/R12/checks/run", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s; want POST", r.Method)
				}
				already := "false"
				if tc.already {
					already = "true"
				}
				if tc.name == "mirror pending" {
					already = `false,"mirror_pending":true`
				}
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"review_id":"R12","tip_sha":"abcdef1234567890000000000000000000000000","branch":"feat","workflow":"ci.yml",` +
					`"checks":["build"],"already_started":` + already + `}`))
			})
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			if err := Run(context.Background(), cfg, Options{RepoName: "demo", ChecksRun: true, ReviewID: "R12", Stdout: &out}); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{tc.want, "next: gs submit R12"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output %q missing %q", out.String(), want)
				}
			}
		})
	}
}

func TestRunChecksRunRefusalPassesThrough(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/checks/run", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"checks_dispatch_off","message":"this repo does not start its checks: set dispatch under [checks] in .gitstack/policy.toml"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", ChecksRun: true, ReviewID: "R12", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "set dispatch under [checks]") {
		t.Fatalf("err = %v; want the checks_dispatch_off refusal", err)
	}
}

// fastChecksPoll makes gs submit's wait poll at once.
func fastChecksPoll(t *testing.T) {
	t.Helper()
	old := checksPollInterval
	checksPollInterval = time.Millisecond
	t.Cleanup(func() { checksPollInterval = old })
}

// waitStub serves a land that is refused with refusal until the review's
// checks reach the last of states, and the review aggregate whose check
// state steps through states, one per read. It counts the land attempts.
func waitStub(t *testing.T, refusal string, states ...string) (*http.ServeMux, *atomic.Int32) {
	t.Helper()
	var lands, reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/land", func(w http.ResponseWriter, r *http.Request) {
		n := lands.Add(1)
		if n == 1 || int(reads.Load()) < len(states) {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(refusal))
			return
		}
		w.Write([]byte(`{"landed":[{"review_id":"R12","landed_commit_sha":"feedface"}],"new_base_sha":"feedface","restacked":[],"needs_rebase":[]}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		i := int(reads.Add(1)) - 1
		state := states[min(i, len(states)-1)]
		rows := `[{"name":"build-and-test","state":"running"},{"name":"lint","state":"running"}]`
		switch state {
		case "missing":
			// What the server sends for a tip whose required runs were
			// all cancelled: no result, not reported.
			rows = `[{"name":"build-and-test","state":"missing"},{"name":"lint","state":"missing"}]`
		case "failure":
			rows = `[{"name":"lint","state":"failing"},{"name":"build-and-test","state":"passing"}]`
		case "success":
			rows = `[{"name":"build-and-test","state":"passing"},{"name":"lint","state":"passing"}]`
		}
		w.Write([]byte(`{"review_id":"R12","patchsets":[{"num":1,"tip_sha":"abcdef1234567890000000000000000000000000"}],` +
			`"checks":{"state":"` + state + `","required":` + rows + `,"optional":[]}}`))
	})
	return mux, &lands
}

const checksStartedRefusal = `{"error":{"code":"checks_started","message":"required checks had not run on this commit; started them",` +
	`"details":{"review_id":"R12","tip_sha":"abcdef1234567890000000000000000000000000","checks":["build-and-test","lint"]}}}`

// A land refused checks_started waits for the checks, then lands again on
// its own once they pass.
func TestRunSubmitWaitsForStartedChecks(t *testing.T) {
	fastChecksPoll(t)
	mux, lands := waitStub(t, checksStartedRefusal, "missing", "pending", "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"checks started on R12 (abcdef1); waiting for build-and-test, lint (Ctrl-C to stop)",
		"submitted R12",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
	if n := lands.Load(); n != 2 {
		t.Errorf("land attempts = %d; want 2", n)
	}
}

// The production sequence: the started run cancels the push run, whose
// cancelled checks the server reports as not reported (missing), then the
// started run works (pending) and passes. The wait goes on through the
// cancelled checks and lands once they pass.
func TestRunSubmitWaitsThroughCancelledChecks(t *testing.T) {
	fastChecksPoll(t)
	mux, lands := waitStub(t, checksStartedRefusal, "missing", "missing", "pending", "pending", "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatalf("submit: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "submitted R12") || strings.Contains(out.String(), "failed") {
		t.Errorf("output %q; want the land and no failure", out.String())
	}
	if n := lands.Load(); n != 2 {
		t.Errorf("land attempts = %d; want 2", n)
	}
}

// checks_pending (which older servers send too) waits the same way, reading
// the tip from the review.
func TestRunSubmitWaitsForPendingChecks(t *testing.T) {
	fastChecksPoll(t)
	refusal := `{"error":{"code":"checks_pending","message":"required checks are still running","details":{"review_id":"R12","checks":["lint"]}}}`
	mux, _ := waitStub(t, refusal, "pending", "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if want := "checks running on R12 (abcdef1); waiting for lint"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q missing %q", out.String(), want)
	}
}

// A check that fails ends the wait with an error naming it, and no second
// land.
func TestRunSubmitWaitEndsOnFailure(t *testing.T) {
	fastChecksPoll(t)
	mux, lands := waitStub(t, checksStartedRefusal, "pending", "failure")
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "required checks failed on R12 (abcdef1): lint") {
		t.Fatalf("err = %v; want the failing check named", err)
	}
	if n := lands.Load(); n != 1 {
		t.Errorf("land attempts = %d; want 1", n)
	}
}

// --no-wait returns the refusal at once, with the ways to carry on.
func TestRunSubmitNoWait(t *testing.T) {
	mux, lands := waitStub(t, checksStartedRefusal, "success")
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", NoWait: true, Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "(checks_started)") || !strings.Contains(err.Error(), "gs stack automerge on") {
		t.Fatalf("err = %v; want the checks_started refusal and next steps", err)
	}
	if n := lands.Load(); n != 1 {
		t.Errorf("land attempts = %d; want 1", n)
	}
}

// A server whose review has no check summary can't be waited on: the
// refusal comes back as it was.
func TestRunSubmitWaitWithoutCheckSummary(t *testing.T) {
	fastChecksPoll(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"checks_pending","message":"required checks are still running","details":{"review_id":"R12"}}}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"review_id":"R12","patchsets":[{"num":1,"tip_sha":"abcdef1234567890000000000000000000000000"}]}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "(checks_pending)") {
		t.Fatalf("err = %v; want the checks_pending refusal", err)
	}
}
