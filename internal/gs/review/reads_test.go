package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// diffRepoFixture builds a repo shaped like a real stack checkout:
//
//	main:  base -> trunk           (trunk advanced past the branch point)
//	feat:  base -> one -> two      (one = bottom review tip, two = upper tip)
//
// Returns the workdir, the branch point (merge-base of feat with main), and
// the two feature commit SHAs.
func diffRepoFixture(t *testing.T) (wd, branchPoint, c1, c2 string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	write("base.txt", "base\n")
	run("add", "base.txt")
	run("commit", "-q", "-m", "base")
	branchPoint = run("rev-parse", "HEAD")
	run("checkout", "-q", "-b", "feat")
	write("one.txt", "one\n")
	run("add", "one.txt")
	run("commit", "-q", "-m", "one")
	c1 = run("rev-parse", "HEAD")
	write("two.txt", "two\n")
	run("add", "two.txt")
	run("commit", "-q", "-m", "two")
	c2 = run("rev-parse", "HEAD")
	// Advance main past the branch point: the bottom review's base must
	// resolve to the branch point, not the moved trunk tip.
	run("checkout", "-q", "main")
	write("trunk.txt", "trunk\n")
	run("add", "trunk.txt")
	run("commit", "-q", "-m", "trunk")
	run("checkout", "-q", "feat")
	return dir, branchPoint, c1, c2
}

func serveAggregate(mux *http.ServeMux, reviewID string, agg map[string]any) {
	mux.HandleFunc("/api/v1/repos/demo/reviews/"+reviewID, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(agg)
	})
}

// The bottom review's patchset carries the empty BaseSHA sentinel, and
// `gs review diff` must resolve it to the merge-base with the base branch
// instead of handing git an empty endpoint.
func TestRunDiffBottomReviewResolvesMergeBase(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R711", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("bottom-review diff failed: %v", err)
	}
	if !strings.Contains(out.String(), "one.txt") {
		t.Errorf("diff missing the review's own change:\n%s", out.String())
	}
	// Diffing against the moved trunk tip instead of the branch point would
	// drag trunk-only changes into the review's diff.
	if strings.Contains(out.String(), "trunk.txt") {
		t.Errorf("diff includes base-branch drift (wrong left endpoint):\n%s", out.String())
	}
}

// TestRunDiffBottomReviewUsesOriginBase pins the preferred origin/<base> arm
// of resolveDiffBase. The other tests exercise only the bare-branch fallback
// because diffRepoFixture has no remote; here the repo gets a real origin and
// the local base branch is deleted, so only origin/main can supply the
// merge-base (which is also the linked-worktree reality, where the local base
// branch may not exist).
func TestRunDiffBottomReviewUsesOriginBase(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = wd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	bare := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	run("remote", "add", "origin", bare)
	run("push", "-q", "origin", "main", "feat")
	run("fetch", "-q", "origin")
	run("checkout", "-q", "feat")
	run("branch", "-q", "-D", "main")
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R711", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("bottom-review diff via origin/main failed: %v", err)
	}
	if !strings.Contains(out.String(), "one.txt") {
		t.Errorf("diff missing the review's own change:\n%s", out.String())
	}
	if strings.Contains(out.String(), "trunk.txt") {
		t.Errorf("diff includes base-branch drift (wrong left endpoint):\n%s", out.String())
	}
}

// --patchset N must keep working for bottom reviews: an older patchset also
// carries the empty-base sentinel.
func TestRunDiffBottomReviewPatchsetFlag(t *testing.T) {
	wd, _, c1, c2 := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
			{"num": 2, "kind": "extended", "base_sha": "", "tip_sha": c2},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R711", Patchset: 1, Stdout: &out,
	})
	if err != nil {
		t.Fatalf("bottom-review --patchset 1 diff failed: %v", err)
	}
	if !strings.Contains(out.String(), "one.txt") || strings.Contains(out.String(), "two.txt") {
		t.Errorf("patchset 1 diff wrong slice:\n%s", out.String())
	}
}

