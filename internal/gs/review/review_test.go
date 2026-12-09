package review

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

func newStub(t *testing.T, mux *http.ServeMux) (*config.Config, *httptest.Server) {
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &config.Config{Server: ts.URL, Token: "tok"}, ts
}

func TestRunCreateHappy(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		called = true
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"slice_tip_sha"`) {
			t.Errorf("body missing slice_tip_sha: %s", body)
		}
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R7", "position_in_stack": 2})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "x", Range: "",
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Errorf("endpoint not called")
	}
	if !strings.Contains(out.String(), "R7") {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestRunSubmitSurfacesServerError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		w.Write([]byte(`{"error":{"code":"dependency_not_landed"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Submit: true, ReviewID: "R2", Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "dependency_not_landed") {
		t.Errorf("expected surfaced server error, got %v", err)
	}
}

func TestRunSubmitSendsSkipChecks(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/land", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"skip_checks":true`) {
			t.Errorf("body = %s", body)
		}
		w.Write([]byte(`{"landed":[],"new_base_sha":"","restacked":[],"needs_rebase":[]}`))
	})
	cfg, _ := newStub(t, mux)
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R2", SkipChecks: true, Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

func TestRunLGTMSubmits(t *testing.T) {
	mux := http.NewServeMux()
	hit := false
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/submit", func(w http.ResponseWriter, r *http.Request) {
		hit = true
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"verdict":"lgtm"`) {
			t.Errorf("body missing verdict: %s", body)
		}
		w.Write([]byte(`{"commit_sha":"abc"}`))
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", LGTM: true, ReviewID: "R1", Stdout: &out,
	}); err != nil {
		t.Fatal(err)
	}
	if !hit {
		t.Errorf("submit not called")
	}
	if !strings.Contains(out.String(), "approved R1") {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestRunLGTMStackApprovesTheStack(t *testing.T) {
	mux := http.NewServeMux()
	hit := false
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/lgtm_stack", func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.Write([]byte(`{"review_id":"R2","lgtm_stack":{"given":["R1","R2","R3"],"failed":[]}}`))
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", LGTM: true, Stack: true, ReviewID: "R2", Stdout: &out,
	}); err != nil {
		t.Fatal(err)
	}
	if !hit {
		t.Errorf("lgtm_stack not called")
	}
	if got := out.String(); got != "approved R1 R2 R3\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestRunLGTMStackPartialFailureFails(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/lgtm_stack", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"lgtm_stack":{"given":["R1"],"failed":[{"review_id":"R2","code":"owners_approval_required","message":"only a repo owner can approve"}]}}`))
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", LGTM: true, Stack: true, ReviewID: "R1", Stdout: &out,
	})
	if err == nil {
		t.Fatal("partial stack approve succeeded; want an error naming R2")
	}
	if !strings.Contains(err.Error(), "R2: only a repo owner can approve") {
		t.Errorf("error = %v", err)
	}
	if out.String() != "approved R1\n" {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestRunLGTMStackSurfacesNothingToApprove(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/lgtm_stack", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"nothing_to_lgtm","message":"this stack has no review for you to LGTM"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", LGTM: true, Stack: true, ReviewID: "R1", Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "no review for you to LGTM") {
		t.Errorf("err = %v", err)
	}
}

func TestRunLGTMStackRefusesPatchset(t *testing.T) {
	cfg := &config.Config{Server: "http://x", Token: "t"}
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", LGTM: true, Stack: true, ReviewID: "R1", Patchset: 2, Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "--patchset") {
		t.Errorf("err = %v", err)
	}
}

func TestRunMissingSubverbErrors(t *testing.T) {
	cfg := &config.Config{Server: "http://x", Token: "t"}
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Stdout: io.Discard}); err == nil {
		t.Errorf("expected error for no subverb")
	}
}

