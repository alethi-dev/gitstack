package githubapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// provenanceFake is a fake GitHub with five check runs on commit abc123
// (repo id 4242, actionsLink's):
//   - run 1, GitHub Actions, suite 100: a push to the repo's main;
//   - run 2, GitHub Actions, suite 200: a fork's pull_request workflow, in a
//     suite carrying the fork's branch name and no pull requests, as GitHub
//     reports it;
//   - run 3, a third-party app, suite 300, which names no head branch;
//   - run 4, GitHub Actions, suite 400, which the head_sha runs list leaves
//     out but a check_suite_id query returns: a push to the repo's main;
//   - run 5, GitHub Actions, suite 500, which neither the head_sha list nor
//     its own check_suite_id query names.
//
// checkRuns, when set, replaces the check runs list's body. suitesStatus
// and runsStatus, when set, answer the check suites and the workflow runs
// lists (both the head_sha list and a check_suite_id query). headSHACalls
// and suiteCalls count the workflow runs requests of each kind.
type provenanceFake struct {
	checkRuns                            string
	suitesStatus                         int
	runsStatus, headSHACalls, suiteCalls atomic.Int32
}

func (f *provenanceFake) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/commits/abc123/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if f.checkRuns != "" {
			_, _ = w.Write([]byte(f.checkRuns))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":5,"check_runs":[
			{"id":1,"name":"build","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":100}},
			{"id":2,"name":"test","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":200}},
			{"id":3,"name":"lint","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"some-ci"},"check_suite":{"id":300}},
			{"id":4,"name":"vet","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":400}},
			{"id":5,"name":"fmt","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":500}}]}`))
	})
	mux.HandleFunc("/repos/acme/site/commits/abc123/check-suites", func(w http.ResponseWriter, r *http.Request) {
		if f.suitesStatus != 0 {
			w.WriteHeader(f.suitesStatus)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":3,"check_suites":[
			{"id":100,"app":{"slug":"github-actions"},"head_branch":"main","head_sha":"abc123","pull_requests":[],"repository":{"id":4242}},
			{"id":200,"app":{"slug":"github-actions"},"head_branch":"ivan/normalize-tmp","head_sha":"abc123","pull_requests":[],"repository":{"id":4242}},
			{"id":300,"app":{"slug":"some-ci"},"head_branch":null,"head_sha":"abc123","pull_requests":[],"repository":{"id":4242}}]}`))
	})
	mux.HandleFunc("/repos/acme/site/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		suite := r.URL.Query().Get("check_suite_id")
		if suite != "" {
			f.suiteCalls.Add(1)
		} else {
			f.headSHACalls.Add(1)
			if r.URL.Query().Get("head_sha") != "abc123" {
				t.Errorf("runs list for %q; want head_sha abc123", r.URL.RawQuery)
			}
		}
		if status := int(f.runsStatus.Load()); status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		switch suite {
		case "":
		case "400":
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":7004,"check_suite_id":400,"event":"push","head_branch":"main","head_sha":"abc123","head_repository":{"id":4242},"repository":{"id":4242}}]}`))
			return
		default:
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[
			{"id":7001,"check_suite_id":100,"event":"push","head_branch":"main","head_sha":"abc123","head_repository":{"id":4242},"repository":{"id":4242}},
			{"id":7002,"check_suite_id":200,"event":"pull_request","head_branch":"ivan/normalize-tmp","head_sha":"abc123","head_repository":{"id":1436653911},"repository":{"id":4242}}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// The reconcile's check runs say where each came from. A GitHub Actions
// run is the repo's own only when its workflow run's head repository is
// the repo: a fork's pull_request run, whose suite carries the fork's
// branch name and no pull requests, is a fork's. A suite the head_sha runs
// list leaves out is asked for by its id, and is a fork's only when that
// names no run either. Another app's run is a fork's when its suite names no
// head branch. A suites list GitHub refuses fails the read rather than mark
// every run one way.
func TestListChecksForRefMarksForkRuns(t *testing.T) {
	p := newTestGHProvider(t, (&provenanceFake{}).server(t).URL)
	got, err := p.ListChecksForRef(context.Background(), actionsLink, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	fork := map[string]bool{}
	for _, c := range got {
		fork[c.CheckName] = c.FromFork
	}
	if len(fork) != 5 || fork["build"] || !fork["test"] || !fork["lint"] || fork["vet"] || !fork["fmt"] {
		t.Fatalf("from-fork marks = %v; want test, lint and fmt only", fork)
	}

	p = newTestGHProvider(t, (&provenanceFake{suitesStatus: http.StatusBadGateway}).server(t).URL)
	if got, err := p.ListChecksForRef(context.Background(), actionsLink, "abc123"); err == nil {
		t.Fatalf("checks with the suites list refused = %+v; want an error", got)
	}
}

// The check run history the auto-revert watcher reads carries the same
// marks.
func TestListAllCheckRunsMarksForkRuns(t *testing.T) {
	p := newTestGHProvider(t, (&provenanceFake{}).server(t).URL)
	got, err := p.ListAllCheckRuns(context.Background(), actionsLink, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	fork := map[string]bool{}
	for _, c := range got {
		fork[c.CheckName] = c.FromFork
	}
	if len(fork) != 5 || fork["build"] || !fork["test"] || !fork["lint"] || fork["vet"] || !fork["fmt"] {
		t.Fatalf("from-fork marks = %v; want test, lint and fmt only", fork)
	}
}

// A suite's provenance never changes, so a second lookup of a suite the
// runs list named asks GitHub nothing.
func TestActionsSuiteFromForkCachesPerSuite(t *testing.T) {
	f := &provenanceFake{}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	if fork, known := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 100); fork || !known {
		t.Fatalf("suite 100 (a push to main) = fork %v, known %v; want the repo's own, known", fork, known)
	}
	if fork, known := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 200); !fork || !known {
		t.Fatalf("suite 200 (a fork's pull_request run) = fork %v, known %v; want a fork's, known", fork, known)
	}
	if n := f.headSHACalls.Load(); n != 1 {
		t.Fatalf("runs list requests = %d; want 1 for both suites", n)
	}
}

// A runs list GitHub refuses, or that fails, answers fork, not known, for
// every suite and caches nothing, so the next lookup asks again.
func TestActionsSuiteFromForkFailsClosed(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusBadGateway} {
		f := &provenanceFake{}
		f.runsStatus.Store(int32(status))
		p := newTestGHProvider(t, f.server(t).URL)
		ctx := context.Background()
		if fork, known := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 100); !fork || known {
			t.Fatalf("runs list %d: suite 100 = fork %v, known %v; want fork, not known", status, fork, known)
		}
		f.runsStatus.Store(0)
		if fork, _ := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 100); fork {
			t.Fatalf("runs list %d: a failed lookup was cached", status)
		}
		if n := f.headSHACalls.Load(); n != 2 {
			t.Fatalf("runs list %d: requests = %d; want 2", status, n)
		}
	}
}

