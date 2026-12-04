package diffmap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeGitOps struct {
	renames map[string]string
	files   map[string]bool
	diffs   map[string]string
}

func (f *fakeGitOps) NameStatus(_ context.Context, oldTree, newTree string) ([]byte, error) {
	if v, ok := f.renames[oldTree+":"+newTree]; ok {
		return []byte(v), nil
	}
	return nil, nil
}

func (f *fakeGitOps) LsTreeFile(_ context.Context, tree, path string) (bool, error) {
	return f.files[tree+":"+path], nil
}

func (f *fakeGitOps) DiffFile(_ context.Context, oldTree, newTree, oldPath, newPath string) ([]byte, error) {
	key := oldTree + ":" + newTree + ":" + oldPath + ":" + newPath
	if v, ok := f.diffs[key]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("no diff fixture")
}

func TestMapChangeAnchorIsAlwaysActive(t *testing.T) {
	a := Anchor{Kind: AnchorChange}
	got, err := Map(context.Background(), a, "t1", "t2", &fakeGitOps{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusActive {
		t.Errorf("got %+v; want active", got)
	}
}

func TestMapFileAnchorTracksRename(t *testing.T) {
	g := &fakeGitOps{
		renames: map[string]string{"t1:t3": "R100\x00auth.go\x00internal/auth.go\x00"},
		files:   map[string]bool{"t3:internal/auth.go": true},
	}
	a := Anchor{Kind: AnchorFile, Patchset: 1, File: "auth.go"}
	got, err := Map(context.Background(), a, "t1", "t3", g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusActive || got.File != "internal/auth.go" {
		t.Errorf("got %+v; want active internal/auth.go", got)
	}
}

func TestMapFileAnchorDeletedIsStale(t *testing.T) {
	g := &fakeGitOps{files: map[string]bool{}}
	a := Anchor{Kind: AnchorFile, Patchset: 1, File: "gone.go"}
	got, err := Map(context.Background(), a, "t1", "t2", g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusStale {
		t.Errorf("got %+v; want stale", got)
	}
}

func TestMapLineAnchorActiveAcrossInsert(t *testing.T) {
	g := &fakeGitOps{
		files: map[string]bool{"t2:auth.go": true},
		diffs: map[string]string{
			"t1:t2:auth.go:auth.go": "@@ -0,0 +1,3 @@\n+x\n+y\n+z\n",
		},
	}
	a := Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 5, EndLine: 5}
	got, err := Map(context.Background(), a, "t1", "t2", g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusActive || got.StartLine != 8 || got.File != "auth.go" {
		t.Errorf("got %+v; want active line 8 auth.go", got)
	}
}

func TestMapLineAnchorOutdatedAtRenameTarget(t *testing.T) {
	g := &fakeGitOps{
		renames: map[string]string{"t1:t3": "R100\x00auth.go\x00internal/auth.go\x00"},
		files:   map[string]bool{"t3:internal/auth.go": true},
		diffs: map[string]string{
			"t1:t3:auth.go:internal/auth.go": "@@ -0,0 +1,3 @@\n@@ -30,6 +33,6 @@\n",
		},
	}
	a := Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 32, EndLine: 32}
	got, err := Map(context.Background(), a, "t1", "t3", g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusOutdated || got.File != "internal/auth.go" {
		t.Errorf("got %+v; want outdated internal/auth.go", got)
	}
}

func TestMapLineAnchorMissingFileIsStale(t *testing.T) {
	g := &fakeGitOps{files: map[string]bool{}}
	a := Anchor{Kind: AnchorLine, Patchset: 1, File: "gone.go", StartLine: 1, EndLine: 1}
	got, err := Map(context.Background(), a, "t1", "t2", g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusStale {
		t.Errorf("got %+v; want stale", got)
	}
}

func TestMapAnchorLostHelper(t *testing.T) {
	got := AnchorLost()
	if got.Status != StatusAnchorLost {
		t.Errorf("got %+v; want anchor_lost", got)
	}
}

// execGitOpsTest is the production-style adaptor used in the fixture-driven
// integration test below.
type execGitOpsTest struct{ bare string }

func (e *execGitOpsTest) NameStatus(_ context.Context, oldT, newT string) ([]byte, error) {
	return exec.Command("git", "--git-dir", e.bare, "diff", "-M", "--name-status", "-z", oldT, newT).Output()
}
func (e *execGitOpsTest) LsTreeFile(_ context.Context, tree, path string) (bool, error) {
	out, err := exec.Command("git", "--git-dir", e.bare, "ls-tree", "-r", "--name-only", tree).Output()
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == path {
			return true, nil
		}
	}
	return false, nil
}
func (e *execGitOpsTest) DiffFile(_ context.Context, oldT, newT, oldPath, newPath string) ([]byte, error) {
	return exec.Command("git", "--git-dir", e.bare, "diff", "-M", "--unified=0",
		oldT, newT, "--", oldPath, newPath).Output()
}

func revParse(t *testing.T, bare, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", rev).Output()
	if err != nil {
		t.Fatalf("rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

// TestMapAgainstFixture runs the position-mapping algorithm against a synthetic
// 3-patchset bare repo. ps1 has auth.go with 60 lines; ps2 inserts a 3-line
// header (shifting later lines by +3) and modifies lines 30–35; ps3 renames
// auth.go to internal/auth.go. Each scenario below pins the expected mapping
// outcome.
func TestMapAgainstFixture(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "bare.git")
	ps1, ps2, ps3 := buildPositionMappingFixture(t, bare)
	t1 := revParse(t, bare, ps1+"^{tree}")
	t2 := revParse(t, bare, ps2+"^{tree}")
	t3 := revParse(t, bare, ps3+"^{tree}")

	g := &execGitOpsTest{bare: bare}
	cases := []struct {
		name string
		a    Anchor
		view string
		want DisplayPosition
	}{
		{"unchanged region ps1->ps2",
			Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 5, EndLine: 5},
			t2, DisplayPosition{Status: StatusActive, File: "auth.go", StartLine: 8, EndLine: 8}},
		{"unchanged region ps1->ps3",
			Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 5, EndLine: 5},
			t3, DisplayPosition{Status: StatusActive, File: "internal/auth.go", StartLine: 8, EndLine: 8}},
		{"modified region ps1->ps2",
			Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 32, EndLine: 32},
			t2, DisplayPosition{Status: StatusOutdated, File: "auth.go", StartLine: 33, EndLine: 38}},
		{"after modified region ps1->ps2",
			Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 50, EndLine: 50},
			t2, DisplayPosition{Status: StatusActive, File: "auth.go", StartLine: 53, EndLine: 53}},
		{"after modified region ps1->ps3",
			Anchor{Kind: AnchorLine, Patchset: 1, File: "auth.go", StartLine: 60, EndLine: 60},
			t3, DisplayPosition{Status: StatusActive, File: "internal/auth.go", StartLine: 63, EndLine: 63}},
		{"file anchor ps1->ps3 follows rename",
			Anchor{Kind: AnchorFile, Patchset: 1, File: "auth.go"},
			t3, DisplayPosition{Status: StatusActive, File: "internal/auth.go"}},
		{"change anchor ps1->ps3 always active",
			Anchor{Kind: AnchorChange},
			t3, DisplayPosition{Status: StatusActive}},
		{"range anchor inside modified region ps1->ps2",
			Anchor{Kind: AnchorRange, Patchset: 1, File: "auth.go", StartLine: 30, EndLine: 34},
			t2, DisplayPosition{Status: StatusOutdated, File: "auth.go", StartLine: 33, EndLine: 38}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Map(context.Background(), tc.a, t1, tc.view, g)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

// buildPositionMappingFixture inlines the M6-era fixture script from the old
// review operation package as a Go helper. It builds a
// bare repo at barePath plus a temp clone, lays down three patchsets exercising
// rename + modification edges, and pushes refs/changes/<change-id>/<num> for
// each.
func buildPositionMappingFixture(t *testing.T, barePath string) (ps1, ps2, ps3 string) {
	t.Helper()
	const changeID = "I0123456789abcdef0123456789abcdef01234567"

	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	revParseAt := func(dir string) string {
		cmd := exec.Command("git", "rev-parse", "HEAD")
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}

	run("", "init", "--bare", "--initial-branch=main", barePath)
	work := t.TempDir()
	run("", "clone", barePath, work)
	run(work, "config", "user.email", "fixture@gitstack")
	run(work, "config", "user.name", "fixture")
	run(work, "commit", "--allow-empty", "-m", "seed")
	run(work, "push", "origin", "main")

	// ps1: 60-line auth.go.
	var ps1Body strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&ps1Body, "line %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(work, "auth.go"), []byte(ps1Body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", "auth.go")
	run(work, "commit", "-m", "ps1\n\nChange-Id: "+changeID)
	ps1 = revParseAt(work)

	// ps2: insert a 3-line header; modify lines 30–35.
	var ps2Body strings.Builder
	ps2Body.WriteString("// header A\n// header B\n// header C\n")
	for i := 1; i <= 60; i++ {
		if i >= 30 && i <= 35 {
			fmt.Fprintf(&ps2Body, "modified line %d\n", i)
		} else {
			fmt.Fprintf(&ps2Body, "line %d\n", i)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "auth.go"), []byte(ps2Body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "commit", "-am", "ps2\n\nChange-Id: "+changeID)
	ps2 = revParseAt(work)

	// ps3: rename auth.go → internal/auth.go.
	if err := os.MkdirAll(filepath.Join(work, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(work, "mv", "auth.go", "internal/auth.go")
	run(work, "commit", "-m", "ps3\n\nChange-Id: "+changeID)
	ps3 = revParseAt(work)

	run(work, "push", "origin", ps1+":refs/changes/"+changeID+"/1")
	run(work, "push", "origin", ps2+":refs/changes/"+changeID+"/2")
	run(work, "push", "origin", ps3+":refs/changes/"+changeID+"/3")
	return ps1, ps2, ps3
}
