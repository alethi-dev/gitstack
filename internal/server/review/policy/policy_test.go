package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestReviewTouchesPathPrefixesDashLeadingBaseBranch pins the merge-base
// fallback to the refs/heads/ prefix: a base branch named like a git option
// must still resolve as a ref, and an option-shaped name that is not a
// branch must fail without git ever reading it as an option (issue #255).
func TestReviewTouchesPathPrefixesDashLeadingBaseBranch(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "a.git")
	if err := exec.Command("git", "--git-dir", bare, "init", "--bare").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	readme := "100644 blob " + git("placeholder\n", "hash-object", "-w", "--stdin") + "\tREADME.md\n"
	c1 := git("", "commit-tree", git(readme, "mktree"), "-m", "c1")
	inner := git("100644 blob "+git("[[grant]]\n", "hash-object", "-w", "--stdin")+"\towners.toml\n", "mktree")
	withOwners := readme + "040000 tree " + inner + "\t.gitstack\n"
	c2 := git("", "commit-tree", git(withOwners, "mktree"), "-p", c1, "-m", "c2")
	git("", "update-ref", "refs/heads/-x", c1)

	rev := &store.Review{
		ReviewID:   "R1",
		BaseBranch: "-x",
		Patchsets:  []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c2}},
	}
	ctx := context.Background()
	touched, err := ReviewTouchesPath(ctx, bare, rev, LegacyOwnersPath)
	if err != nil {
		t.Fatalf("ReviewTouchesPath with base branch -x: %v", err)
	}
	if !touched {
		t.Fatalf("ReviewTouchesPath with base branch -x = false; want true")
	}

	rev.BaseBranch = "--output=pwned"
	if _, err := ReviewTouchesPath(ctx, bare, rev, LegacyOwnersPath); err == nil {
		t.Fatalf("ReviewTouchesPath with base branch --output=pwned succeeded; want error")
	}
	if _, err := os.Stat(filepath.Join(bare, "pwned")); err == nil {
		t.Fatalf("base branch --output=pwned wrote %s; git read the name as an option", filepath.Join(bare, "pwned"))
	}
}

// ReviewTouchesPath matches the path git changed byte for byte: a name git
// would C-quote (non-ASCII) still counts, and a name with glob characters
// matches only itself, never a sibling the glob would match.
func TestReviewTouchesPathLiteralNames(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	start := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "trust/\u4fe1\u983c.td", "alice\n")
	trust := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "axb.txt", "sibling\n")
	sibling := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "a*b.txt", "glob\n")
	glob := revParse(t, bare, "refs/heads/main")
	ctx := context.Background()
	for _, tt := range []struct {
		name      string
		base, tip string
		path      string
		want      bool
	}{
		{"non-ASCII trust list", start, trust, "trust/\u4fe1\u983c.td", true},
		{"glob sibling changes", trust, sibling, "a*b.txt", false},
		{"glob-named file changes", sibling, glob, "a*b.txt", true},
	} {
		rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: tt.base, TipSHA: tt.tip}}}
		got, err := ReviewTouchesPath(ctx, bare, rev, tt.path)
		if err != nil || got != tt.want {
			t.Errorf("%s: ReviewTouchesPath(%q) = %v, %v; want %v", tt.name, tt.path, got, err, tt.want)
		}
	}
}

// ReviewChangedFiles lists the latest patchset's own slice, against the
// recorded base or, without one, the merge base with the base branch.
func TestReviewChangedFiles(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	base := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "docs/a b.md", "doc\n")
	mid := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "internal/x.go", "package x\n")
	tip := revParse(t, bare, "refs/heads/main")
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		ps   store.Patchset
		want []string
	}{
		{"own slice only", store.Patchset{Num: 2, BaseSHA: mid, TipSHA: tip}, []string{"internal/x.go"}},
		{"whole range", store.Patchset{Num: 1, BaseSHA: base, TipSHA: tip}, []string{"docs/a b.md", "internal/x.go"}},
		{"memoized", store.Patchset{Num: 1, BaseSHA: base, TipSHA: tip}, []string{"docs/a b.md", "internal/x.go"}},
		{"empty slice", store.Patchset{Num: 1, BaseSHA: tip, TipSHA: tip}, nil},
	} {
		rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{tt.ps}}
		got, err := ReviewChangedFiles(ctx, bare, rev)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: ReviewChangedFiles = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
	if got, err := ReviewChangedFiles(ctx, bare, &store.Review{ReviewID: "R1"}); got != nil || err != nil {
		t.Errorf("no patchsets = %q, %v", got, err)
	}
	bad := &store.Review{ReviewID: "R1", Patchsets: []store.Patchset{{Num: 1, BaseSHA: base, TipSHA: strings.Repeat("e", 40)}}}
	if _, err := ReviewChangedFiles(ctx, bare, bad); err == nil {
		t.Error("a missing tip listed files")
	}
}