// A suite GitHub names no run of yet (it lists a run a few seconds after
// it starts) is a fork's, not known, so the webhook reads it again later;
// once GitHub lists it, it is known.
func TestActionsSuiteFromForkNotListedYet(t *testing.T) {
	f := &provenanceFake{}
	p := newTestGHProvider(t, f.server(t).URL)
	ctx := context.Background()
	if fork, known := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 600); !fork || known {
		t.Fatalf("an unlisted suite = fork %v, known %v; want fork, not known", fork, known)
	}
	if fork, known := p.ActionsSuiteFromFork(ctx, actionsLink, "abc123", 400); fork || !known {
		t.Fatalf("a suite GitHub names by its id = fork %v, known %v; want the repo's own, known", fork, known)
	}
}

// One reconcile lists the commit's workflow runs once, however many suites
// it leaves out, and asks for each missed suite by its id once, however
// many check runs report in it.
func TestMarkForkRunsListsOncePerCall(t *testing.T) {
	f := &provenanceFake{checkRuns: `{"total_count":3,"check_runs":[
		{"id":4,"name":"vet","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":400}},
		{"id":5,"name":"fmt","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":500}},
		{"id":6,"name":"tidy","head_sha":"abc123","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":500}}]}`}
	p := newTestGHProvider(t, f.server(t).URL)
	got, err := p.ListChecksForRef(context.Background(), actionsLink, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	fork := map[string]bool{}
	for _, c := range got {
		fork[c.CheckName] = c.FromFork
	}
	if len(fork) != 3 || fork["vet"] || !fork["fmt"] || !fork["tidy"] {
		t.Errorf("from-fork marks = %v; want fmt and tidy only", fork)
	}
	if n := f.headSHACalls.Load(); n != 1 {
		t.Errorf("head_sha runs list requests = %d; want 1", n)
	}
	if n := f.suiteCalls.Load(); n != 2 {
		t.Errorf("check_suite_id requests = %d; want 2 (suites 400 and 500 once each)", n)
	}
}
