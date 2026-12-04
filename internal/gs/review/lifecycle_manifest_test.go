package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// seedThreeReviewManifest writes a fixture manifest with three rows. Tip SHAs
// are synthetic (fixed-length hex) — none of the validators look at git
// reachability for the lifecycle subverbs in isolation.
func seedThreeReviewManifest(t *testing.T, wd string) *manifest.Manifest {
	t.Helper()
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: sha('c'),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: sha('a')},
			{ReviewID: "R2", TipSHA: sha('b')},
			{ReviewID: "R3", TipSHA: sha('c')},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestApplySplitMutation(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	at := strings.Repeat("9", 40)
	if err := applySplitMutation(m, "R2", "R7", at); err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 4 {
		t.Fatalf("Reviews = %+v", m.Reviews)
	}
	if m.Reviews[1].ReviewID != "R2" || m.Reviews[1].TipSHA != at {
		t.Errorf("Reviews[1] = %+v", m.Reviews[1])
	}
	if m.Reviews[2].ReviewID != "R7" || m.Reviews[2].TipSHA != strings.Repeat("b", 40) {
		t.Errorf("Reviews[2] = %+v", m.Reviews[2])
	}
	if m.BranchTip != strings.Repeat("c", 40) {
		t.Errorf("BranchTip changed: %s", m.BranchTip)
	}
}

func TestApplySplitMutationMissing(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applySplitMutation(m, "R99", "R100", strings.Repeat("9", 40)); err == nil {
		t.Errorf("expected error for missing review")
	}
}

func TestApplyMergeMutation(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyMergeMutation(m, "R1", "R2"); err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 2 || m.Reviews[0].ReviewID != "R1" || m.Reviews[0].TipSHA != strings.Repeat("b", 40) {
		t.Errorf("Reviews = %+v", m.Reviews)
	}
	if m.Reviews[1].ReviewID != "R3" {
		t.Errorf("Reviews[1] = %+v", m.Reviews[1])
	}
	if m.BranchTip != strings.Repeat("c", 40) {
		t.Errorf("BranchTip changed: %s", m.BranchTip)
	}
}

func TestApplyMergeMutationNonAdjacent(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyMergeMutation(m, "R1", "R3"); err == nil {
		t.Errorf("expected error for non-adjacent merge")
	}
}

func TestApplyReorderMutation(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyReorderMutation(m, []string{"R2", "R1", "R3"}); err != nil {
		t.Fatal(err)
	}
	if m.Reviews[0].ReviewID != "R2" || m.Reviews[1].ReviewID != "R1" || m.Reviews[2].ReviewID != "R3" {
		t.Errorf("order = %+v", m.Reviews)
	}
	if m.BranchTip != strings.Repeat("c", 40) {
		t.Errorf("BranchTip = %s", m.BranchTip)
	}
}

func TestApplyReorderMutationBadList(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyReorderMutation(m, []string{"R1", "R2"}); err == nil {
		t.Errorf("expected error for short list")
	}
	if err := applyReorderMutation(m, []string{"R1", "R1", "R3"}); err == nil {
		t.Errorf("expected error for duplicate id")
	}
	if err := applyReorderMutation(m, []string{"R1", "R2", "R9"}); err == nil {
		t.Errorf("expected error for unknown id")
	}
}

func TestApplyAbandonMutationTop(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyAbandonMutation(m, "R3"); err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 2 || m.Reviews[1].ReviewID != "R2" {
		t.Errorf("Reviews = %+v", m.Reviews)
	}
	if m.BranchTip != strings.Repeat("b", 40) {
		t.Errorf("BranchTip = %s", m.BranchTip)
	}
}

func TestApplyAbandonMutationMiddle(t *testing.T) {
	dir := t.TempDir()
	m := seedThreeReviewManifest(t, dir)
	if err := applyAbandonMutation(m, "R2"); err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 2 || m.Reviews[1].ReviewID != "R3" {
		t.Errorf("Reviews = %+v", m.Reviews)
	}
	if m.BranchTip != strings.Repeat("c", 40) {
		t.Errorf("BranchTip moved unexpectedly: %s", m.BranchTip)
	}
}

func TestApplyAbandonMutationOnly(t *testing.T) {
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)}},
	}
	if err := applyAbandonMutation(m, "R1"); err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 0 || m.BranchTip != "" {
		t.Errorf("post-state = %+v", m)
	}
}

// ----- end-to-end via Run() ------------------------------------------------

// realRepoWithCommits seeds a temp git working tree with N empty commits on
// branch "feat" and returns (wd, [sha for each commit oldest→newest]).
func realRepoWithCommits(t *testing.T, n int) (string, []string) {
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
	shas := make([]string, 0, n)
	for i := range n {
		_ = i
		run("commit", "--allow-empty", "-q", "-m", "c")
		out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		shas = append(shas, strings.TrimSpace(string(out)))
	}
	t.Chdir(dir)
	return dir, shas
}

