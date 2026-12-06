package manifest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

const sha1 = "1111111111111111111111111111111111111111"
const sha2 = "2222222222222222222222222222222222222222"
const sha3 = "3333333333333333333333333333333333333333"

func TestValidateOK(t *testing.T) {
	m := &Manifest{
		Branch:    "add-auth",
		BranchTip: sha3,
		Reviews: []ManifestRow{
			{ReviewID: "R1", TipSHA: sha1},
			{ReviewID: "R2", TipSHA: sha2},
			{ReviewID: "R3", TipSHA: sha3},
		},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejectsBadReviewID(t *testing.T) {
	m := &Manifest{
		Branch:    "b",
		BranchTip: sha1,
		Reviews:   []ManifestRow{{ReviewID: "Iaaa", TipSHA: sha1}},
	}
	if err := m.Validate(); err == nil {
		t.Errorf("accepted bad review_id")
	}
}

func TestValidateRejectsLastTipMismatch(t *testing.T) {
	m := &Manifest{
		Branch:    "b",
		BranchTip: sha2,
		Reviews:   []ManifestRow{{ReviewID: "R1", TipSHA: sha1}},
	}
	if err := m.Validate(); err == nil {
		t.Errorf("accepted last-tip mismatch")
	}
}

func TestValidateRejectsDuplicateReviewID(t *testing.T) {
	m := &Manifest{
		Branch:    "b",
		BranchTip: sha1,
		Reviews: []ManifestRow{
			{ReviewID: "R1", TipSHA: sha2},
			{ReviewID: "R1", TipSHA: sha1},
		},
	}
	if err := m.Validate(); err == nil {
		t.Errorf("accepted duplicate review_id")
	}
}

func TestValidateRejectsBadBranch(t *testing.T) {
	m := &Manifest{Branch: "bad branch", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := m.Validate(); err == nil {
		t.Errorf("accepted bad branch")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	wd := t.TempDir()
	m := &Manifest{
		Branch:    "add-auth",
		BranchTip: sha2,
		Reviews: []ManifestRow{
			{ReviewID: "R1", TipSHA: sha1},
			{ReviewID: "R2", TipSHA: sha2},
		},
	}
	if err := Save(wd, m); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(wd)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Branch != m.Branch || got.BranchTip != m.BranchTip || len(got.Reviews) != 2 {
		t.Errorf("round-trip: got %+v", got)
	}
	// .gitstack dir exists at 0700
	st, err := os.Stat(filepath.Join(wd, Dir))
	if err != nil || !st.IsDir() {
		t.Errorf("dir: %v %v", st, err)
	}
}

func TestStateAPIsUseWorktreeRootFromNestedDirectory(t *testing.T) {
	root := gitRepoDir(t)
	nested := filepath.Join(root, "marketing", "campaign")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Branch: "feature", BranchTip: sha1,
		Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}},
	}
	if err := Save(nested, m); err != nil {
		t.Fatal(err)
	}
	if err := SavePendingForce(nested, &PendingForce{Branches: []string{"feature"}}); err != nil {
		t.Fatal(err)
	}
	if err := SavePendingResolves(nested, &PendingResolves{Resolves: []string{"thread"}}); err != nil {
		t.Fatal(err)
	}
	if err := SavePushRejected(nested, &PushRejected{Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveLastBranch(nested, "feature"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(nested, Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested state directory was created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nested, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested .gitignore was created or changed: %v", err)
	}
	for _, name := range []string{File, PendingForceFile, PendingResolvesFile, PushRejectedFile, LastBranchFile} {
		if _, err := os.Stat(filepath.Join(root, Dir, name)); err != nil {
			t.Errorf("root state %s: %v", name, err)
		}
	}
	got, err := Load(nested)
	if err != nil || got.Branch != "feature" || got.Reviews[0].ReviewID != "R1" {
		t.Fatalf("Load(nested) = %#v, %v", got, err)
	}
}

func TestSaveDoesNotFallBackToNestedDirectoryWhenRootResolutionFails(t *testing.T) {
	root := gitRepoDir(t)
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "git"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin)

	m := &Manifest{Branch: "feature", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(nested, m); err == nil {
		t.Fatal("Save() error = nil, want root-resolution error")
	}
	if _, err := os.Stat(filepath.Join(nested, Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested state directory was created: %v", err)
	}
}

func TestNestedLinkedWorktreeStateStaysInThatWorktree(t *testing.T) {
	primary := gitRepoDir(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", primary}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("commit", "-q", "--allow-empty", "-m", "seed")
	linked := filepath.Join(t.TempDir(), "linked")
	run("worktree", "add", "-q", "-b", "feature", linked)
	nested := filepath.Join(linked, "src", "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	m := &Manifest{Branch: "feature", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(nested, m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(linked, Dir, File)); err != nil {
		t.Fatalf("linked-worktree manifest: %v", err)
	}
	if _, err := os.Stat(filepath.Join(primary, Dir, File)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest leaked into primary worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nested, Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest leaked into nested directory: %v", err)
	}
}

func TestLoadMissing(t *testing.T) {
	wd := t.TempDir()
	_, err := Load(wd)
	if err != ErrNotFound {
		t.Errorf("Load missing: err = %v, want ErrNotFound", err)
	}
}

func TestLoadForBranchMatchingBranchSucceeds(t *testing.T) {
	wd := t.TempDir()
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	got, err := LoadForBranch(wd, "feat")
	if err != nil {
		t.Fatalf("LoadForBranch: %v", err)
	}
	if got.Branch != "feat" {
		t.Errorf("branch = %q; want feat", got.Branch)
	}
}

func TestLoadForBranchMismatchReturnsTypedError(t *testing.T) {
	wd := t.TempDir()
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	_, err := LoadForBranch(wd, "other")
	if err == nil {
		t.Fatal("expected error; got nil")
	}
	var bme *BranchMismatchError
	if !errors.As(err, &bme) {
		t.Fatalf("err = %T %v; want *BranchMismatchError", err, err)
	}
	if bme.Manifest != "feat" || bme.Current != "other" {
		t.Errorf("bme = %+v; want Manifest=feat Current=other", bme)
	}
	if bme.Path == "" {
		t.Errorf("bme.Path is empty")
	}
}

func TestLoadForBranchEmptyBranchSkipsCheck(t *testing.T) {
	// Callers that can't determine the branch (e.g., bare invocation) pass
	// "" and should get the manifest as-is rather than a spurious mismatch.
	wd := t.TempDir()
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	got, err := LoadForBranch(wd, "")
	if err != nil {
		t.Fatalf("LoadForBranch with empty branch: %v", err)
	}
	if got.Branch != "feat" {
		t.Errorf("branch = %q; want feat", got.Branch)
	}
}

// gitRepoDir creates a bare-bones git repo in a tempdir (no commits needed —
// the exclude machinery only cares about .git's layout).
func gitRepoDir(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if out, err := exec.Command("git", "-C", wd, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return wd
}

func TestSaveWritesInfoExcludeNotGitignore(t *testing.T) {
	wd := gitRepoDir(t)
	m := &Manifest{Branch: "b", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	// No working-tree .gitignore — that's the whole point (issue #166).
	if _, err := os.Stat(filepath.Join(wd, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Save must not write a working-tree .gitignore (stat err=%v)", err)
	}
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	body, err := os.ReadFile(exclude)
	if err != nil || !strings.HasSuffix(string(body), "/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n") {
		t.Fatalf("info/exclude missing the .gitstack rules (err=%v):\n%s", err, body)
	}
	// Idempotent.
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	body2, _ := os.ReadFile(exclude)
	if string(body) != string(body2) {
		t.Errorf("exclude not idempotent:\nbefore: %s\nafter:  %s", body, body2)
	}
}

func TestSaveOutsideGitRepoSkipsExclude(t *testing.T) {
	wd := t.TempDir() // not a git repo
	m := &Manifest{Branch: "b", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatalf("Save in a non-repo dir must still succeed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wd, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf(".gitignore written in non-repo dir (stat err=%v)", err)
	}
}

func TestEnsureExcludedRespectsEquivalentEntry(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte(".worktrees/\nfoo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureExcluded(wd, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(exclude)
	if strings.Count(string(body), ".worktrees") != 1 {
		t.Errorf("dup exclude entry: %s", body)
	}
}

func TestEnsureExcludedAppendsAfterMissingTrailingNewline(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	// A human edit that left the file without a trailing newline: the entry
	// must still land on its own line, with the existing content untouched.
	if err := os.WriteFile(exclude, []byte("# human edit, no newline"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureExcluded(wd, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(exclude)
	want := "# human edit, no newline\n/.worktrees/\n"
	if string(body) != want {
		t.Errorf("exclude = %q; want %q", body, want)
	}
}

func TestEnsureExcludedDuplicateEntryTolerance(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	if err := EnsureExcluded(wd, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(exclude)
	// Second call no-ops: hasIgnoreEntry sees the line and returns early.
	if err := EnsureExcluded(wd, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(exclude)
	if string(first) != string(second) {
		t.Errorf("second EnsureExcluded was not a no-op:\nbefore: %q\nafter:  %q", first, second)
	}
	// A racing appender can leave a duplicated line. That is harmless: git
	// ignores the duplicate, and later EnsureExcluded calls still no-op
	// rather than piling on a third copy.
	if err := os.WriteFile(exclude, append(second, []byte("/.worktrees/\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureExcluded(wd, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(exclude)
	if got := strings.Count(string(body), "/.worktrees/\n"); got != 2 {
		t.Errorf("want the duplicated entry left as-is (2 copies), got %d:\n%s", got, body)
	}
}

func TestEnsureExcludedLinkedWorktreeWritesCommonExclude(t *testing.T) {
	wd := gitRepoDir(t)
	// A worktree needs a commit to branch from.
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("commit", "-q", "--allow-empty", "-m", "seed")
	wt := filepath.Join(t.TempDir(), "wt")
	run("worktree", "add", "-q", "-b", "side", wt)

	if err := EnsureExcluded(wt, "/.worktrees/"); err != nil {
		t.Fatal(err)
	}
	// The entry must land in the PRIMARY checkout's shared exclude file, so
	// one write covers every worktree.
	body, err := os.ReadFile(filepath.Join(wd, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(body), "/.worktrees/") {
		t.Fatalf("shared info/exclude missing /.worktrees/ (err=%v):\n%s", err, body)
	}
}

func TestEnsureStateExcludedMigratesLegacyDirLine(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	// What gs wrote before: the whole directory, which hid policy.toml.
	if err := os.WriteFile(exclude, []byte("# keep me\n/.gitstack/\n/.worktrees/\n.gitstack\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureStateExcluded(wd); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(exclude)
	want := "# keep me\n/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n/.worktrees/\n"
	if string(body) != want {
		t.Errorf("exclude = %q; want %q", body, want)
	}
	// Second call no-ops.
	if err := EnsureStateExcluded(wd); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(exclude); string(again) != want {
		t.Errorf("not idempotent: %q", again)
	}
}

func TestEnsureStateExcludedRepairsNegationOrder(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("!/.gitstack/*.toml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureStateExcluded(wd); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(exclude)
	if !strings.HasSuffix(string(body), "/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n") {
		t.Errorf("negation must follow the wildcard: %q", body)
	}
}

// TestStateExcludeKeepsConfigVisible checks the rules against git itself:
// bookkeeping is ignored, repo config is not.
func TestStateExcludeKeepsConfigVisible(t *testing.T) {
	wd := gitRepoDir(t)
	if err := EnsureStateExcluded(wd); err != nil {
		t.Fatal(err)
	}
	ignored := func(p string) bool {
		return exec.Command("git", "-C", wd, "check-ignore", "-q", "--no-index", p).Run() == nil
	}
	for _, p := range []string{".gitstack/branch-reviews.json", ".gitstack/last-branch", ".gitstack/push-rejected/1.json", ".gitstack/policy.star.bak", ".gitstack/sub/policy.star"} {
		if !ignored(p) {
			t.Errorf("%s should be ignored", p)
		}
	}
	for _, p := range []string{".gitstack/policy.toml", ".gitstack/checks.toml", ".gitstack/owners.toml", ".gitstack/policy.star", ".gitstack/issue_templates/bug.md"} {
		if ignored(p) {
			t.Errorf("%s must not be ignored", p)
		}
	}
}

// TestEnsureStateExcludedAddsTemplatesLine covers clones whose exclude has
// only the first two rules: gs appends the templates and policy.star lines
// once.
func TestEnsureStateExcludedAddsTemplatesLine(t *testing.T) {
	wd := gitRepoDir(t)
	exclude := filepath.Join(wd, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("/.gitstack/*\n!/.gitstack/*.toml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureStateExcluded(wd); err != nil {
			t.Fatal(err)
		}
	}
	if body, _ := os.ReadFile(exclude); string(body) != "/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n" {
		t.Errorf("exclude = %q", body)
	}
}

func TestIsConfigPath(t *testing.T) {
	for p, want := range map[string]bool{
		".gitstack/policy.toml":                true,
		".gitstack/owners.toml":                true,
		".gitstack/branch-reviews.json":        false,
		".gitstack/last-branch":                false,
		".gitstack/sub/policy.toml":            false,
		".gitstack/":                           false,
		"policy.toml":                          false,
		".gitstack/issue_templates":            true,
		".gitstack/issue_templates/":           true,
		".gitstack/issue_templates/bug.md":     true,
		".gitstack/issue_templates/bug.txt":    false,
		".gitstack/issue_templates/sub/bug.md": false,
		".gitstack/issue_templatesx/bug.md":    false,
		".gitstack/policy.star":                true,
		".gitstack/sub/policy.star":            false,
		".gitstack/policy.starx":               false,
		"policy.star":                          false,
	} {
		if got := IsConfigPath(p); got != want {
			t.Errorf("IsConfigPath(%q) = %v; want %v", p, got, want)
		}
	}
}

func TestIsBookkeepingLine(t *testing.T) {
	wd := t.TempDir()
	writeGitignore := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wd, ".gitignore"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// .gitstack paths are always bookkeeping.
	for _, line := range []string{"?? .gitstack/", "?? .gitstack/branch-reviews.json", " M .gitstack/last-branch"} {
		if !bookkeepingStatusLine(t, wd, line) {
			t.Errorf("isBookkeepingLine(%q) = false; want true", line)
		}
	}
	// Repo config is user work, staged and committed like any other file.
	for _, line := range []string{"?? .gitstack/policy.toml", " M .gitstack/owners.toml", "A  .gitstack/checks.toml"} {
		if bookkeepingStatusLine(t, wd, line) {
			t.Errorf("isBookkeepingLine(%q) = true; want false", line)
		}
	}
	// A collapsed untracked directory is user work once it holds config.
	if err := os.MkdirAll(filepath.Join(wd, ".gitstack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, ".gitstack", "policy.toml"), []byte("[prune]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if bookkeepingStatusLine(t, wd, "?? .gitstack/") {
		t.Error("collapsed .gitstack/ holding policy.toml must count as user work")
	}
	if err := os.Remove(filepath.Join(wd, ".gitstack", "policy.toml")); err != nil {
		t.Fatal(err)
	}
	// Ordinary user paths never are.
	for _, line := range []string{"?? foo.txt", " M main.go", "A  .gitstacky"} {
		if bookkeepingStatusLine(t, wd, line) {
			t.Errorf("isBookkeepingLine(%q) = true; want false", line)
		}
	}

	// A .gitignore is user work, whatever it holds and whether or not it is
	// tracked.
	writeGitignore("/.gitstack/\n")
	if bookkeepingStatusLine(t, wd, "?? .gitignore") {
		t.Error("untracked .gitignore ignoring only /.gitstack/ must count as user work")
	}
	if bookkeepingStatusLine(t, wd, " M .gitignore") {
		t.Error("modified tracked .gitignore must count as user work")
	}
	writeGitignore("node_modules\n/.gitstack/\n")
	if bookkeepingStatusLine(t, wd, "?? .gitignore") {
		t.Error("untracked .gitignore with user content must count as user work")
	}
}

func TestHasUserChanges(t *testing.T) {
	ctx := context.Background()
	wd := gitRepoDir(t)
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(wd, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dirty := func() bool {
		t.Helper()
		got, err := HasUserChanges(ctx, wd)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if dirty() {
		t.Error("empty repo: HasUserChanges = true; want false")
	}
	write(".gitstack/last-branch")
	if dirty() {
		t.Error("bookkeeping only: HasUserChanges = true; want false")
	}
	write(".gitstack/policy.toml")
	if !dirty() {
		t.Error("untracked repo config: HasUserChanges = false; want true")
	}
	if err := os.Remove(filepath.Join(wd, ".gitstack", "policy.toml")); err != nil {
		t.Fatal(err)
	}
	write("main.go")
	if !dirty() {
		t.Error("untracked user file: HasUserChanges = false; want true")
	}
}

func bookkeepingStatusLine(t *testing.T, wd, line string) bool {
	t.Helper()
	return isBookkeepingLine(wd, line)
}

func TestPendingForceRoundTrip(t *testing.T) {
	wd := t.TempDir()
	if p, err := LoadPendingForce(wd); err != nil || p != nil {
		t.Fatalf("absent: p=%v err=%v", p, err)
	}
	if err := AddPendingForce(wd, "add-auth"); err != nil {
		t.Fatal(err)
	}
	if err := AddPendingForce(wd, "add-auth"); err != nil { // idempotent
		t.Fatal(err)
	}
	p, err := LoadPendingForce(wd)
	if err != nil || p == nil {
		t.Fatalf("load: p=%v err=%v", p, err)
	}
	if len(p.Branches) != 1 || p.Branches[0] != "add-auth" {
		t.Errorf("branches = %v", p.Branches)
	}
	if err := ClearPendingForce(wd); err != nil {
		t.Fatal(err)
	}
	if p, err := LoadPendingForce(wd); err != nil || p != nil {
		t.Errorf("after clear: p=%v err=%v", p, err)
	}
}

func TestPendingResolvesRoundTrip(t *testing.T) {
	wd := t.TempDir()
	if err := AppendPendingResolves(wd, []string{"C1", "C2"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendPendingResolves(wd, []string{"C2", "C4"}); err != nil { // dedup
		t.Fatal(err)
	}
	p, err := LoadPendingResolves(wd)
	if err != nil || p == nil {
		t.Fatalf("load: p=%v err=%v", p, err)
	}
	want := map[string]bool{"C1": true, "C2": true, "C4": true}
	if len(p.Resolves) != 3 {
		t.Errorf("resolves len = %d, want 3 (%v)", len(p.Resolves), p.Resolves)
	}
	for _, v := range p.Resolves {
		if !want[v] {
			t.Errorf("unexpected resolve %q", v)
		}
	}
}

func TestPushRejectedRoundTrip(t *testing.T) {
	wd := t.TempDir()
	if pr, err := LoadPushRejected(wd); err != nil || pr != nil {
		t.Fatalf("absent: pr=%v err=%v", pr, err)
	}
	if err := SavePushRejected(wd, &PushRejected{Reason: "non-fast-forward", Stderr: "rejected"}); err != nil {
		t.Fatal(err)
	}
	pr, err := LoadPushRejected(wd)
	if err != nil || pr == nil {
		t.Fatalf("load: pr=%v err=%v", pr, err)
	}
	if pr.Reason != "non-fast-forward" || pr.Stderr != "rejected" {
		t.Errorf("round-trip mismatch: %+v", pr)
	}
	if err := ClearPushRejected(wd); err != nil {
		t.Fatal(err)
	}
	if pr, err := LoadPushRejected(wd); err != nil || pr != nil {
		t.Errorf("after clear: pr=%v err=%v", pr, err)
	}
}

func TestCurrentBranch(t *testing.T) {
	ctx := context.Background()
	wd := gitRepoDir(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("commit", "-q", "--allow-empty", "-m", "seed")

	if got, err := CurrentBranch(ctx, wd); err != nil || got != "main" {
		t.Fatalf("on main: CurrentBranch = %q, %v; want main", got, err)
	}
	run("checkout", "-q", "--detach")
	if got, err := CurrentBranch(ctx, wd); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("detached, nothing recorded: CurrentBranch = %q, %v; want ErrNoBranch", got, err)
	}
	if err := SaveLastBranch(wd, "add-auth"); err != nil {
		t.Fatal(err)
	}
	if got, err := CurrentBranch(ctx, wd); err != nil || got != "add-auth" {
		t.Fatalf("detached after a gs checkout: CurrentBranch = %q, %v; want add-auth", got, err)
	}
}

func TestLastBranchRoundTrip(t *testing.T) {
	wd := t.TempDir()
	if got, _ := LoadLastBranch(wd); got != "" {
		t.Errorf("absent: got %q", got)
	}
	if err := SaveLastBranch(wd, "add-auth"); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadLastBranch(wd); got != "add-auth" {
		t.Errorf("got %q", got)
	}
	if err := SaveLastBranch(wd, "bad name"); err == nil {
		t.Errorf("accepted bad branch name")
	}
	if err := ClearLastBranch(wd); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadLastBranch(wd); got != "" {
		t.Errorf("after clear: got %q", got)
	}
}

func TestMarshalBlobMatchesSave(t *testing.T) {
	wd := t.TempDir()
	m := &Manifest{Branch: "b", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(filepath.Join(wd, Dir, File))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(blob) {
		t.Errorf("blob differs from on-disk\nblob:    %s\non-disk: %s", blob, onDisk)
	}
}

func TestFixesRoundTripThroughSaveAndBlob(t *testing.T) {
	wd := t.TempDir()
	m := &Manifest{
		Branch:    "feat",
		BranchTip: sha1,
		Reviews:   []ManifestRow{{ReviewID: "R1", TipSHA: sha1}},
		Fixes:     Refs{"I1", "#7"},
	}
	if err := Save(wd, m); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(wd)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !slices.Equal(got.Fixes, Refs{"I1", "#7"}) {
		t.Errorf("Fixes = %v, want [I1 #7]", got.Fixes)
	}
	blob, err := MarshalBlob(m)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	if !strings.Contains(string(blob), `"I1"`) || !strings.Contains(string(blob), `"#7"`) {
		t.Errorf("blob = %s, want fixes as strings", blob)
	}
	back, err := UnmarshalBlob(blob)
	if err != nil {
		t.Fatalf("UnmarshalBlob: %v", err)
	}
	if !slices.Equal(back.Fixes, Refs{"I1", "#7"}) {
		t.Errorf("blob round-trip Fixes = %v, want [I1 #7]", back.Fixes)
	}
}

// A manifest an older gs wrote names issue numbers; each reads as GitHub's
// "#<n>", beside any reference.
func TestFixesReadOldNumbers(t *testing.T) {
	m, err := UnmarshalBlob([]byte(`{"branch":"feat","branch_tip":"` + sha1 + `","reviews":[{"review_id":"R1","tip_sha":"` + sha1 + `"}],"fixes":[121,"I3",7]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Fixes, Refs{"#121", "I3", "#7"}) {
		t.Errorf("Fixes = %v, want [#121 I3 #7]", m.Fixes)
	}
	if _, err := UnmarshalBlob([]byte(`{"branch":"feat","fixes":[true]}`)); err == nil {
		t.Error("a boolean read as a reference")
	}
}

func TestFixesOmittedWhenEmpty(t *testing.T) {
	m := &Manifest{Branch: "b", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	blob, err := MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "fixes") {
		t.Errorf("empty Fixes must be omitted from the blob:\n%s", blob)
	}
}

func TestValidateRejectsBadFixes(t *testing.T) {
	base := func() *Manifest {
		return &Manifest{Branch: "b", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	}
	for _, bad := range []Refs{{""}, {"I 1"}, {"#5", "#5"}, {strings.Repeat("x", 101)}} {
		m := base()
		m.Fixes = bad
		if err := m.Validate(); err == nil {
			t.Errorf("accepted fixes %q", bad)
		}
	}
	m := base()
	m.Fixes = Refs{"#121", "I3", "ENG-12"}
	if err := m.Validate(); err != nil {
		t.Errorf("rejected valid fixes: %v", err)
	}
}

func TestAddFixesMergesAndDedupes(t *testing.T) {
	m := &Manifest{Branch: "b", Fixes: Refs{"#121"}}
	m.AddFixes([]string{"121", " I2 ", "", "#122", "I2", "ENG-7"})
	if want := (Refs{"#121", "I2", "#122", "ENG-7"}); !slices.Equal(m.Fixes, want) {
		t.Fatalf("Fixes = %v, want %v", m.Fixes, want)
	}
}

func TestValidateRejectsDashLeadingBranch(t *testing.T) {
	for _, bad := range []string{"-x", "--output=x", "-"} {
		m := &Manifest{Branch: bad, BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
		if err := m.Validate(); err == nil {
			t.Errorf("accepted dash-leading branch %q", bad)
		}
	}
	// A dash anywhere else stays legal; only the option-shaped leading dash is refused.
	for _, ok := range []string{"feat-x", "feat/-x", "a-", "_x"} {
		m := &Manifest{Branch: ok, BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
		if err := m.Validate(); err != nil {
			t.Errorf("rejected branch %q: %v", ok, err)
		}
	}
}

// TestPushRejectedHistoryKeepsRecentTranscripts pins issue #268's fix for the
// lost evidence: every rejection is filed under .gitstack/push-rejected/ by
// its timestamp, the newest PushRejectedHistoryKeep are kept, and clearing
// the latch (what a successful push or sync does) leaves the history alone.
func TestPushRejectedHistoryKeepsRecentTranscripts(t *testing.T) {
	wd := t.TempDir()
	for i := 0; i < PushRejectedHistoryKeep+2; i++ {
		pr := &PushRejected{
			Reason: "rejected", Stderr: fmt.Sprintf("attempt %d", i),
			At: fmt.Sprintf("2026-09-23T01:08:%02dZ", 40+i),
		}
		if err := SavePushRejected(wd, pr); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	// Two rejections in the same second both survive.
	if err := SavePushRejected(wd, &PushRejected{Reason: "again", Stderr: "same second", At: "2026-09-23T01:08:46Z"}); err != nil {
		t.Fatal(err)
	}

	hist, err := listPushRejectedHistory(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != PushRejectedHistoryKeep {
		t.Fatalf("history has %d entries; want the newest %d", len(hist), PushRejectedHistoryKeep)
	}
	if hist[0].Stderr == "attempt 0" || hist[0].Stderr == "attempt 1" {
		t.Errorf("oldest kept entry is %q; the two oldest should have been pruned", hist[0].Stderr)
	}
	if last := hist[len(hist)-1]; last.Stderr != "same second" {
		t.Errorf("newest entry = %+v; want the same-second rejection kept as its own file", last)
	}
	// The latch holds the newest rejection; clearing it keeps the history.
	if pr, err := LoadPushRejected(wd); err != nil || pr == nil || pr.Stderr != "same second" {
		t.Fatalf("latch = %+v, %v; want the newest rejection", pr, err)
	}
	if err := ClearPushRejected(wd); err != nil {
		t.Fatal(err)
	}
	if pr, _ := LoadPushRejected(wd); pr != nil {
		t.Error("latch survived ClearPushRejected")
	}
	if hist, _ := listPushRejectedHistory(wd); len(hist) != PushRejectedHistoryKeep {
		t.Errorf("history has %d entries after clearing the latch; want it untouched", len(hist))
	}
	// A sidecar written before the At field existed still loads.
	if err := os.WriteFile(filepath.Join(wd, Dir, PushRejectedFile), []byte(`{"reason":"old","stderr":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pr, err := LoadPushRejected(wd); err != nil || pr == nil || pr.Reason != "old" {
		t.Errorf("pre-#268 sidecar = %+v, %v; want it to load", pr, err)
	}
}

func TestBaseRoundTripsAndIsOmittedWhenEmpty(t *testing.T) {
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	blob, err := MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), `"base"`) {
		t.Errorf("empty Base must be omitted from the blob:\n%s", blob)
	}
	m.Base = "release/1.x"
	blob, err = MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := UnmarshalBlob(blob)
	if err != nil {
		t.Fatalf("UnmarshalBlob: %v", err)
	}
	if back.Base != "release/1.x" {
		t.Errorf("blob round-trip Base = %q, want release/1.x", back.Base)
	}
}

func TestValidateRejectsBadBase(t *testing.T) {
	for _, bad := range []string{"-x", "a b", "feat"} {
		m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}, Base: bad}
		if err := m.Validate(); err == nil {
			t.Errorf("accepted base %q", bad)
		}
	}
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}, Base: "release/1.x"}
	if err := m.Validate(); err != nil {
		t.Errorf("rejected valid base: %v", err)
	}
}

// listPushRejectedHistory returns the kept transcripts, oldest first.
func listPushRejectedHistory(workdir string) ([]PushRejected, error) {
	root, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, Dir, PushRejectedHistoryDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if transcriptName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []PushRejected
	for _, name := range names {
		pr, err := loadJSON[PushRejected](workdir, filepath.Join(PushRejectedHistoryDir, name))
		if err != nil || pr == nil {
			continue
		}
		out = append(out, *pr)
	}
	return out, nil
}

// A manifest file whose tips or branch are not what gs writes is refused on
// load: gs hands those values to git as revisions and branch names.
func TestLoadRefusesInvalidManifest(t *testing.T) {
	for name, body := range map[string]string{
		"option-shaped tip":    `{"branch":"feat","branch_tip":"","reviews":[{"review_id":"R1","tip_sha":"--output=/tmp/x"}]}`,
		"option-shaped branch": `{"branch":"-feat","branch_tip":"","reviews":[]}`,
		"short tip":            `{"branch":"feat","branch_tip":"","reviews":[{"review_id":"R1","tip_sha":"abc123"}]}`,
		"bad branch_tip":       `{"branch":"feat","branch_tip":"HEAD","reviews":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			wd := t.TempDir()
			if err := os.MkdirAll(filepath.Join(wd, Dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(wd, Dir, File), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(wd); err == nil {
				t.Fatal("Load accepted an invalid manifest")
			}
			if _, err := UnmarshalValid([]byte(body)); err == nil {
				t.Fatal("UnmarshalValid accepted an invalid manifest")
			}
		})
	}
}

// An untracked .gitstack/last-branch whose value is not a branch name
// reads as no record instead of reaching git checkout. (A committed one is
// ignored before its value is read; see TestCommittedStateFilesAreNotState.)
func TestLoadLastBranchIgnoresInvalidName(t *testing.T) {
	wd := t.TempDir()
	if err := SaveLastBranch(wd, "feat"); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLastBranch(wd); err != nil || got != "feat" {
		t.Fatalf("LoadLastBranch = %q, %v; want feat", got, err)
	}
	for _, bad := range []string{"--orphan=x", "-b", "a b", "x:y"} {
		if err := os.WriteFile(filepath.Join(wd, Dir, LastBranchFile), []byte(bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := LoadLastBranch(wd); err != nil || got != "" {
			t.Errorf("LoadLastBranch with %q = %q, %v; want no record", bad, got, err)
		}
	}
}