// Upper reviews carry a recorded BaseSHA (the tip of the review below) and
// must diff exactly that slice, unchanged by the fix.
func TestRunDiffUpperReviewUsesRecordedBase(t *testing.T) {
	wd, _, c1, c2 := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R712", map[string]any{
		"review_id": "R712", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": c1, "tip_sha": c2},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R712", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("upper-review diff failed: %v", err)
	}
	if !strings.Contains(out.String(), "two.txt") || strings.Contains(out.String(), "one.txt") {
		t.Errorf("upper review diff wrong slice:\n%s", out.String())
	}
}

// A genuinely missing object (well-formed sha, absent locally) keeps the
// fetch hint: fetching really can fix it.
func TestRunDiffMissingObjectKeepsFetchHint(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	missing := strings.Repeat("0123", 10) // 40 hex chars, not in the repo
	mux := http.NewServeMux()
	serveAggregate(mux, "R712", map[string]any{
		"review_id": "R712", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": missing, "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R712", Stdout: new(bytes.Buffer),
	})
	if err == nil {
		t.Fatal("diff of a missing object succeeded")
	}
	if !strings.Contains(err.Error(), "git fetch origin") {
		t.Errorf("missing-object failure lost the fetch hint: %v", err)
	}
	if strings.Contains(err.Error(), "internal error") {
		t.Errorf("missing-object failure misclassified as internal: %v", err)
	}
}

// An empty base that cannot be resolved (server reported no base branch) must
// produce an honest internal error before git is even invoked, never the
// fetch hint.
func TestRunDiffEmptyBaseNoBaseBranchIsInternalError(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R711", Stdout: new(bytes.Buffer),
	})
	if err == nil {
		t.Fatal("diff with no resolvable base succeeded")
	}
	if !strings.Contains(err.Error(), "internal error") {
		t.Errorf("unresolvable base not reported as internal error: %v", err)
	}
	if strings.Contains(err.Error(), "git fetch origin") {
		t.Errorf("unresolvable base got the dead-end fetch hint: %v", err)
	}
}

// The classifier itself: a malformed range (git's "ambiguous argument") is a
// gs bug, not a fetch problem; anything else keeps the fetch hint.
func TestClassifyDiffRunError(t *testing.T) {
	base, tip := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	wrapped := context.DeadlineExceeded // any sentinel to check %w plumbing

	err := classifyDiffRunError("fatal: ambiguous argument '': unknown revision or path not in the working tree.", "", tip, wrapped)
	if !strings.Contains(err.Error(), "internal error") || strings.Contains(err.Error(), "git fetch") {
		t.Errorf("ambiguous-argument not classified as internal: %v", err)
	}

	err = classifyDiffRunError("fatal: bad object "+base, base, tip, wrapped)
	if !strings.Contains(err.Error(), "git fetch origin") || strings.Contains(err.Error(), "internal error") {
		t.Errorf("bad-object lost the fetch hint: %v", err)
	}
}

// gs review show's diffstat line goes through the same base resolution; it was
// silently omitted for bottom reviews before the fix.
func TestRunShowBottomReviewDiffstat(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711", "title": "t", "status": "open",
		"branch_name": "feat", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Show: true, ReviewID: "R711", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(out.String(), "diffstat:") {
		t.Errorf("bottom review show missing diffstat:\n%s", out.String())
	}
}

// TestRunDiffBottomReviewResolvesDashLeadingBaseBranch pins the bare-branch
// fallback of resolveDiffBase to the refs/heads/ prefix: a base branch whose
// name starts with a dash must reach git as a ref, not as an option.
// The fixture repo has no remote, so only the local-branch arm can resolve.
func TestRunDiffBottomReviewResolvesDashLeadingBaseBranch(t *testing.T) {
	wd, _, c1, _ := diffRepoFixture(t)
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = wd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("update-ref", "refs/heads/-x", run("rev-parse", "main"))
	run("branch", "-q", "-D", "main")
	mux := http.NewServeMux()
	serveAggregate(mux, "R711", map[string]any{
		"review_id": "R711", "base_branch": "-x",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R711", Stdout: &out,
	})
	if err != nil {
		t.Fatalf("bottom-review diff with base branch -x failed: %v", err)
	}
	if !strings.Contains(out.String(), "one.txt") {
		t.Errorf("diff missing the review's own change:\n%s", out.String())
	}
	if strings.Contains(out.String(), "trunk.txt") {
		t.Errorf("diff includes base-branch drift (wrong left endpoint):\n%s", out.String())
	}
}

