package landing

import (
	"context"
	"errors"
	"os/exec"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const testURLPrefix = "https://gitstack.example/acme/api/reviews/"

func TestWithReviewedOn(t *testing.T) {
	const url = "https://gitstack.example/acme/api/reviews/R7"
	const tr = "Reviewed-on: " + url
	cases := []struct {
		name, msg, want string
	}{
		{"subject only", "fix the thing", "fix the thing\n\n" + tr},
		{"subject that looks like a trailer", "billing: plan catalog", "billing: plan catalog\n\n" + tr},
		{"squash bullets", "Title\n\n* one\n* two\n", "Title\n\n* one\n* two\n\n" + tr},
		{"joins a trailer block", "Title\n\nbody\n\nSigned-off-by: A <a@x>\nCo-authored-by: B <b@x>\n",
			"Title\n\nbody\n\nSigned-off-by: A <a@x>\nCo-authored-by: B <b@x>\n" + tr},
		{"folded trailer continuation", "Title\n\nNote: one\n  two", "Title\n\nNote: one\n  two\n" + tr},
		{"prose last paragraph", "Title\n\nSee: the docs.\nAnd more prose here", "Title\n\nSee: the docs.\nAnd more prose here\n\n" + tr},
		{"already present", "Title\n\nSigned-off-by: A <a@x>\n" + tr + "\n", "Title\n\nSigned-off-by: A <a@x>\n" + tr},
		{"other review's trailer", "Title\n\nReviewed-on: https://elsewhere/R1", "Title\n\nReviewed-on: https://elsewhere/R1\n" + tr},
		{"empty message", "", tr},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := WithReviewedOn(c.msg, url); got != c.want {
				t.Errorf("WithReviewedOn(%q) =\n%q\nwant\n%q", c.msg, got, c.want)
			}
		})
	}
	if got := WithReviewedOn("Title\n", ""); got != "Title" {
		t.Errorf("empty url: got %q, want the message unchanged", got)
	}
}

// trailerRepo is a bare repo for land-build tests, written with plumbing.
type trailerRepo struct {
	t    *testing.T
	bare string
}

func newTrailerRepo(t *testing.T) *trailerRepo {
	t.Helper()
	bare := t.TempDir() + "/r.git"
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return &trailerRepo{t: t, bare: bare}
}

func (r *trailerRepo) git(stdin string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", r.bare}, args...)...)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@x", "GIT_AUTHOR_DATE=1700000000 +0200",
		"GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@x", "GIT_COMMITTER_DATE=1700000000 +0200",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes a commit whose tree holds exactly files, on parent ("" for
// a root).
func (r *trailerRepo) commit(parent, msg string, files map[string]string) string {
	r.t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var entries strings.Builder
	for _, n := range names {
		blob := r.git(files[n], "hash-object", "-w", "--stdin")
		entries.WriteString("100644 blob " + blob + "\t" + n + "\n")
	}
	tree := r.git(entries.String(), "mktree")
	args := []string{"commit-tree", tree, "-m", msg}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return r.git("", args...)
}

func (r *trailerRepo) message(sha string) string {
	return r.git("", "log", "-1", "--format=%B", sha)
}

// review is a landing review over the commits shas (oldest first) on base.
func (r *trailerRepo) review(id, mergeKind, base string, shas ...string) *store.Review {
	tip := shas[len(shas)-1]
	return &store.Review{
		ReviewID: id, Title: id + " title", BranchName: "feat", BaseBranch: "main",
		DefaultMergeKind: mergeKind, Status: store.StatusOpen,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial", BaseSHA: base, TipSHA: tip,
			TipTreeSHA: r.git("", "rev-parse", tip+"^{tree}"), CommitSHAs: shas,
		}},
	}
}

func (r *trailerRepo) land(plan *Plan) []LandedRec {
	r.t.Helper()
	plan.ReviewURLPrefix = testURLPrefix
	_, landed, err := BuildLandedHistoryWithOptions(context.Background(), r.bare, plan, "", "", gitcmd.CommitOptions{})
	if err != nil {
		r.t.Fatalf("BuildLandedHistoryWithOptions: %v", err)
	}
	return landed
}

func hasReviewedOn(msg, id string) bool {
	return strings.HasSuffix(msg, "\n\nReviewed-on: "+testURLPrefix+id) ||
		strings.HasSuffix(msg, "\nReviewed-on: "+testURLPrefix+id)
}