func TestFormatLandResult(t *testing.T) {
	out := landResponse{
		Landed: []landedEntry{
			{ReviewID: "R1", LandedCommitSHA: "abc111"},
			{ReviewID: "R2", LandedCommitSHA: "abc222"},
		},
		NewBaseSHA: "def000",
		Restacked: []restackedEntry{
			{ReviewID: "R3", NewPatchset: 4, NewTip: "ghi333"},
		},
		NeedsRebase: []needsRebaseEntry{
			{ReviewID: "R4", ConflictingFiles: []string{"a.go", "b.go"}, Onto: "def000"},
		},
	}
	got := formatLandResult(render.New(&bytes.Buffer{}, render.Options{Plain: true}), out)

	wantLines := []string{
		"submitted R1 → main abc111",
		"submitted R2 → main abc222",
		"restacked R3 → patchset 4",
		"needs rebase: R4 (conflicts: a.go, b.go)",
	}
	for _, want := range wantLines {
		if !strings.Contains(got, want) {
			t.Errorf("formatLandResult output missing %q\ngot:\n%s", want, got)
		}
	}

	// Ordering: all landed lines first, then restacked, then needs rebase.
	idxLanded := strings.Index(got, "submitted R2 → main abc222")
	idxRestacked := strings.Index(got, "restacked R3 → patchset 4")
	idxNeeds := strings.Index(got, "needs rebase: R4")
	if !(idxLanded < idxRestacked && idxRestacked < idxNeeds) {
		t.Errorf("formatLandResult ordering wrong: landed=%d restacked=%d needs=%d\ngot:\n%s",
			idxLanded, idxRestacked, idxNeeds, got)
	}
}

func TestFormatLandResultMirrorStates(t *testing.T) {
	base := landResponse{
		Landed: []landedEntry{{ReviewID: "R1", LandedCommitSHA: "abc111"}},
	}

	// No github_mirror field (older server / unmirrored repo): no extra output.
	got := formatLandResult(render.New(&bytes.Buffer{}, render.Options{Plain: true}), base)
	if strings.Contains(got, "mirror") {
		t.Errorf("unexpected mirror output without field:\n%s", got)
	}

	// ok: stays quiet.
	ok := base
	ok.GitHubMirror = &mirrorPushEntry{Ref: "refs/heads/main", State: "ok", SHA: "abc111"}
	got = formatLandResult(render.New(&bytes.Buffer{}, render.Options{Plain: true}), ok)
	if strings.Contains(got, "mirror") {
		t.Errorf("ok mirror state should print nothing:\n%s", got)
	}

	// failed: a warning that the land is on GitStack only, naming the
	// branch, the error, and the command that catches GitHub up.
	failed := base
	failed.GitHubMirror = &mirrorPushEntry{Ref: "refs/heads/main", State: "failed",
		Error: "git push mirror: exit status 1:\n! [remote rejected] refused"}
	got = formatLandResult(render.New(&bytes.Buffer{}, render.Options{Plain: true}), failed)
	for _, want := range []string{"warning: the land is on GitStack, but GitHub does not have it yet", "push of main to GitHub failed", "remote rejected", "next: gs repo resync-github   (retries the push", "fix that on GitHub first", "gs repo mirror-status"} {
		if !strings.Contains(got, want) {
			t.Errorf("failed output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\n! [remote") {
		t.Errorf("error not flattened:\n%s", got)
	}

	// pending: a dim pointer to mirror-status.
	pending := base
	pending.GitHubMirror = &mirrorPushEntry{Ref: "refs/heads/main", State: "pending"}
	got = formatLandResult(render.New(&bytes.Buffer{}, render.Options{Plain: true}), pending)
	if !strings.Contains(got, "still running") || !strings.Contains(got, "gs repo mirror-status") {
		t.Errorf("pending output missing hint:\n%s", got)
	}
}

// An LGTM the landing policy does not count says so, and why; one that
// counts, or an answer from a server too old to say, is a plain approved.
func TestRunLGTMSaysWhenItDoesNotCount(t *testing.T) {
	for _, tt := range []struct {
		name, body, want string
	}{
		{"reader", `{"review_id":"R5","lgtm":{"counts":false,"reason":"no_write"}}`,
			"approved R5 (doesn't count toward landing: you have read access)\n"},
		{"pull request", `{"review_id":"R5","lgtm":{"counts":false,"reason":"unknown_pusher"}}`,
			"approved R5 (doesn't count toward landing: no one can tell who pushed this pull request)\n"},
		{"reason gs does not know", `{"review_id":"R5","lgtm":{"counts":false,"reason":"something_new"}}`,
			"approved R5 (doesn't count toward landing)\n"},
		{"writer", `{"review_id":"R5","lgtm":{"counts":true}}`, "approved R5\n"},
		{"older server", `{"review_id":"R5"}`, "approved R5\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v1/repos/demo/reviews/R5/submit", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(tt.body))
			})
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			if err := Run(context.Background(), cfg, Options{
				RepoName: "demo", LGTM: true, ReviewID: "R5", Stdout: &out,
			}); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tt.want {
				t.Errorf("stdout = %q; want %q", got, tt.want)
			}
		})
	}
}
