package review

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// mirrorPendingRefusal is a newer server's refusal while the push of R12's
// tip (mirrorForgeSHA) to GitHub is on its way.
const mirrorPendingRefusal = `{"error":{"code":"mirror_pending",` +
	`"message":"GitHub has not received this commit yet; the push is on its way",` +
	`"details":{"review_id":"R12","mirror_sha":"` + mirrorOldSHA + `","forge_sha":"` + mirrorForgeSHA + `",` +
	`"required_action":"wait for the push to GitHub to finish, then land again"}}}`

// pendingStub is a newer server whose R12 sits on feat at mirrorForgeSHA,
// pushed created ago. While pending (reads below pushedAfter, forever when
// pushedAfter is 0) its mirror status shows feat's push on its way and the
// land is refused mirror_pending. After, the land answers afterPush (land
// attempt n counts from 1 after the push), and the aggregate serves the
// check state in checks.
type pendingStub struct {
	lands, reads, afterLands atomic.Int32
}

func newPendingStub(t *testing.T, created time.Duration, pushedAfter int32, failed string, afterPush func(w http.ResponseWriter, n int32), checks string) (*http.ServeMux, *pendingStub) {
	t.Helper()
	s := &pendingStub{}
	pushed := func() bool { return pushedAfter > 0 && s.reads.Load() >= pushedAfter }
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/land", func(w http.ResponseWriter, r *http.Request) {
		s.lands.Add(1)
		if !pushed() {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(mirrorPendingRefusal))
			return
		}
		afterPush(w, s.afterLands.Add(1))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"review_id":"R12","branch_name":"feat","patchsets":[{"num":2,"tip_sha":"` + mirrorForgeSHA +
			`","created_at":"` + time.Now().Add(-created).UTC().Format(time.RFC3339) + `"}],` +
			`"checks":{"state":"` + checks + `","required":[],"optional":[]}}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/mirror/status", func(w http.ResponseWriter, r *http.Request) {
		s.reads.Add(1)
		row := `{"ref":"refs/heads/feat","sha":"` + mirrorOldSHA + `","error":"","forge_sha":"` + mirrorForgeSHA +
			`","pending":"pushing","pending_sha":"` + mirrorForgeSHA + `"}`
		switch {
		case pushed() && failed != "":
			row = `{"ref":"refs/heads/feat","sha":"` + mirrorOldSHA + `","error":"` + failed + `","forge_sha":"` + mirrorForgeSHA + `"}`
		case pushed():
			row = `{"ref":"refs/heads/feat","sha":"` + mirrorForgeSHA + `","error":"","forge_sha":"` + mirrorForgeSHA + `"}`
		}
		w.Write([]byte(`{"refs":[` + row + `]}`))
	})
	return mux, s
}

func landOK(w http.ResponseWriter) {
	w.Write([]byte(`{"landed":[{"review_id":"R12","landed_commit_sha":"feedface"}],"new_base_sha":"feedface","restacked":[],"needs_rebase":[]}`))
}

// A mirror_pending refusal is waited out with one line; once GitHub has the
// tip the land is asked again, finds the checks started, waits for them and
// lands.
func TestRunSubmitWaitsOutMirrorPending(t *testing.T) {
	fastMirrorPoll(t)
	fastChecksPoll(t)
	mux, s := newPendingStub(t, 0, 3, "", func(w http.ResponseWriter, n int32) {
		if n == 1 {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":{"code":"checks_started","message":"required checks had not run on this commit; started them",` +
				`"details":{"review_id":"R12","checks":["ci"],"tip_sha":"` + mirrorForgeSHA + `"}}}`))
			return
		}
		landOK(w)
	}, "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"waiting for GitHub to receive R12 (bbbbbbb) (Ctrl-C to stop)", "checks started on R12 (bbbbbbb)", "submitted R12"} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q missing %q", got, want)
		}
	}
	if n := strings.Count(got, "waiting for GitHub"); n != 1 {
		t.Errorf("wait line printed %d times; want once: %q", n, got)
	}
	if strings.Contains(got, "up to") || strings.ContainsAny(got, "—–") {
		t.Errorf("output %q uses the old wait wording or a dash", got)
	}
	if n := s.lands.Load(); n != 3 {
		t.Errorf("land attempts = %d; want 3", n)
	}
}

