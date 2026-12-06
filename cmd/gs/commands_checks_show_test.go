package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

const checksSHA = "0123456789abcdef0123456789abcdef01234567"

func TestPrintCommitChecks(t *testing.T) {
	res := &commitChecksResponse{SHA: checksSHA,
		Requested: []requestedCheckRow{
			{Name: "build", Builder: "hook", Target: "push", State: "done", Outcome: "fail", OnFail: "revert", Summary: "2 tests failed", URL: "https://ci/1"},
			{Name: "e2e", Builder: "hook", Target: "push", State: "running"},
			{Name: "lint", Builder: "hook", Target: "push", State: "done", Outcome: "pass"},
		},
		Optional: []commitCheckRow{{Name: "lint", State: "passing"}, {Name: "gha/test", State: "failing", URL: "https://gh/2"}},
		PolicyBroken: []policyBrokenRow{{Ref: "refs/heads/main", Error: ".gitstack/policy.star:5:29: unknown binary op", Line: 5,
			Source: "    return x + None", Path: ".gitstack/policy.star", Review: "R9", Current: true}},
	}
	var buf bytes.Buffer
	printCommitChecks(render.New(&buf, render.Options{Plain: true}), res)
	want := `checks on 0123456
  failing build by hook on_fail=revert  2 tests failed  https://ci/1
  running e2e by hook
  passing lint by hook
  failing gha/test (not requested)  https://gh/2
policy broken on main
  .gitstack/policy.star:5:29: unknown binary op
  .gitstack/policy.star:5 return x + None
  landed in R9
  nothing ran on this commit and nothing reverts
`
	if got := buf.String(); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
	if strings.ContainsAny(buf.String(), "—–") {
		t.Fatal("dash in the output")
	}

	// In color, "policy broken" is bold and neither red nor green.
	buf.Reset()
	r := render.New(&buf, render.Options{ForceColor: true})
	if r.Bold("x") == "x" {
		t.Skip("the renderer prints no color here")
	}
	printCommitChecks(r, res)
	if !strings.Contains(buf.String(), r.Bold("policy broken")) || strings.Contains(buf.String(), r.Bad("policy broken")) {
		t.Fatalf("policy broken is not bold neutral:\n%q", buf.String())
	}
	// An unrequested run is information: never colored as a failure.
	if strings.Contains(buf.String(), r.Bad("failing")+" gha/test") || !strings.Contains(buf.String(), r.Dim("failing")+" gha/test") {
		t.Fatalf("an unrequested run is colored as a verdict:\n%q", buf.String())
	}
}

// fakeChecks serves the commit checks API, answering each read from
// answers in turn (the last one again once they run out).
func fakeChecks(t *testing.T, answers ...commitChecksResponse) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/acme/api/commits/"+checksSHA+"/checks" || r.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, r)
			return
		}
		i := min(int(n.Add(1))-1, len(answers)-1)
		_ = json.NewEncoder(w).Encode(answers[i])
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

func TestWaitCommitChecks(t *testing.T) {
	oldPoll, oldAppear := commitChecksPoll, commitChecksAppear
	commitChecksPoll, commitChecksAppear = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { commitChecksPoll, commitChecksAppear = oldPoll, oldAppear })
	running := commitChecksResponse{SHA: checksSHA, Requested: []requestedCheckRow{{Name: "build", State: "running"}, {Name: "e2e", State: "requested"}}}
	passed := commitChecksResponse{SHA: checksSHA, Requested: []requestedCheckRow{{Name: "build", State: "done", Outcome: "pass"}, {Name: "e2e", State: "cancelled"}}}
	failed := commitChecksResponse{SHA: checksSHA, Requested: []requestedCheckRow{{Name: "build", State: "done", Outcome: "fail"}, {Name: "e2e", State: "error"}}}
	broken := commitChecksResponse{SHA: checksSHA, PolicyBroken: []policyBrokenRow{{Ref: "refs/heads/main", Error: "x"}}}
	for _, tt := range []struct {
		name    string
		answers []commitChecksResponse
		timeout time.Duration
		err     string
		reads   int32
	}{
		{"waits until they pass", []commitChecksResponse{{SHA: checksSHA}, running, running, passed}, time.Minute, "", 4},
		{"fails when one failed", []commitChecksResponse{running, failed}, time.Minute, "checks failed on 0123456: build, e2e", 2},
		{"policy broken ran nothing", []commitChecksResponse{broken}, time.Minute, "policy broken on 0123456: nothing ran", 1},
		{"stops at the timeout", []commitChecksResponse{running}, 5 * time.Millisecond, "stopped waiting after 5ms; 2 checks still running", 0},
		{"none requested", []commitChecksResponse{{SHA: checksSHA}}, time.Minute, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, reads := fakeChecks(t, tt.answers...)
			fetch := func(ctx context.Context) (*commitChecksResponse, error) {
				return fetchCommitChecks(ctx, ts.URL, "tok", "acme", "api", checksSHA)
			}
			res, err := waitCommitChecks(context.Background(), fetch, tt.timeout)
			if res == nil {
				t.Fatalf("no response: %v", err)
			}
			if (tt.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("err = %v, want %q", err, tt.err)
			}
			if tt.reads > 0 && reads.Load() != tt.reads {
				t.Fatalf("reads = %d, want %d", reads.Load(), tt.reads)
			}
		})
	}

	ts, _ := fakeChecks(t, passed)
	if _, err := fetchCommitChecks(context.Background(), ts.URL, "tok", "acme", "web", checksSHA); err == nil || !strings.Contains(err.Error(), "has no commit 0123456") {
		t.Fatalf("unknown commit: %v", err)
	}
}

func TestResolveCommit(t *testing.T) {
	if got, err := resolveCommit(t.TempDir(), checksSHA); err != nil || got != checksSHA {
		t.Fatalf("a full id = %q %v", got, err)
	}
	if _, err := resolveCommit(t.TempDir(), "--output=/tmp/x"); err == nil {
		t.Fatal("an option-looking rev resolved")
	}
}