// TestLandSquashCarriesReviewedOn covers a squash land, and a review stored
// with the retired merge kind, which lands as a squash too.
func TestLandSquashCarriesReviewedOn(t *testing.T) {
	for _, kind := range []string{store.MergeKindSquash, store.MergeKindMerge} {
		t.Run(kind, func(t *testing.T) {
			r := newTrailerRepo(t)
			base := r.commit("", "seed", map[string]string{"a": "1\n"})
			c1 := r.commit(base, "one", map[string]string{"a": "2\n"})
			c2 := r.commit(c1, "two", map[string]string{"a": "3\n"})
			landed := r.land(&Plan{BaseSnapshot: base, Landing: []*store.Review{r.review("R4", kind, base, c1, c2)}})
			if landed[0].MergeKind != store.MergeKindSquash {
				t.Errorf("stored %s landed as %s; want squash", kind, landed[0].MergeKind)
			}
			if parents := strings.Fields(r.git("", "rev-list", "--parents", "-n", "1", landed[0].CommitSHA)); len(parents) != 2 || parents[1] != base {
				t.Errorf("landed commit parents = %v; want only %s", parents[1:], base)
			}
			msg := r.message(landed[0].CommitSHA)
			if !hasReviewedOn(msg, "R4") {
				t.Fatalf("%s land commit message lacks the trailer:\n%s", kind, msg)
			}
			if strings.Count(msg, "Reviewed-on:") != 1 {
				t.Errorf("trailer duplicated:\n%s", msg)
			}
		})
	}
}

func TestLandSquashJoinsExistingTrailerBlock(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "2\n"})
	plan := &Plan{BaseSnapshot: base, Landing: []*store.Review{r.review("R2", store.MergeKindSquash, base, c1)},
		ReviewURLPrefix: testURLPrefix}
	msg := "custom\n\nbody\n\nCo-authored-by: B <b@x>"
	_, landed, err := BuildLandedHistoryWithOptions(context.Background(), r.bare, plan, "", msg, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := msg + "\nReviewed-on: " + testURLPrefix + "R2"
	if got := r.message(landed[0].CommitSHA); got != want {
		t.Errorf("message =\n%q\nwant\n%q", got, want)
	}
}

func TestLandRebaseFastForwardKeepsCommits(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "2\n"})
	c2 := r.commit(c1, "two", map[string]string{"a": "3\n"})
	landed := r.land(&Plan{BaseSnapshot: base, Landing: []*store.Review{r.review("R3", store.MergeKindRebase, base, c1, c2)}})
	if landed[0].CommitSHA != c2 {
		t.Fatalf("fast-forward rebase land rewrote the review: landed %s, want its own tip %s", landed[0].CommitSHA, c2)
	}
	if msg := r.message(c2); strings.Contains(msg, "Reviewed-on") {
		t.Errorf("fast-forwarded commit gained a trailer:\n%s", msg)
	}
}

func TestLandRebaseRewriteCarriesReviewedOn(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n", "b": "1\n"})
	s1 := r.commit(base, "squashed below", map[string]string{"a": "2\n", "b": "1\n"})
	u1 := r.commit(s1, "upper one", map[string]string{"a": "2\n", "b": "2\n"})
	u2 := r.commit(u1, "upper two\n\nSigned-off-by: Ada <ada@x>", map[string]string{"a": "2\n", "b": "3\n"})
	// R1 squashes, so R2's rebase replays onto the new squash commit and
	// rewrites both of its commits.
	landed := r.land(&Plan{BaseSnapshot: base, Landing: []*store.Review{
		r.review("R1", store.MergeKindSquash, base, s1),
		r.review("R2", store.MergeKindRebase, s1, u1, u2),
	}})
	squash, tip := landed[0].CommitSHA, landed[1].CommitSHA
	if tip == u2 {
		t.Fatal("rebase above a squash kept its SHAs; the test needs a rewrite")
	}
	shas := strings.Fields(r.git("", "rev-list", "--reverse", squash+".."+tip))
	if len(shas) != 2 {
		t.Fatalf("landed %d commits for R2, want 2", len(shas))
	}
	if got := r.message(shas[0]); got != "upper one\n\nReviewed-on: "+testURLPrefix+"R2" {
		t.Errorf("first rewritten commit message = %q", got)
	}
	if got := r.message(shas[1]); got != "upper two\n\nSigned-off-by: Ada <ada@x>\nReviewed-on: "+testURLPrefix+"R2" {
		t.Errorf("second rewritten commit message = %q", got)
	}
	for i, sha := range shas {
		if got := r.git("", "log", "-1", "--format=%an <%ae> %at %ai", sha); got != "Ada <ada@x> 1700000000 2023-11-15 00:13:20 +0200" {
			t.Errorf("commit %d author = %q; want the original author and date", i, got)
		}
		orig := []string{u1, u2}[i]
		if r.git("", "rev-parse", sha+"^{tree}") != r.git("", "rev-parse", orig+"^{tree}") {
			t.Errorf("commit %d tree changed", i)
		}
	}
	if !hasReviewedOn(r.message(squash), "R1") {
		t.Errorf("squash commit lacks its own trailer:\n%s", r.message(squash))
	}
}

