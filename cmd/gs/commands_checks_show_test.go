package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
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

// A squash land's commit lists its own push(p) checks, then the land's
// checks under the reviewed tip they ran on, never mixed into the
// commit's own or marked as not requested.
func TestPrintCommitChecksCarriedFromTheReviewedTip(t *testing.T) {
	res := &commitChecksResponse{SHA: checksSHA, State: "success",
		Requested: []requestedCheckRow{{Name: "build", Builder: "gha", Target: "push", State: "running", OnFail: "revert"}},
		Required: []commitCheckRow{
			{Name: "build", State: "passing", Builder: "gha", URL: "https://ci/9", CarriedFrom: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"},
			{Name: "triage", State: "failing", Builder: "bot", CarriedFrom: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"},
		},
	}
	var buf bytes.Buffer
	printCommitChecks(render.New(&buf, render.Options{Plain: true}), res)
	want := `checks on 0123456
  running build by gha on_fail=revert
land checks on reviewed tip 9f8e7d6
  passing build by gha  https://ci/9
  failing triage by bot
`
	if got := buf.String(); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}

	// With nothing run on the commit itself, the land's checks alone.
	res.Requested = nil
	buf.Reset()
	printCommitChecks(render.New(&buf, render.Options{Plain: true}), res)
	if got := buf.String(); strings.Contains(got, "no checks") || strings.Contains(got, "not requested") || !strings.Contains(got, "land checks on reviewed tip 9f8e7d6") {
		t.Fatalf("output with no requested checks:\n%s", got)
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

// gs checks --json prints the server's answer as it came, so fields this
// gs does not define (a newer server's) survive, while the text view and
// --wait still read the ones it does.
func TestCommitChecksJSONKeepsTheServersAnswer(t *testing.T) {
	body := `{"sha":"` + checksSHA + `","state":"success",` +
		`"required":[{"name":"build","state":"passing","builder":"gha","carried_from":"abc","carried_review":"R7","added_later":true}],` +
		`"optional":[],"requested":[],"policy_broken":[],"note":"from a newer server"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/acme/api/commits/"+checksSHA+"/checks" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body+"\n")
	}))
	t.Cleanup(ts.Close)

	res, err := fetchCommitChecks(context.Background(), ts.URL, "tok", "acme", "api", checksSHA)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "success" || len(res.Required) != 1 || res.Required[0].CarriedFrom != "abc" {
		t.Fatalf("decoded = %+v; want the known fields read", res)
	}
	var out bytes.Buffer
	if err := printCommitChecksJSON(&out, res); err != nil {
		t.Fatal(err)
	}
	if out.String() != body+"\n" {
		t.Fatalf("--json printed %q; want the server's answer %q", out.String(), body+"\n")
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

// A branch name resolves to the branch's tip on the server, not the local
// ref, which can lag it (a local main behind the server's), and the note
// names both commits. A branch the server lacks resolves locally, as do
// HEAD and other revs.
func TestResolveChecksRevBranchUsesServerTip(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	origin, clone, other := filepath.Join(root, "origin.git"), filepath.Join(root, "clone"), filepath.Join(root, "other")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(root, "init", "-q", "--bare", "-b", "main", origin)
	git(root, "clone", "-q", origin, clone)
	git(clone, "commit", "-q", "--allow-empty", "-m", "c1")
	git(clone, "push", "-q", "origin", "main")
	old := git(clone, "rev-parse", "HEAD")

	// In step with the server: no note.
	if sha, note, err := resolveChecksRev(ctx, clone, "origin", "main"); err != nil || sha != old || note != "" {
		t.Fatalf("in step: %q %q %v", sha, note, err)
	}

	// Someone lands on main; the clone has not fetched.
	git(root, "clone", "-q", origin, other)
	git(other, "commit", "-q", "--allow-empty", "-m", "c2")
	git(other, "push", "-q", "origin", "main")
	tip := git(other, "rev-parse", "HEAD")
	sha, note, err := resolveChecksRev(ctx, clone, "origin", "main")
	if err != nil || sha != tip {
		t.Fatalf("behind: sha = %q %v, want the server's %s", sha, err, tip)
	}
	if want := "showing main at the server's tip " + tip[:7] + "; your main is at " + old[:7]; note != want {
		t.Fatalf("note = %q, want %q", note, want)
	}
	if strings.ContainsAny(note, "\u2014\u2013") {
		t.Fatal("dash in the note")
	}
	// HEAD stays the local commit.
	if sha, note, err := resolveChecksRev(ctx, clone, "origin", "HEAD"); err != nil || sha != old || note != "" {
		t.Fatalf("HEAD: %q %q %v", sha, note, err)
	}

	// A branch only the remote-tracking refs know resolves on the server too.
	git(other, "push", "-q", "origin", "main:feature")
	git(clone, "fetch", "-q", "origin")
	git(other, "commit", "-q", "--allow-empty", "-m", "c3")
	git(other, "push", "-q", "origin", "HEAD:feature")
	featureTip := git(other, "rev-parse", "HEAD")
	if sha, note, err := resolveChecksRev(ctx, clone, "origin", "feature"); err != nil || sha != featureTip ||
		note != "showing feature at the server's tip "+featureTip[:7]+"; your origin/feature is at "+tip[:7] {
		t.Fatalf("tracking-only branch: %q %q %v", sha, note, err)
	}

	// A branch never pushed resolves locally.
	git(clone, "branch", "local-only")
	if sha, note, err := resolveChecksRev(ctx, clone, "origin", "local-only"); err != nil || sha != old || note != "" {
		t.Fatalf("unpushed branch: %q %q %v", sha, note, err)
	}

	// A server gs cannot reach falls back to the local ref and says so.
	git(clone, "remote", "set-url", "origin", filepath.Join(root, "gone.git"))
	sha, note, err = resolveChecksRev(ctx, clone, "origin", "main")
	if err != nil || sha != old || note != "could not read main from origin; showing your main at "+old[:7] {
		t.Fatalf("unreachable: %q %q %v", sha, note, err)
	}
}
