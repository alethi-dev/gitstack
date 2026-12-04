package branches

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func plainRun(t *testing.T, wd string) string {
	t.Helper()
	return plainRunOpts(t, Options{Workdir: wd})
}

func plainRunOpts(t *testing.T, opts Options) string {
	t.Helper()
	var out bytes.Buffer
	r := render.New(&out, render.Options{Plain: true})
	if err := Run(context.Background(), r, opts); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestRenderBranches_Plain(t *testing.T) {
	var buf bytes.Buffer
	r := render.New(&buf, render.Options{Plain: true})
	rows := []Branch{
		{Name: "main", Current: true, SHA: "26c06e0", ReviewCount: 0, Track: "synced"},
		{Name: "comment-ui-fixes", SHA: "1aa2bbc", ReviewCount: 2, Subject: "review ui: fix composer clipping"},
	}
	if err := RenderBranches(r, rows, "no local branches"); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"* main              synced     26c06e0\n" +
		"  comment-ui-fixes  2 reviews  1aa2bbc  review ui: fix composer clipping\n"
	if buf.String() != want {
		t.Fatalf("got:\n%q\nwant:\n%q", buf.String(), want)
	}
}

func TestRenderBranches_JSON(t *testing.T) {
	var buf bytes.Buffer
	r := render.New(&buf, render.Options{JSON: true})
	rows := []Branch{{Name: "main", Current: true, SHA: "26c06e0", Track: "synced"}}
	if err := RenderBranches(r, rows, "no local branches"); err != nil {
		t.Fatal(err)
	}
	var got []Branch
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("json output not decodable: %v\n%s", err, buf.String())
	}
	if len(got) != 1 || got[0].Name != "main" {
		t.Fatalf("unexpected json: %s", buf.String())
	}
}

func TestRunListsBranchesWithCurrentMarkerAndReviews(t *testing.T) {
	wd, mainSHA := setupRepo(t)
	runGit(t, wd, "update-ref", "refs/remotes/origin/main", mainSHA)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	featureSHA := commitFile(t, wd, "feature.txt", "feature\n", "feature")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: featureSHA,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: featureSHA}},
	}); err != nil {
		t.Fatal(err)
	}

	got := plainRun(t, wd)
	for _, want := range []string{
		"* feature",
		"1 review",
		"  main",
		"synced",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRunReadsReviewCountFromBranchManifestRef(t *testing.T) {
	wd, mainSHA := setupRepo(t)
	runGit(t, wd, "checkout", "-q", "-b", "reviewed")
	reviewedSHA := commitFile(t, wd, "reviewed.txt", "reviewed\n", "reviewed")
	writeManifestRef(t, wd, &manifest.Manifest{
		Branch:    "reviewed",
		BranchTip: reviewedSHA,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: mainSHA},
			{ReviewID: "R2", TipSHA: reviewedSHA},
		},
	})
	runGit(t, wd, "checkout", "-q", "main")

	got := plainRun(t, wd)
	if !strings.Contains(got, "reviewed") || !strings.Contains(got, "2 reviews") {
		t.Fatalf("expected reviewed branch with 2 reviews:\n%s", got)
	}
}

// setupRemoteRefs gives wd a remote-tracking main, a remote-only feature
// branch with a fetched two-review manifest, and a symbolic origin/HEAD.
func setupRemoteRefs(t *testing.T) string {
	t.Helper()
	wd, mainSHA := setupRepo(t)
	runGit(t, wd, "checkout", "-q", "-b", "stacked")
	stackedSHA := commitFile(t, wd, "stacked.txt", "stacked\n", "stacked work")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "branch", "-q", "-D", "stacked")
	runGit(t, wd, "update-ref", "refs/remotes/origin/main", mainSHA)
	runGit(t, wd, "update-ref", "refs/remotes/origin/stacked", stackedSHA)
	runGit(t, wd, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	writeManifestRef(t, wd, &manifest.Manifest{
		Branch:    "stacked",
		BranchTip: stackedSHA,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: mainSHA},
			{ReviewID: "R2", TipSHA: stackedSHA},
		},
	})
	return wd
}

func TestRunRemotesListsRemoteTrackingBranches(t *testing.T) {
	wd := setupRemoteRefs(t)

	got := plainRunOpts(t, Options{Workdir: wd, Remotes: true})
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want origin/main and origin/stacked only (no origin/HEAD, no locals):\n%s", got)
	}
	if !strings.HasPrefix(lines[0], "  origin/main ") || !strings.Contains(lines[0], "remote") {
		t.Fatalf("line 0 = %q, want origin/main in remote state", lines[0])
	}
	if !strings.HasPrefix(lines[1], "  origin/stacked ") || !strings.Contains(lines[1], "2 reviews") ||
		!strings.Contains(lines[1], "stacked work") {
		t.Fatalf("line 1 = %q, want origin/stacked with 2 reviews from its manifest ref", lines[1])
	}
}

func TestRunAllListsLocalThenRemote(t *testing.T) {
	wd := setupRemoteRefs(t)

	got := plainRunOpts(t, Options{Workdir: wd, All: true})
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want main, origin/main, origin/stacked:\n%s", got)
	}
	for i, prefix := range []string{"* main ", "  origin/main ", "  origin/stacked "} {
		if !strings.HasPrefix(lines[i], prefix) {
			t.Fatalf("line %d = %q, want prefix %q\n%s", i, lines[i], prefix, got)
		}
	}
	if !strings.Contains(lines[0], "synced") {
		t.Fatalf("local main should keep its sync state against origin/main: %q", lines[0])
	}
}

func TestRunRemotesEmpty(t *testing.T) {
	wd, _ := setupRepo(t)
	if got := plainRunOpts(t, Options{Workdir: wd, Remotes: true}); got != "no remote branches\n" {
		t.Fatalf("got %q", got)
	}
}

func TestRemoteRowsInJSON(t *testing.T) {
	wd := setupRemoteRefs(t)
	rows, err := Collect(context.Background(), Options{Workdir: wd, Remotes: true})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := RenderBranches(render.New(&buf, render.Options{JSON: true}), rows, ""); err != nil {
		t.Fatal(err)
	}
	var got []Branch
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Remote || got[1].Name != "origin/stacked" || got[1].ReviewCount != 2 {
		t.Fatalf("unexpected json rows: %s", buf.String())
	}
}

func setupRepo(t *testing.T) (workdir, head string) {
	t.Helper()
	wd := t.TempDir()
	runGit(t, wd, "init", "-q", "-b", "main")
	runGit(t, wd, "config", "user.name", "t")
	runGit(t, wd, "config", "user.email", "t@example.com")
	head = commitFile(t, wd, "README.md", "hello\n", "seed")
	return wd, head
}

func commitFile(t *testing.T, wd, path, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, path), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wd, "add", path)
	runGit(t, wd, "commit", "-q", "-m", msg)
	return gitOutTest(t, wd, "rev-parse", "HEAD")
}

func writeManifestRef(t *testing.T, wd string, m *manifest.Manifest) {
	t.Helper()
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	blob := strings.TrimSpace(string(out))
	runGit(t, wd, "update-ref", "refs/gitstack/branches/"+m.Branch+"/manifest", blob)
}

func runGit(t *testing.T, wd string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitOutTest(t *testing.T, wd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