// A server's commit ids reach git as revisions. One shaped like an option
// (git diff would write the diff to the named file) or anything else that is
// not a full object id is refused before git runs, naming the server.
func TestRunDiffRefusesServerIDsThatAreNotObjectIDs(t *testing.T) {
	wd, _, c1, c2 := diffRepoFixture(t)
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]map[string]any{
		"option-shaped base":    {"num": 1, "base_sha": "--output=" + victim, "tip_sha": c2},
		"option-shaped tip":     {"num": 1, "base_sha": c1, "tip_sha": "--output=" + victim},
		"short base":            {"num": 1, "base_sha": c1[:12], "tip_sha": c2},
		"uppercase tip":         {"num": 1, "base_sha": c1, "tip_sha": strings.ToUpper(c2)},
		"a revision expression": {"num": 1, "base_sha": "HEAD~1", "tip_sha": c2},
		"option-shaped commit":  {"num": 1, "base_sha": c1, "tip_sha": c2, "commit_shas": []string{"--all"}},
	}
	for name, ps := range cases {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			serveAggregate(mux, "R712", map[string]any{
				"review_id": "R712", "base_branch": "main",
				"patchsets": []map[string]any{ps},
			})
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			err := Run(context.Background(), cfg, Options{
				RepoName: "demo", Workdir: wd, Diff: true, ReviewID: "R712", Stdout: &out,
			})
			if err == nil || !strings.Contains(err.Error(), "the server sent") || !strings.Contains(err.Error(), "not a commit id") {
				t.Fatalf("err = %v; want a refusal naming the server", err)
			}
			if body, _ := os.ReadFile(victim); string(body) != "keep me\n" {
				t.Fatalf("victim file changed: %q", body)
			}
		})
	}
}

// The stack manifest that rides along with a review is checked too.
func TestRunShowRefusesInvalidServerManifest(t *testing.T) {
	wd, _, c1, c2 := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R712", map[string]any{
		"review_id": "R712", "base_branch": "main",
		"patchsets": []map[string]any{{"num": 1, "base_sha": c1, "tip_sha": c2}},
		"manifest": map[string]any{
			"branch": "feat", "branch_tip": "--output=x",
			"reviews": []map[string]any{{"review_id": "R712", "tip_sha": "--output=x"}},
		},
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Show: true, ReviewID: "R712", Stdout: new(bytes.Buffer),
	})
	if err == nil || !strings.Contains(err.Error(), "invalid stack manifest") {
		t.Fatalf("err = %v; want the manifest refused", err)
	}
}

// gs review show names each patchset's kind in the words gs push prints
// (extended, revised, rebased), never the server's wire names.
func TestRunShowNamesPatchsetKindsAsPushDoes(t *testing.T) {
	wd, _, c1, c2 := diffRepoFixture(t)
	mux := http.NewServeMux()
	serveAggregate(mux, "R713", map[string]any{
		"review_id": "R713", "title": "t", "status": "open",
		"branch_name": "feat", "base_branch": "main",
		"patchsets": []map[string]any{
			{"num": 1, "kind": "initial", "base_sha": "", "tip_sha": c1},
			{"num": 2, "kind": "fast_forward", "base_sha": "", "tip_sha": c2},
			{"num": 3, "kind": "force_push", "base_sha": "", "tip_sha": c2},
			{"num": 4, "kind": "rebase", "base_sha": "", "tip_sha": c2},
		},
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Show: true, ReviewID: "R713", Stdout: &out,
	}); err != nil {
		t.Fatalf("show failed: %v", err)
	}
	for _, want := range []string{"  1 initial ", "  2 extended ", "  3 revised ", "  4 rebased "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show output lacks %q:\n%s", want, out.String())
		}
	}
	for _, wire := range []string{"fast_forward", "force_push", " rebase "} {
		if strings.Contains(out.String(), wire) {
			t.Errorf("show output names the wire kind %q:\n%s", wire, out.String())
		}
	}
}
