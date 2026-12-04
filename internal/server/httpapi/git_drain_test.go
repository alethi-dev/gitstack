package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// TestDrainRefusesNewGitRequests: once BeginDrain runs, the advertise step
// (info/refs) answers 503 with Retry-After for both services, so the git CLI
// never starts a transfer the restarting server cannot finish; every other
// route keeps serving until the HTTP shutdown.
func TestDrainRefusesNewGitRequests(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "site")

	before := doAuthGET(t, ts, "/tester/site.git/info/refs?service=git-upload-pack", "test-token")
	before.Body.Close()
	if before.StatusCode != http.StatusOK {
		t.Fatalf("info/refs before drain = %d; want 200", before.StatusCode)
	}

	srv.BeginDrain()
	if !srv.Draining() {
		t.Fatal("Draining() = false after BeginDrain")
	}
	for _, service := range []string{"git-upload-pack", "git-receive-pack"} {
		res := doAuthGET(t, ts, "/tester/site.git/info/refs?service="+service, "test-token")
		res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s info/refs during drain = %d; want 503", service, res.StatusCode)
		}
		if res.Header.Get("Retry-After") == "" {
			t.Errorf("%s 503 without Retry-After", service)
		}
	}
	// The drain is git-only: the API still answers.
	me := doAuthGET(t, ts, "/api/v1/me", "test-token")
	me.Body.Close()
	if me.StatusCode != http.StatusOK {
		t.Errorf("/api/v1/me during drain = %d; want 200", me.StatusCode)
	}
	// Nothing is running, so the drain wait returns at once.
	if left := srv.DrainGit(context.Background()); len(left) != 0 {
		t.Errorf("DrainGit with no subprocesses reported %+v", left)
	}
}

// TestGitInflightWait pins the drain tracker: wait blocks while a process is
// registered, returns nil once the last one is released, and reports the
// still-running processes when the caller's deadline passes first.
func TestGitInflightWait(t *testing.T) {
	t.Parallel()
	g := newGitInflight()
	done := g.add(gitProc{Service: "git-receive-pack", Repo: "alice/site", Principal: "user:alice", Started: time.Now()})
	if g.active() != 1 {
		t.Fatalf("active = %d; want 1", g.active())
	}

	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	left := g.wait(short)
	if len(left) != 1 || left[0].Repo != "alice/site" || left[0].Service != "git-receive-pack" {
		t.Fatalf("wait past the deadline reported %+v; want the running receive-pack", left)
	}

	got := make(chan []gitProc, 1)
	go func() { got <- g.wait(context.Background()) }()
	time.Sleep(10 * time.Millisecond)
	done()
	done() // idempotent
	select {
	case left := <-got:
		if len(left) != 0 {
			t.Errorf("wait after release reported %+v; want none", left)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not return after the last subprocess was released")
	}
	if g.active() != 0 {
		t.Errorf("active = %d after release; want 0", g.active())
	}
	// A second cycle starts a fresh idle channel.
	release := g.add(gitProc{Service: "git-upload-pack"})
	release()
	if left := g.wait(context.Background()); len(left) != 0 {
		t.Errorf("wait after a second cycle reported %+v", left)
	}
}