func TestRunSplitWritesManifest(t *testing.T) {
	wd, shas := realRepoWithCommits(t, 3)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: shas[2],
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: shas[2]}},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/split", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"new_review_id": "R2", "position_in_stack": 2})
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Split: true, ReviewID: "R1",
		At: "HEAD~1", NewTitle: "upper", Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 2 {
		t.Fatalf("Reviews = %+v", m.Reviews)
	}
	if m.Reviews[0].ReviewID != "R1" || m.Reviews[0].TipSHA != shas[1] {
		t.Errorf("Reviews[0] = %+v want R1 at %s", m.Reviews[0], shas[1])
	}
	if m.Reviews[1].ReviewID != "R2" || m.Reviews[1].TipSHA != shas[2] {
		t.Errorf("Reviews[1] = %+v want R2 at %s", m.Reviews[1], shas[2])
	}
	if m.BranchTip != shas[2] {
		t.Errorf("BranchTip = %s want %s", m.BranchTip, shas[2])
	}
}

func TestRunMergeWritesManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	sha := strings.Repeat("a", 40)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("c", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
			{ReviewID: "R3", TipSHA: strings.Repeat("c", 40)},
		},
	}
	_ = sha
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/merge_adjacent", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"merged_review_id": "R1"})
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Merge: true,
		ReviewID: "R1", ReviewID2: "R2", Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 2 {
		t.Fatalf("Reviews = %+v", m.Reviews)
	}
	if m.Reviews[0].ReviewID != "R1" || m.Reviews[0].TipSHA != strings.Repeat("b", 40) {
		t.Errorf("Reviews[0] = %+v", m.Reviews[0])
	}
}

func TestRunMergeServerErrorLeavesManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("c", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
			{ReviewID: "R3", TipSHA: strings.Repeat("c", 40)},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/merge_adjacent", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		w.Write([]byte(`{"error":{"code":"not_adjacent"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Merge: true,
		ReviewID: "R1", ReviewID2: "R3", Stdout: new(bytes.Buffer),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 3 {
		t.Errorf("manifest mutated after server error: %+v", m.Reviews)
	}
}

func TestRunReorderWritesManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("c", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
			{ReviewID: "R3", TipSHA: strings.Repeat("c", 40)},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/reorder", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Reorder: true,
		ReviewIDs: []string{"R3", "R1", "R2"}, Branch: "feat",
		Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if m.Reviews[0].ReviewID != "R3" || m.Reviews[1].ReviewID != "R1" || m.Reviews[2].ReviewID != "R2" {
		t.Errorf("order = %+v", m.Reviews)
	}
	if m.BranchTip != strings.Repeat("b", 40) {
		t.Errorf("BranchTip = %s want b's tip", m.BranchTip)
	}
}

func TestRunAbandonWritesManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("c", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
			{ReviewID: "R3", TipSHA: strings.Repeat("c", 40)},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R3/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": nil})
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R3",
		Stdout: new(bytes.Buffer),
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 2 || m.BranchTip != strings.Repeat("b", 40) {
		t.Errorf("post-state = %+v", m)
	}
}

// TestRunAbandonTopResetsLocalBranch: abandoning the top review moves the
// manifest's branch_tip down to the review below, and the server moves
// refs/heads/<branch> with it (issue #242). The local branch must follow, or
// the clone is left with local tip != branch_tip and the next push is
// rejected. The reset only fires when it is unambiguous: HEAD attached on the
// branch, sitting exactly at the pre-abandon tip, clean tree.
func TestRunAbandonTopResetsLocalBranch(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "--allow-empty", "-q", "-m", "c2")
	out, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		// The reset is gated on the server's post-abandon manifest confirming
		// the new branch_tip, so the stub must return one like the real
		// aggregate response does.
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: c1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		}})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: &buf,
	}); err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(wd)
	if len(m.Reviews) != 1 || m.BranchTip != c1 {
		t.Errorf("post-state = %+v", m)
	}
	head, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(head)); got != c1 {
		t.Errorf("local branch tip = %s, want %s (must follow branch_tip after abandon-of-top)", got, c1)
	}
}

// TestRunAbandonTopUpdatesRemoteTrackingRef: the server-confirmed ref move
// must also be mirrored into refs/remotes/origin/<branch>. gs push arms
// --force-with-lease off the tracking ref; leaving it at the abandoned tip
// arms every later lease with a value the server no longer holds, wedging the
// branch in a push/sync loop (issue #250).
func TestRunAbandonTopUpdatesRemoteTrackingRef(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "--allow-empty", "-q", "-m", "c2")
	out, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	// The last push left the tracking ref at the pre-abandon tip.
	run("update-ref", "refs/remotes/origin/feat", c2)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: c1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		}})
	})
	cfg, _ := newStub(t, mux)
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: new(bytes.Buffer),
	}); err != nil {
		t.Fatal(err)
	}
	tracking, err := exec.Command("git", "-C", wd, "rev-parse", "refs/remotes/origin/feat").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(tracking)); got != c1 {
		t.Errorf("tracking ref = %s, want %s (must mirror the server-confirmed ref move, or the next force-with-lease is armed stale)", got, c1)
	}
}

