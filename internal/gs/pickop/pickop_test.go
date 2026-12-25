package pickop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func write(t *testing.T, wd, path, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, path), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, wd, path, body, msg string) string {
	t.Helper()
	write(t, wd, path, body)
	gittest.Git(t, wd, "add", path)
	gittest.Git(t, wd, "commit", "-q", "-m", msg)
	return gittest.Git(t, wd, "rev-parse", "HEAD")
}

// stack builds main(seed) and feature with R1 (r1.txt) and R2 (r2.txt) in
// the manifest, plus a branch "other" off main holding commits to pick,
// authored by someone else: o1 adds o1.txt, o2 adds o2.txt.
func stack(t *testing.T) (wd, r1, r2, o1, o2 string) {
	t.Helper()
	wd = t.TempDir()
	gittest.Git(t, wd, "init", "-q", "-b", "main")
	gittest.Git(t, wd, "config", "user.name", "me")
	gittest.Git(t, wd, "config", "user.email", "me@example.com")
	gittest.Git(t, wd, "config", "commit.gpgsign", "false")
	write(t, wd, "shared.txt", "base\n")
	gittest.Git(t, wd, "add", "shared.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "seed")
	gittest.Git(t, wd, "checkout", "-q", "-b", "other")
	gittest.Git(t, wd, "config", "user.name", "Other Author")
	gittest.Git(t, wd, "config", "user.email", "other@example.com")
	o1 = commit(t, wd, "o1.txt", "o1\n", "other: one\n\nbody of one")
	o2 = commit(t, wd, "o2.txt", "o2\n", "other: two")
	gittest.Git(t, wd, "config", "user.name", "me")
	gittest.Git(t, wd, "config", "user.email", "me@example.com")
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature", "main")
	r1 = commit(t, wd, "r1.txt", "r1\n", "r1")
	r2 = commit(t, wd, "r2.txt", "r2\n", "r2")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "feature", BranchTip: r2, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: r1}, {ReviewID: "R2", TipSHA: r2},
	}}); err != nil {
		t.Fatal(err)
	}
	return wd, r1, r2, o1, o2
}

func loadTips(t *testing.T, wd string) (m *manifest.Manifest) {
	t.Helper()
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPickAtTopExtendsTopReview(t *testing.T) {
	wd, r1, _, o1, o2 := stack(t)
	res, err := Start(context.Background(), Opts{Workdir: wd, Revs: []string{o1, o2}, RecordOrigin: true, Stdout: io.Discard})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(res.Picked) != 2 || res.Last == nil || res.Last.ReviewID != "R2" || !res.Last.WasAttached {
		t.Fatalf("result = %+v; want two picks extending R2", res)
	}
	tip := gittest.Git(t, wd, "rev-parse", "HEAD")
	if gittest.Git(t, wd, "symbolic-ref", "--short", "HEAD") != "feature" || tip != res.Picked[1].SHA {
		t.Fatalf("HEAD = %s; want feature at the second pick", tip)
	}
	m := loadTips(t, wd)
	if m.Reviews[0].TipSHA != r1 || m.Reviews[1].TipSHA != tip || m.BranchTip != tip {
		t.Fatalf("manifest = %+v; want R1 kept, R2 at %s", m, tip)
	}
	if got := gittest.Git(t, wd, "log", "-1", "--format=%an <%ae>", res.Picked[0].SHA); got != "Other Author <other@example.com>" {
		t.Fatalf("author = %q; want the picked commit's", got)
	}
	if got, want := gittest.Git(t, wd, "log", "-1", "--format=%B", res.Picked[0].SHA), "other: one\n\nbody of one\n\n(cherry picked from commit "+o1+")"; got != want {
		t.Fatalf("message = %q; want %q", got, want)
	}
	if got := gittest.Git(t, wd, "log", "-1", "--format=%ad", "--date=raw", res.Picked[0].SHA); got != gittest.Git(t, wd, "log", "-1", "--format=%ad", "--date=raw", o1) {
		t.Fatalf("author date = %s; want the picked commit's", got)
	}
	if _, err := gsstate.Read(wd); !os.IsNotExist(err) {
		t.Fatalf("gs-state left behind: %v", err)
	}
}

func TestPickMidStackInsertsAndRestacks(t *testing.T) {
	wd, r1, r2, o1, _ := stack(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", r1)
	if err := manifest.SaveLastBranch(wd, "feature"); err != nil {
		t.Fatal(err)
	}
	res, err := Start(context.Background(), Opts{Workdir: wd, Revs: []string{o1}, Stdout: io.Discard})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	picked := res.Picked[0].SHA
	if gittest.Git(t, wd, "rev-parse", "HEAD") != picked || gittest.Git(t, wd, "rev-parse", picked+"^") != r1 {
		t.Fatal("want HEAD detached at the pick, on top of R1")
	}
	m := loadTips(t, wd)
	branchTip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if m.Reviews[0].TipSHA != picked || m.Reviews[1].TipSHA != branchTip || branchTip == r2 {
		t.Fatalf("manifest = %+v; want R1 at the pick and R2 restacked to %s", m, branchTip)
	}
	if gittest.Git(t, wd, "rev-parse", branchTip+"^") != picked {
		t.Fatal("R2 not restacked onto the pick")
	}
}

func TestPickRefusals(t *testing.T) {
	wd, _, _, o1, _ := stack(t)
	ctx := context.Background()
	gittest.Git(t, wd, "checkout", "-q", "-b", "merged", "other")
	gittest.Git(t, wd, "merge", "-q", "--no-ff", "-m", "merge", "feature")
	merge := gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.Git(t, wd, "checkout", "-q", "feature")
	if _, err := Start(ctx, Opts{Workdir: wd, Revs: []string{merge}, Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "merge commit") {
		t.Fatalf("merge: %v; want a merge-commit refusal", err)
	}
	if _, err := Start(ctx, Opts{Workdir: wd, Revs: []string{"nope"}, Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "not a commit") {
		t.Fatalf("bad rev: %v", err)
	}
	write(t, wd, "r1.txt", "dirty\n")
	if _, err := Start(ctx, Opts{Workdir: wd, Revs: []string{o1}, Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("dirty: %v", err)
	}
	gittest.Git(t, wd, "checkout", "--", "r1.txt")
	// A pick whose change is already here is skipped, not an error.
	if _, err := Start(ctx, Opts{Workdir: wd, Revs: []string{o1}, Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	res, err := Start(ctx, Opts{Workdir: wd, Revs: []string{o1}, Stdout: io.Discard})
	if err != nil || len(res.Skipped) != 1 || len(res.Picked) != 0 {
		t.Fatalf("repeat pick = %+v, %v; want it skipped", res, err)
	}
}

func TestWithOrigin(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	line := "(cherry picked from commit " + sha + ")"
	for _, tc := range []struct{ msg, want string }{
		{"subject", "subject\n\n" + line},
		{"subject\n\nbody", "subject\n\nbody\n\n" + line},
		{"subject\n\nSigned-off-by: A <a@b>", "subject\n\nSigned-off-by: A <a@b>\n" + line},
	} {
		if got := withOrigin(tc.msg, sha); got != tc.want {
			t.Errorf("withOrigin(%q) = %q; want %q", tc.msg, got, tc.want)
		}
	}
}
