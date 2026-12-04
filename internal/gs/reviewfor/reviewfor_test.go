package reviewfor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

const landedSHA = "1111111111111111111111111111111111111111"

// fakeServer answers the lookup for any commit in found, 404 not_landed for
// the rest, and records the paths asked.
func fakeServer(t *testing.T, found map[string]string) (*config.Config, *[]string) {
	t.Helper()
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/acme/api/commit/"), "/review")
		match, ok := found[sha]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_landed","message":"commit was not landed through a GitStack review"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"commit": sha, "match": match, "url": "https://gitstack.example/acme/api/reviews/R7",
			"review": map[string]any{
				"review_id": "R7", "title": "billing: proration service", "status": "landed",
				"branch_name": "billing", "base_branch": "main", "landed_at": "2026-10-13T10:00:00Z",
				"landed_merge_kind": "rebase", "landed_commit_sha": landedSHA,
			},
		})
	}))
	t.Cleanup(srv.Close)
	return &config.Config{Server: srv.URL, Token: "t"}, &paths
}

func run(t *testing.T, cfg *config.Config, opts Options, jsonOut bool) (string, error) {
	t.Helper()
	var out bytes.Buffer
	opts.Repo = "acme/api"
	err := Run(context.Background(), cfg, opts, render.New(&out, render.Options{Plain: true, JSON: jsonOut}))
	return out.String(), err
}

func TestRunPrintsTheReview(t *testing.T) {
	mid := strings.Repeat("2", 40)
	cfg, _ := fakeServer(t, map[string]string{mid: "landed_range", landedSHA: "landed_commit"})

	out, err := run(t, cfg, Options{Rev: mid}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"R7 billing: proration service\n",
		"status: landed (rebase) 2026-10-13T10:00:00Z\n",
		"url: https://gitstack.example/acme/api/reviews/R7\n",
		"commit: 222222222222 landed with the review (landed commit 111111111111)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	out, err = run(t, cfg, Options{Rev: landedSHA}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "commit: 111111111111 is the review's landed commit\n") {
		t.Errorf("exact match output:\n%s", out)
	}
}

func TestRunJSON(t *testing.T) {
	mid := strings.Repeat("2", 40)
	cfg, _ := fakeServer(t, map[string]string{mid: "landed_range"})
	out, err := run(t, cfg, Options{Rev: mid}, true)
	if err != nil {
		t.Fatal(err)
	}
	var got jsonOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	want := jsonOut{Commit: mid, ReviewID: "R7", Title: "billing: proration service", Status: "landed",
		URL: "https://gitstack.example/acme/api/reviews/R7", Match: "landed_range", Branch: "billing",
		BaseBranch: "main", MergeKind: "rebase", LandedAt: "2026-10-13T10:00:00Z", LandedCommitSHA: landedSHA}
	if got != want {
		t.Errorf("json = %+v\nwant %+v", got, want)
	}
}

func TestRunNotLanded(t *testing.T) {
	cfg, _ := fakeServer(t, nil)
	_, err := run(t, cfg, Options{Rev: "abcdef1234"}, false)
	if err == nil || !strings.Contains(err.Error(), "commit abcdef1234 was not landed through a GitStack review") {
		t.Fatalf("err = %v; want the not-landed message", err)
	}
}

// A revision the local clone resolves goes to the server as its full id;
// one it cannot resolve and that is not hex never reaches the server.
func TestRunResolvesLocally(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "one")
	head := git("rev-parse", "HEAD")

	cfg, paths := fakeServer(t, map[string]string{head: "landed_commit"})
	if _, err := run(t, cfg, Options{Rev: "HEAD", Workdir: dir}, false); err != nil {
		t.Fatal(err)
	}
	if len(*paths) != 1 || (*paths)[0] != "/api/v1/repos/acme/api/commit/"+head+"/review" {
		t.Errorf("asked %v; want HEAD resolved to %s", *paths, head)
	}

	if _, err := run(t, cfg, Options{Rev: "no-such-branch", Workdir: dir}, false); err == nil || !strings.Contains(err.Error(), "is not a commit here") {
		t.Errorf("err = %v; want a local refusal", err)
	}
	if len(*paths) != 1 {
		t.Errorf("an unresolvable non-hex rev reached the server: %v", *paths)
	}
}