func TestLandSquashFromBehindCarriesReviewedOn(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n", "b": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "2\n", "b": "1\n"})
	moved := r.commit(base, "main moved", map[string]string{"a": "1\n", "b": "2\n"})
	landed := r.land(&Plan{BaseSnapshot: moved, BehindBase: true,
		Landing: []*store.Review{r.review("R5", store.MergeKindSquash, base, c1)}})
	if !hasReviewedOn(r.message(landed[0].CommitSHA), "R5") {
		t.Errorf("land-from-behind squash lacks the trailer:\n%s", r.message(landed[0].CommitSHA))
	}
}

// TestLandRebaseFromBehindReplaysAndCarriesReviewedOn lands a rebase review
// whose base moved: its commits are replayed on top of the moved base, each
// with one parent and the Reviewed-on trailer, keeping the base's change.
func TestLandRebaseFromBehindReplaysAndCarriesReviewedOn(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n", "b": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "2\n", "b": "1\n"})
	c2 := r.commit(c1, "two", map[string]string{"a": "3\n", "b": "1\n"})
	moved := r.commit(base, "main moved", map[string]string{"a": "1\n", "b": "2\n"})
	landed := r.land(&Plan{BaseSnapshot: moved, BehindBase: true,
		Landing: []*store.Review{r.review("R6", store.MergeKindRebase, base, c1, c2)}})
	tip := landed[0].CommitSHA
	lines := strings.Split(r.git("", "rev-list", "--parents", "--reverse", moved+".."+tip), "\n")
	if len(lines) != 2 {
		t.Fatalf("landed %d commits, want the review's 2", len(lines))
	}
	if f := strings.Fields(lines[0]); len(f) != 2 || f[1] != moved {
		t.Errorf("first replayed commit %v; want one parent, the moved base %s", f, moved)
	}
	for i, l := range lines {
		f := strings.Fields(l)
		if len(f) != 2 {
			t.Errorf("commit %d has %d parents; want 1", i, len(f)-1)
		}
		if !hasReviewedOn(r.message(f[0]), "R6") {
			t.Errorf("commit %d lacks the trailer:\n%s", i, r.message(f[0]))
		}
	}
	if got := r.git("", "show", tip+":b"); got != "2" {
		t.Errorf("b = %q at the landed tip; want the moved base's 2", got)
	}
	if got := r.git("", "show", tip+":a"); got != "3" {
		t.Errorf("a = %q at the landed tip; want the review's 3", got)
	}
}

// TestLandRebaseFromBehindConflictIsBehindBase refuses a rebase replay that
// conflicts with the moved base with the squash replay's refusal.
func TestLandRebaseFromBehindConflictIsBehindBase(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "review\n"})
	moved := r.commit(base, "main moved", map[string]string{"a": "main\n"})
	plan := &Plan{BaseSnapshot: moved, BehindBase: true, ReviewURLPrefix: testURLPrefix,
		Landing: []*store.Review{r.review("R7", store.MergeKindRebase, base, c1)}}
	_, _, err := BuildLandedHistoryWithOptions(context.Background(), r.bare, plan, "", "", gitcmd.CommitOptions{})
	var lc *LandConflictErr
	if !errors.As(err, &lc) || lc.Code != "behind_base" || lc.ReviewID != "R7" || len(lc.ConflictFiles) != 1 || lc.ConflictFiles[0] != "a" {
		t.Fatalf("err = %#v; want a behind_base conflict on R7 naming a", err)
	}
}

func TestLandWithoutPrefixAddsNoTrailer(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n"})
	c1 := r.commit(base, "one", map[string]string{"a": "2\n"})
	plan := &Plan{BaseSnapshot: base, Landing: []*store.Review{r.review("R1", store.MergeKindSquash, base, c1)}}
	_, landed, err := BuildLandedHistoryWithOptions(context.Background(), r.bare, plan, "", "", gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if msg := r.message(landed[0].CommitSHA); strings.Contains(msg, "Reviewed-on") {
		t.Errorf("land with no URL prefix added a trailer:\n%s", msg)
	}
}