// TestRunAbandonTopUpdatesTrackingRefWhenResetSkipped: the tracking-ref
// mirror follows the SERVER-confirmed move, not the local reset — when the
// reset is deferred to gs sync (here: detached HEAD), the ref must update
// anyway, or the sync-then-push route wedges on the same stale lease.
func TestRunAbandonTopUpdatesTrackingRefWhenResetSkipped(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "--allow-empty", "-q", "-m", "c2")
	out, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	run("update-ref", "refs/remotes/origin/feat", c2)
	// Detached HEAD: abandonResetLocalBranch declines and the user is pointed
	// at gs sync.
	run("checkout", "-q", "--detach", c1)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: c1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		}})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: &buf,
	}); err != nil {
		t.Fatal(err)
	}
	branchTip, err := exec.Command("git", "-C", wd, "rev-parse", "refs/heads/feat").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(branchTip)); got != c2 {
		t.Errorf("local branch = %s; must stay at %s when HEAD is detached", got, c2)
	}
	if !strings.Contains(buf.String(), "gs sync") {
		t.Errorf("output should point at gs sync when the branch was not reset; got %q", buf.String())
	}
	tracking, err := exec.Command("git", "-C", wd, "rev-parse", "refs/remotes/origin/feat").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(tracking)); got != c1 {
		t.Errorf("tracking ref = %s, want %s (server confirmed the move even though the local reset was skipped)", got, c1)
	}
}

// TestRunAbandonTopSkipsResetWhenHeadElsewhere: the reset must not fire when
// HEAD isn't sitting at the pre-abandon tip — resetting from an unexpected
// position could discard commits the manifest never covered. The user is
// pointed at gs sync instead.
func TestRunAbandonTopSkipsResetWhenHeadElsewhere(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	// HEAD stays at c1; the manifest claims a (fake) tip beyond it.
	fakeTip := strings.Repeat("d", 40)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: fakeTip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: fakeTip},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: c1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		}})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: &buf,
	}); err != nil {
		t.Fatal(err)
	}
	head, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(head)); got != c1 {
		t.Errorf("HEAD moved to %s; must stay at %s when it wasn't at the old tip", got, c1)
	}
	if !strings.Contains(buf.String(), "gs sync") {
		t.Errorf("output should point at gs sync when the branch was not reset; got %q", buf.String())
	}
}

// TestRunAbandonTopSkipsResetWhenServerDisagrees: the client decides "the
// abandoned review was top" from its LOCAL manifest, but the ref move is the
// SERVER's call. With a stale local manifest (another clone stacked a review
// on top), the server absorbs mid-stack and moves nothing — the response
// manifest's branch_tip won't match the client's computation, and the reset
// must not fire.
func TestRunAbandonTopSkipsResetWhenServerDisagrees(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "--allow-empty", "-q", "-m", "c2")
	out, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	serverTip := strings.Repeat("e", 40) // the server knows a higher top this clone never synced
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: serverTip,
			Reviews: []manifest.ManifestRow{
				{ReviewID: "R1", TipSHA: c1},
				{ReviewID: "R3", TipSHA: serverTip},
			},
		}})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: &buf,
	}); err != nil {
		t.Fatal(err)
	}
	head, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(head)); got != c2 {
		t.Errorf("HEAD moved to %s; the server did not confirm a ref move, so the branch must stay at %s", got, c2)
	}
	if !strings.Contains(buf.String(), "gs sync") {
		t.Errorf("output should point at gs sync when the server view diverges; got %q", buf.String())
	}
}

// After an abandon of the top review, the manifest mirror ref holds the
// server's post-abandon manifest, so the local file reads as mirrored and
// a write on another branch can take the slot.
func TestRunAbandonTopMirrorsTheServersManifest(t *testing.T) {
	wd, c1 := gitRepoFixture(t)
	if out, err := exec.Command("git", "-C", wd, "commit", "--allow-empty", "-q", "-m", "c2").CombinedOutput(); err != nil {
		t.Fatalf("commit: %v: %s", err, out)
	}
	out, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	seed := &manifest.Manifest{Branch: "feat", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}}}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	blob, err := manifest.MarshalPersistent(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := repostate.UpdateManifestMirrorRef(context.Background(), wd, "feat", blob); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2/abandon", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": &manifest.Manifest{
			Branch: "feat", BranchTip: c1, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		}})
	})
	cfg, _ := newStub(t, mux)
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", Workdir: wd, Abandon: true, ReviewID: "R2",
		Stdout: new(bytes.Buffer)}); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if !repostate.ManifestMirrored(context.Background(), wd, m) {
		t.Errorf("after the abandon the local manifest %+v is not mirrored; the slot would read as an unpushed stack", m)
	}
}