// waitForMirrorPush never gives up on its own while a push is pending: an
// old tip, waited on for many polls, still lands once the server says the
// push arrived.
func TestRunSubmitMirrorPendingWaitsUntilPushed(t *testing.T) {
	fastMirrorPoll(t)
	mux, s := newPendingStub(t, time.Hour, 20, "", func(w http.ResponseWriter, _ int32) { landOK(w) }, "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "submitted R12") {
		t.Errorf("output %q missing the land", out.String())
	}
	if n := s.reads.Load(); n < 20 {
		t.Errorf("mirror status reads = %d; want the wait to run until the push arrived", n)
	}
}

// --no-wait reports mirror_pending at once without reading the mirror.
func TestRunSubmitMirrorPendingNoWait(t *testing.T) {
	fastMirrorPoll(t)
	mux, s := newPendingStub(t, 0, 0, "", func(w http.ResponseWriter, _ int32) { landOK(w) }, "success")
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", NoWait: true, Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "(mirror_pending)") || !strings.Contains(err.Error(), "next: gs submit again once GitHub has the commit") {
		t.Fatalf("err = %v; want the mirror_pending refusal with the next step", err)
	}
	if strings.Contains(err.Error(), "resync") {
		t.Errorf("err = %v; a push on its way needs no resync", err)
	}
	if n := s.reads.Load(); n != 0 {
		t.Errorf("mirror status reads = %d; want 0", n)
	}
	if n := s.lands.Load(); n != 1 {
		t.Errorf("land attempts = %d; want 1", n)
	}
}

// A push that fails while gs submit waits ends the wait; the land asked
// again reports the server's stale refusal with the push's error, at once.
func TestRunSubmitMirrorPendingThenPushFails(t *testing.T) {
	fastMirrorPoll(t)
	mux, s := newPendingStub(t, 0, 2, "remote rejected: permission denied", func(w http.ResponseWriter, _ int32) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"checks_missing","message":"required checks have not reported for this review tip",` +
			`"details":{"review_id":"R12","mirror_stale":true,"mirror_push":"failed","mirror_error":"remote rejected: permission denied",` +
			`"mirror_sha":"` + mirrorOldSHA + `","forge_sha":"` + mirrorForgeSHA + `"}}}`))
	}, "missing")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out})
	if err == nil {
		t.Fatal("submit succeeded; want the stale refusal")
	}
	for _, want := range []string{"The last push to GitHub failed: remote rejected: permission denied", "next: gs repo resync-github"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if n := strings.Count(out.String(), "waiting for GitHub"); n != 1 {
		t.Errorf("wait lines = %d; want 1 (the stale refusal is not waited on): %q", n, out.String())
	}
	if n := s.lands.Load(); n != 2 {
		t.Errorf("land attempts = %d; want 2", n)
	}
}

// A newer server's mirror_stale says nothing is on its way, so it is
// reported at once, even for a fresh tip the old client would have waited
// on.
func TestRunSubmitNewServerMirrorStaleReportsAtOnce(t *testing.T) {
	fastMirrorPoll(t)
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"checks_missing","message":"required checks have not reported for this review tip",` +
			`"details":{"review_id":"R12","mirror_stale":true,"mirror_push":"none",` +
			`"mirror_sha":"` + mirrorOldSHA + `","forge_sha":"` + mirrorForgeSHA + `"}}}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"review_id":"R12","branch_name":"feat","patchsets":[{"num":2,"tip_sha":"` + mirrorForgeSHA +
			`","created_at":"` + time.Now().UTC().Format(time.RFC3339) + `"}]}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/mirror/status", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		w.Write([]byte(`{"refs":[` + inFlightRow + `]}`))
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out})
	if err == nil || !strings.Contains(err.Error(), "No push to GitHub is queued for it.") || !strings.Contains(err.Error(), "gs repo resync-github") {
		t.Fatalf("err = %v; want the stale refusal saying nothing is queued", err)
	}
	if reads.Load() != 0 || strings.Contains(out.String(), "waiting for GitHub") {
		t.Errorf("waited on a newer server's stale mirror: %d reads, output %q", reads.Load(), out.String())
	}
}

// Cancelling the command's context stops the wait with that error.
func TestRunSubmitMirrorPendingCancelled(t *testing.T) {
	fastMirrorPoll(t)
	mux, _ := newPendingStub(t, 0, 0, "", func(w http.ResponseWriter, _ int32) { landOK(w) }, "success")
	cfg, _ := newStub(t, mux)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := Run(ctx, cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: io.Discard})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v; want the context's error", err)
	}
}
