package syncop

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// rewrittenRepo is a clone from before a rewrite. Its main is first, secret,
// later; origin's is the same three with other content in the second, and
// one more on top.
type rewrittenRepo struct {
	wd  string
	old [2]string // secret, later
	now [2]string
	tip string // origin's main
}

func newRewrittenRepo(t *testing.T) *rewrittenRepo {
	t.Helper()
	return rewrittenRepoFrom(t, false)
}

// rewrittenRepoFrom is newRewrittenRepo, whose new history shares its first
// commit with the old one unless root.
func rewrittenRepoFrom(t *testing.T, root bool) *rewrittenRepo {
	t.Helper()
	wd, _ := initRepoWithBareOrigin(t)
	r := &rewrittenRepo{wd: wd}
	commit := func(file, body string) string {
		writeF(t, wd, file, body)
		gittest.Git(t, wd, "add", file)
		gittest.Git(t, wd, "commit", "-q", "-m", file)
		return gittest.Git(t, wd, "rev-parse", "HEAD")
	}
	first := gittest.Git(t, wd, "rev-parse", "HEAD")
	history := func(body string) [2]string {
		return [2]string{commit("partners.txt", "one\n"+body+"\nthree\n"), commit("later.txt", "later\n")}
	}
	r.old = history("secret")
	gittest.Git(t, wd, "push", "-q", "origin", "main")
	if root {
		gittest.Git(t, wd, "checkout", "-q", "--orphan", "rewritten", first)
		gittest.Git(t, wd, "commit", "-q", "--allow-empty", "-m", "another first commit")
	} else {
		gittest.Git(t, wd, "checkout", "-q", "-b", "rewritten", first)
	}
	r.now = history("gone")
	r.tip = commit("newest.txt", "newest\n")
	gittest.Git(t, wd, "push", "-q", "--force", "origin", "rewritten:main")
	// The push moved the tracking ref, which a sync has to do itself.
	gittest.Git(t, wd, "update-ref", "refs/remotes/origin/main", r.old[1])
	gittest.Git(t, wd, "checkout", "-q", "main")
	gittest.Git(t, wd, "branch", "-q", "-D", "rewritten")
	return r
}

func (r *rewrittenRepo) replaced(_ context.Context, shas []string) (map[string]string, error) {
	known := map[string]string{r.old[0]: r.now[0], r.old[1]: r.now[1]}
	maps.DeleteFunc(known, func(old, _ string) bool { return !strings.Contains(strings.Join(shas, " "), old) })
	return known, nil
}

func (r *rewrittenRepo) move(t *testing.T, branch string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := moveOver(context.Background(), r.wd, branch, &out, Opts{replaced: r.replaced})
	return out.String(), err
}

func (r *rewrittenRepo) commit(t *testing.T, file, body string) string {
	t.Helper()
	writeF(t, r.wd, file, body)
	gittest.Git(t, r.wd, "add", file)
	gittest.Git(t, r.wd, "commit", "-q", "-m", file)
	return gittest.Git(t, r.wd, "rev-parse", "HEAD")
}

// A rewrite that changed the first commit leaves a clone with no commit in
// common with the new history.
func TestMoveOverFromTheFirstCommit(t *testing.T) {
	r := rewrittenRepoFrom(t, true)
	gittest.Git(t, r.wd, "checkout", "-q", "-b", "feature")
	r.commit(t, "own.txt", "own\n")
	// An earlier fetch must not hide it.
	gittest.Git(t, r.wd, "fetch", "-q", "--force", "origin", "main:refs/remotes/origin/main")
	if out, err := r.move(t, "feature"); err != nil || !strings.Contains(out, "moved feature") {
		t.Fatalf("a branch: %q, %v", out, err)
	}
	if got := gittest.Git(t, r.wd, "log", "--format=%H", "feature~1", "-1"); got != r.now[1] {
		t.Errorf("the branch sits on %s, want %s", got, r.now[1])
	}
	if got := gittest.Git(t, r.wd, "rev-parse", "main"); got != r.now[1] {
		t.Errorf("main = %s, want %s: a cleanup could not go back to it", got, r.now[1])
	}

	gittest.Git(t, r.wd, "checkout", "-q", "-B", "main", r.old[1])
	if out, err := r.move(t, "main"); err != nil || !strings.Contains(out, "moved main") || gittest.Git(t, r.wd, "rev-parse", "HEAD") != r.tip {
		t.Fatalf("main: %q, %v", out, err)
	}
	gittest.Git(t, r.wd, "checkout", "-q", "-B", "main", r.old[1])
	own := r.commit(t, "mine.txt", "mine\n")
	if out, err := r.move(t, "main"); err != nil || out != whyMoved+"\n" || gittest.Git(t, r.wd, "rev-parse", "HEAD") != own {
		t.Fatalf("main with a commit of the user's own: %q, %v", out, err)
	}
}

func TestMoveOverMain(t *testing.T) {
	r := newRewrittenRepo(t)
	writeF(t, r.wd, "later.txt", "edited\n")
	if _, err := r.move(t, "main"); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("with uncommitted work: %v", err)
	}
	gittest.Git(t, r.wd, "restore", "later.txt")
	if out, err := r.move(t, "main"); err != nil || !strings.Contains(out, "an owner removed something") || !strings.Contains(out, "moved main to the new history") || !strings.Contains(out, "every branch here is moved") {
		t.Fatalf("move: %q, %v", out, err)
	}
	if got := gittest.Git(t, r.wd, "rev-parse", "HEAD"); got != r.tip {
		t.Errorf("main = %s, want %s", got, r.tip)
	}
	if out, err := r.move(t, "main"); err != nil || out != "" {
		t.Errorf("a second sync: %q, %v", out, err)
	}
}

