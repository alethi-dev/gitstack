package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestRunRebaseStackFanOutsBottomUp(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	m := seedThreeReviewManifest(t, wd)
	_ = m

	var (
		mu   sync.Mutex
		seen []string
	)
	mux := http.NewServeMux()
	for _, rid := range []string{"R1", "R2", "R3"} {
		mux.HandleFunc("/api/v1/repos/demo/reviews/"+rid+"/rebase", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/demo/reviews/"), "/rebase"))
			mu.Unlock()
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		})
	}
	// syncManifestFromServer hits GET branches/<branch>/manifest.
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": strings.Repeat("c", 40),
				"reviews": []map[string]any{
					{"review_id": "R1", "tip_sha": strings.Repeat("a", 40)},
					{"review_id": "R2", "tip_sha": strings.Repeat("b", 40)},
					{"review_id": "R3", "tip_sha": strings.Repeat("c", 40)},
				},
			},
			"reviews": []map[string]any{},
		})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Rebase: true, Stack: true, Branch: "feat", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("err = %v\nstdout=%s", err, out.String())
	}
	want := []string{"R1", "R2", "R3"}
	if len(seen) != 3 {
		t.Fatalf("calls = %v; want %v", seen, want)
	}
	for i, rid := range want {
		if seen[i] != rid {
			t.Errorf("call[%d] = %s; want %s", i, seen[i], rid)
		}
	}
	if !strings.Contains(out.String(), "rebased R1") ||
		!strings.Contains(out.String(), "rebased R2") ||
		!strings.Contains(out.String(), "rebased R3") {
		t.Errorf("missing rebased lines: %q", out.String())
	}
}

func TestRunRebaseStackStopsAtFirstFailure(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	seedThreeReviewManifest(t, wd)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/rebase", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/rebase", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"error":{"code":"conflict"}}`))
	})
	r3Called := false
	mux.HandleFunc("/api/v1/repos/demo/reviews/R3/rebase", func(w http.ResponseWriter, r *http.Request) {
		r3Called = true
		w.WriteHeader(200)
	})
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": strings.Repeat("c", 40),
				"reviews": []map[string]any{},
			},
			"reviews": []map[string]any{},
		})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Rebase: true, Stack: true, Branch: "feat", Stdout: &out,
	})
	if err == nil {
		t.Fatalf("err = nil; want non-nil")
	}
	if r3Called {
		t.Errorf("R3 should not be called after R2 failed")
	}
	if !strings.Contains(out.String(), "stopped at R2") {
		t.Errorf("stdout missing 'stopped at R2': %q", out.String())
	}
}

func TestRunRebaseStackEmptyManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	// Save an empty manifest for "feat" with no reviews.
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "feat", BranchTip: strings.Repeat("a", 40)}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Rebase: true, Stack: true, Branch: "feat", Stdout: &out,
	})
	if err != nil {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(out.String(), "no reviews on branch feat") {
		t.Errorf("stdout = %q", out.String())
	}
}
