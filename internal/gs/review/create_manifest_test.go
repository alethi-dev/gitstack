package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// gitRepoFixture creates a temp git working tree with one commit on branch
// "feat" and returns (workdir, headSHA). The current process's cwd is also
// switched to the workdir for the lifetime of the test so resolveRange and
// currentBranch (which shell out to git) see the right repo.
func gitRepoFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q", "-b", "feat")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	run("commit", "--allow-empty", "-q", "-m", "c1")
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	headSHA := strings.TrimSpace(string(head))
	t.Chdir(dir)
	return dir, headSHA
}

func TestRunCreateWritesManifestEmpty(t *testing.T) {
	wd, head := gitRepoFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R1", "position_in_stack": 1})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "x", Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(wd)
	if err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	if m.Branch != "feat" {
		t.Errorf("Branch = %q", m.Branch)
	}
	if m.BranchTip != head {
		t.Errorf("BranchTip = %s want %s", m.BranchTip, head)
	}
	if len(m.Reviews) != 1 || m.Reviews[0].ReviewID != "R1" || m.Reviews[0].TipSHA != head {
		t.Errorf("Reviews = %+v", m.Reviews)
	}
}

func TestRunCreateAppendsToExisting(t *testing.T) {
	wd, head := gitRepoFixture(t)
	// Seed an R1 already covering HEAD.
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	// Add a second commit so HEAD~1..HEAD has a valid range.
	cmd := exec.Command("git", "commit", "--allow-empty", "-q", "-m", "c2")
	cmd.Dir = wd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	newHead, _ := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	newHeadSHA := strings.TrimSpace(string(newHead))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R2", "position_in_stack": 2})
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "y",
		Range: "HEAD~1..HEAD", Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 2 || m.Reviews[1].ReviewID != "R2" || m.Reviews[1].TipSHA != newHeadSHA {
		t.Errorf("Reviews = %+v", m.Reviews)
	}
	if m.BranchTip != newHeadSHA {
		t.Errorf("BranchTip = %s want %s", m.BranchTip, newHeadSHA)
	}
}

func TestRunCreateRejectsBadBase(t *testing.T) {
	wd, head := gitRepoFixture(t)
	wrongTip := strings.Repeat("a", 40)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: wrongTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: wrongTip}},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "commit", "--allow-empty", "-q", "-m", "c2")
	cmd.Dir = wd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "y",
		Range: "HEAD~1..HEAD", Stdout: new(bytes.Buffer),
	})
	if err == nil || !strings.Contains(err.Error(), "range base") {
		t.Fatalf("expected range-base error, got %v", err)
	}
	if called {
		t.Errorf("server endpoint should not have been called")
	}
	// Manifest unchanged.
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 1 || m.Reviews[0].TipSHA != wrongTip {
		t.Errorf("Reviews mutated: %+v", m.Reviews)
	}
	_ = head
}

func TestRunCreateNoManifestWriteOnServerError(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"branch_not_found"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "x", Stdout: new(bytes.Buffer),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if _, err := manifest.Load(wd); err != manifest.ErrNotFound {
		t.Errorf("manifest should be absent, got %v", err)
	}
}

func TestRunCreateWritesFixesIntoManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R1", "position_in_stack": 1})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "x",
		Fixes: []string{"121", "#121", "I7"}, Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(wd)
	if err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	if len(m.Fixes) != 2 || m.Fixes[0] != "#121" || m.Fixes[1] != "I7" {
		t.Errorf("Fixes = %v, want [#121 I7]", m.Fixes)
	}
	if !strings.Contains(out.String(), "fixes #121, I7") {
		t.Errorf("output missing fixes note: %q", out.String())
	}
}

func TestRunCreateMergesFixesAcrossCarves(t *testing.T) {
	wd, head := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
		Fixes:     manifest.Refs{"#121"},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "commit", "--allow-empty", "-q", "-m", "c2")
	cmd.Dir = wd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R2", "position_in_stack": 2})
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "y",
		Range: "HEAD~1..HEAD", Fixes: []string{"#121", "122"}, Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Fixes) != 2 || m.Fixes[0] != "#121" || m.Fixes[1] != "#122" {
		t.Errorf("Fixes = %v, want [#121 #122]", m.Fixes)
	}
}

func TestRunCreateWithoutFixesLeavesManifestFixesAlone(t *testing.T) {
	wd, head := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
		Fixes:     manifest.Refs{"#121"},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "commit", "--allow-empty", "-q", "-m", "c2")
	cmd.Dir = wd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R2", "position_in_stack": 2})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "y",
		Range: "HEAD~1..HEAD", Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Fixes) != 1 || m.Fixes[0] != "#121" {
		t.Errorf("Fixes = %v, want [#121]", m.Fixes)
	}
	if strings.Contains(out.String(), "fixes #") {
		t.Errorf("no fixes note expected when the create declares none: %q", out.String())
	}
}

func TestRunCreateRejectsMalformedFixes(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	called := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Create: true, Title: "x",
		Fixes: []string{"I 1"}, Stdout: new(bytes.Buffer),
	})
	if err == nil || !strings.Contains(err.Error(), "issue reference") {
		t.Fatalf("want an issue-reference error, got %v", err)
	}
	if called {
		t.Errorf("server endpoint should not have been called")
	}
	if _, err := manifest.Load(wd); err != manifest.ErrNotFound {
		t.Errorf("manifest should be absent, got %v", err)
	}
}

// A create prints the review's web URL alone on the line after "created",
// and reports the review to a caller that asks.
func TestRunCreatePrintsReviewURL(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/acme/demo/reviews", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"review_id": "R7", "position_in_stack": 1})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	var created CreateResult
	err := Run(context.Background(), cfg, Options{
		RepoName: "acme/demo", Workdir: wd, Create: true, Title: "x", Stdout: &out, Created: &created,
	})
	if err != nil {
		t.Fatal(err)
	}
	url := cfg.Server + "/acme/demo/reviews/R7"
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 2 || lines[0] != "created R7 (position 1)" || lines[1] != url {
		t.Errorf("output = %q; want the created line, then %s alone", out.String(), url)
	}
	if created != (CreateResult{ReviewID: "R7", Position: 1, URL: url}) {
		t.Errorf("Created = %+v", created)
	}
}