// Commits of the user's own on main are left where they are, until their
// content has landed.
func TestMoveOverMainWithOwnCommits(t *testing.T) {
	r := newRewrittenRepo(t)
	own := r.commit(t, "own.txt", "own\n")
	if out, err := r.move(t, "main"); err != nil || out != whyMoved+"\n" || gittest.Git(t, r.wd, "rev-parse", "HEAD") != own {
		t.Fatalf("move: %q, %v", out, err)
	}
	gittest.Git(t, r.wd, "checkout", "-q", "-b", "land", r.tip)
	r.commit(t, "own.txt", "own\n")
	gittest.Git(t, r.wd, "push", "-q", "origin", "land:main")
	gittest.Git(t, r.wd, "checkout", "-q", "main")
	if out, err := r.move(t, "main"); err != nil || !strings.Contains(out, "moved main") {
		t.Fatalf("once landed: %q, %v", out, err)
	}
}

func TestMoveOverStack(t *testing.T) {
	r := newRewrittenRepo(t)
	gittest.Git(t, r.wd, "checkout", "-q", "-b", "feature")
	c1 := r.commit(t, "a.txt", "a\n")
	c2 := r.commit(t, "b.txt", "b\n")
	r.commit(t, "c.txt", "c\n")
	// R1 landed before the rewrite; its commit is one the rewrite replaced.
	if err := manifest.Save(r.wd, &manifest.Manifest{Branch: "feature", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r.old[1]}, {ReviewID: "R2", TipSHA: c1}, {ReviewID: "R3", TipSHA: c2}}}); err != nil {
		t.Fatal(err)
	}
	if out, err := r.move(t, "feature"); err != nil || !strings.Contains(out, "moved feature") {
		t.Fatalf("move: %q, %v", out, err)
	}
	if got := gittest.Git(t, r.wd, "log", "--format=%s", r.now[1]+"..HEAD"); got != "c.txt\nb.txt\na.txt" {
		t.Errorf("on the new history: %q", got)
	}
	m, err := manifest.Load(r.wd)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{r.now[1], gittest.Git(t, r.wd, "rev-parse", "HEAD~2"), gittest.Git(t, r.wd, "rev-parse", "HEAD~1")}
	for i, row := range m.Reviews {
		if row.TipSHA != want[i] {
			t.Errorf("%s = %s, want %s", row.ReviewID, row.TipSHA, want[i])
		}
	}
	if body, _ := os.ReadFile(filepath.Join(r.wd, "partners.txt")); strings.Contains(string(body), "secret") {
		t.Errorf("the removed text is still in the working tree: %s", body)
	}
}

// A branch with no reviews and nothing of its own above the replaced commit
// becomes the commit it is now.
func TestMoveOverPlainBranch(t *testing.T) {
	r := newRewrittenRepo(t)
	gittest.Git(t, r.wd, "checkout", "-q", "-b", "old", r.old[0])
	if _, err := r.move(t, "old"); err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, r.wd, "rev-parse", "HEAD"); got != r.now[0] {
		t.Errorf("old = %s, want %s", got, r.now[0])
	}
}

// The branches still to sync are named; ones from before the change, or
// moved already, are not.
func TestMoveOverNamesTheRest(t *testing.T) {
	r := newRewrittenRepo(t)
	gittest.Git(t, r.wd, "branch", "before", r.old[0]+"~1")
	gittest.Git(t, r.wd, "branch", "bare", r.old[0])
	for _, name := range []string{"one", "two"} {
		gittest.Git(t, r.wd, "checkout", "-q", "-b", name, r.old[1])
		r.commit(t, name+".txt", name+"\n")
	}
	for _, step := range []struct{ branch, want string }{
		{"one", "still on the old history: bare, two\n"}, {"two", "still on the old history: bare\n"}, {"bare", "every branch here is moved"},
	} {
		gittest.Git(t, r.wd, "checkout", "-q", step.branch)
		if out, err := r.move(t, step.branch); err != nil || !strings.Contains(out, step.want) {
			t.Errorf("%s: %q, %v; want %q", step.branch, out, err, step.want)
		}
	}
}

func TestMoveOverConflict(t *testing.T) {
	r := newRewrittenRepo(t)
	gittest.Git(t, r.wd, "checkout", "-q", "-b", "feature")
	tip := r.commit(t, "partners.txt", "one\nsecret, edited\nthree\n")
	if _, err := r.move(t, "feature"); err == nil || !strings.Contains(err.Error(), "gs sync --continue") || !strings.Contains(err.Error(), "without putting back") {
		t.Fatalf("move: %v", err)
	}
	if st, err := gsstate.Read(r.wd); err != nil || st == nil || st.Operation != gsstate.OpSyncRestack {
		t.Fatalf("state = %+v, %v", st, err)
	}
	if err := Abort(context.Background(), r.wd, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, r.wd, "rev-parse", "feature"); got != tip {
		t.Errorf("after the abort: %s, want %s", got, tip)
	}
}

// Nothing moves on a repo that was never rewritten, or when the server
// cannot say.
func TestMoveOverNothing(t *testing.T) {
	r := newRewrittenRepo(t)
	for _, ask := range []replacedFunc{
		nil,
		func(context.Context, []string) (map[string]string, error) { return nil, nil },
		func(context.Context, []string) (map[string]string, error) { return nil, errors.New("404") },
	} {
		var out bytes.Buffer
		if err := moveOver(context.Background(), r.wd, "main", &out, Opts{replaced: ask}); err != nil || out.Len() > 0 {
			t.Errorf("%q, %v", out.String(), err)
		}
	}
	if got := gittest.Git(t, r.wd, "rev-parse", "HEAD"); got != r.old[1] {
		t.Errorf("main moved to %s", got)
	}
}
