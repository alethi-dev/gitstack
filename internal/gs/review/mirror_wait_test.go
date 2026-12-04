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

const (
	mirrorOldSHA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mirrorForgeSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fastMirrorPoll makes gs submit's mirror_pending wait poll at once.
func fastMirrorPoll(t *testing.T) {
	t.Helper()
	oldPoll := mirrorPollInterval
	mirrorPollInterval = time.Millisecond
	t.Cleanup(func() { mirrorPollInterval = oldPoll })
}

// inFlightRow is feat's mirror status row at the forge tip with no push
// pending.
const inFlightRow = `{"ref":"refs/heads/feat","forge_sha":"` + mirrorForgeSHA + `"}`

// caughtUpChecksStub serves a land refused as mirror_pending, then (the
// first mirror status read showing nothing pending at the forge tip) as
// plain checks_missing until the last aggregate read served success; then it
// lands. R12's checks step through states, one per aggregate read.
func caughtUpChecksStub(t *testing.T, states ...string) (*http.ServeMux, *atomic.Int32) {
	t.Helper()
	var lands, aggReads atomic.Int32
	var passed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/land", func(w http.ResponseWriter, r *http.Request) {
		switch n := lands.Add(1); {
		case n == 1:
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(mirrorPendingRefusal))
		case !passed.Load():
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":{"code":"checks_missing","message":"required checks have not reported for this review tip",` +
				`"details":{"review_id":"R12","checks":["build-and-test","lint"]}}}`))
		default:
			landOK(w)
		}
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		state := states[min(int(aggReads.Add(1))-1, len(states)-1)]
		passed.Store(state == "success")
		w.Write([]byte(`{"review_id":"R12","branch_name":"feat","patchsets":[{"num":2,"tip_sha":"` + mirrorForgeSHA +
			`","created_at":"` + time.Now().UTC().Format(time.RFC3339) + `"}],` +
			`"checks":{"state":"` + state + `","required":[],"optional":[]}}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/mirror/status", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"refs":[` + inFlightRow + `]}`))
	})
	return mux, &lands
}

// Right after GitHub receives the tip, CI has not registered its run yet:
// the plain checks_missing that follows is waited out like running checks.
func TestRunSubmitAfterMirrorWaitsForChecksToReport(t *testing.T) {
	fastMirrorPoll(t)
	fastChecksPoll(t)
	// The first aggregate read is the mirror wait's.
	mux, lands := caughtUpChecksStub(t, "missing", "missing", "pending", "success")
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"checks not reported yet on R12 (bbbbbbb); waiting for build-and-test, lint", "submitted R12"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
	if n := lands.Load(); n != 3 {
		t.Errorf("land attempts = %d; want 3", n)
	}
}

// Checks that never report within checksStartGrace end the wait with the
// checks_missing refusal as it is.
func TestRunSubmitAfterMirrorChecksNeverReport(t *testing.T) {
	fastMirrorPoll(t)
	fastChecksPoll(t)
	oldGrace := checksStartGrace
	checksStartGrace = 5 * time.Millisecond
	t.Cleanup(func() { checksStartGrace = oldGrace })
	mux, lands := caughtUpChecksStub(t, "missing")
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "(checks_missing)") || strings.Contains(err.Error(), "mirror") {
		t.Fatalf("err = %v; want the plain checks_missing refusal", err)
	}
	if n := lands.Load(); n != 2 {
		t.Errorf("land attempts = %d; want 2", n)
	}
}
