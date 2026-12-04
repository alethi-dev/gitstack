package repo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

func TestValidName(t *testing.T) {
	cases := []struct {
		in    string
		valid bool
	}{
		{"demo", true},
		{"my-repo", true},
		{"a_b_c", true},
		{"a", true},
		{"-leading", false},
		{"with space", false},
		{"with/slash", false},
		{"..", false},
		{"", false},
	}
	for _, c := range cases {
		if got := ValidName(c.in); got != c.valid {
			t.Errorf("ValidName(%q) = %v, want %v", c.in, got, c.valid)
		}
	}
}

const testID = "01J9ZX4Q7M2B8C6D5E3F1G0HKQ"

func TestDirPlacesByID(t *testing.T) {
	root := t.TempDir()
	p, err := Dir(root, testID)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "@id", "KQ", testID+".git")
	if p != want {
		t.Errorf("Dir = %q; want %q", p, want)
	}
	if id, ok := IDFromDirName(filepath.Base(p)); !ok || id != testID {
		t.Errorf("IDFromDirName(%q) = %q, %v", filepath.Base(p), id, ok)
	}
}

func TestDirRejectsNonULID(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"", "acme/site", "../../etc", "01j9zx4q7m2b8c6d5e3f1g0hkq", testID + "0"} {
		if _, err := Dir(root, id); err == nil {
			t.Errorf("Dir(%q) = no error", id)
		}
	}
}

func TestCreateMakesEmptyRepoAtID(t *testing.T) {
	root := t.TempDir()
	if err := Create(root, testID); err != nil {
		t.Fatalf("Create: %v", err)
	}
	p, _ := Dir(root, testID)
	if _, err := os.Stat(filepath.Join(p, "HEAD")); err != nil {
		t.Fatalf("HEAD not found: %v", err)
	}
	out, err := exec.Command("git", "--git-dir", p, "rev-parse", "--verify", "refs/heads/main").CombinedOutput()
	if err == nil {
		t.Fatalf("main exists in empty repo: %s", out)
	}
}

func TestCreateWithOptionsSeedCreatesInitialMain(t *testing.T) {
	root := t.TempDir()
	if err := CreateWithOptions(root, testID, CreateOptions{Seed: true}); err != nil {
		t.Fatalf("CreateWithOptions: %v", err)
	}
	p, _ := Dir(root, testID)
	if _, err := os.Stat(filepath.Join(p, "HEAD")); err != nil {
		t.Fatalf("HEAD not found: %v", err)
	}
	out, err := exec.Command("git", "--git-dir", p, "rev-parse", "refs/heads/main").CombinedOutput()
	if err != nil {
		t.Fatalf("rev-parse: %v\n%s", err, out)
	}
	if len(strings.TrimSpace(string(out))) != 40 {
		t.Errorf("unexpected sha: %q", out)
	}
}

func TestCreateWithOptionsAttemptsSigning(t *testing.T) {
	root := t.TempDir()
	err := CreateWithOptions(root, testID, CreateOptions{
		Seed: true,
		Commit: gitcmd.CommitOptions{
			Signing: gitcmd.Signing{
				Enabled: true,
				Format:  "openpgp",
				Program: "false",
			},
		},
	})
	if err == nil {
		t.Fatal("CreateWithOptions succeeded; want signing failure from gpg.program=false")
	}
	if !strings.Contains(err.Error(), "gpg failed to sign") {
		t.Fatalf("CreateWithOptions error = %v; want gpg signing failure", err)
	}
}

// TestCreateRefusesExistingDir pins the leftover-dir guard: `git init --bare`
// on an existing repository is non-destructive, so without the refusal a
// create over a leftover directory would silently adopt the old
// repository's entire history (#133).
func TestCreateRefusesExistingDir(t *testing.T) {
	root := t.TempDir()
	if err := Create(root, testID); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	err := Create(root, testID)
	if !errors.Is(err, ErrDirExists) {
		t.Fatalf("second Create = %v; want ErrDirExists", err)
	}
	// The refusal must not have touched the existing repo.
	p, _ := Dir(root, testID)
	if _, statErr := os.Stat(filepath.Join(p, "HEAD")); statErr != nil {
		t.Errorf("existing bare repo damaged by the refusal: %v", statErr)
	}
}

// TestPruneForeignRefsKeepsOnlyHeadsAndTags seeds a bare repo the way a
// --mirror clone of a hostile source would look (a review meta ref, a PR
// head, a remote-tracking symref) and asserts that only refs/heads/* and
// refs/tags/* survive, that the symref's target branch is untouched, and
// that HEAD still resolves.
func TestPruneForeignRefsKeepsOnlyHeadsAndTags(t *testing.T) {
	root := t.TempDir()
	if err := CreateWithOptions(root, testID, CreateOptions{Seed: true}); err != nil {
		t.Fatal(err)
	}
	bare, _ := Dir(root, testID)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	main := git("rev-parse", "refs/heads/main")
	// A review record blob, as an attacker would push it to the source.
	metaCmd := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	metaCmd.Stdin = strings.NewReader(`{"review_id":"R1","patchsets":[{"base_sha":"--exec=true"}]}`)
	metaOut, err := metaCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hash-object: %v\n%s", err, metaOut)
	}
	meta := strings.TrimSpace(string(metaOut))
	git("update-ref", "refs/gitstack/reviews/R1/meta", meta)
	git("update-ref", "refs/gitstack/reviews/R1/patchsets/1", main)
	git("update-ref", "refs/reviews/R1/users/01HPABCDEFGHJKMNPQRSTVWXYZ", main)
	git("update-ref", "refs/pull/1/head", main)
	git("update-ref", "refs/for/main", main)
	git("update-ref", "refs/heads/feature", main)
	git("update-ref", "refs/tags/v1", main)
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/heads/main")
	git("update-ref", "refs/remotes/origin/main", main)

	pruned, err := PruneForeignRefs(context.Background(), bare)
	if err != nil {
		t.Fatalf("PruneForeignRefs: %v", err)
	}
	sort.Strings(pruned)
	wantPruned := []string{
		"refs/for/main",
		"refs/gitstack/reviews/R1/meta",
		"refs/gitstack/reviews/R1/patchsets/1",
		"refs/pull/1/head",
		"refs/remotes/origin/HEAD",
		"refs/remotes/origin/main",
		"refs/reviews/R1/users/01HPABCDEFGHJKMNPQRSTVWXYZ",
	}
	if strings.Join(pruned, ",") != strings.Join(wantPruned, ",") {
		t.Errorf("pruned = %v; want %v", pruned, wantPruned)
	}
	got := strings.Split(git("for-each-ref", "--format=%(refname)"), "\n")
	want := []string{"refs/heads/feature", "refs/heads/main", "refs/tags/v1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("refs after prune = %v; want %v", got, want)
	}
	if git("rev-parse", "refs/heads/main") != main {
		t.Errorf("refs/heads/main moved; deleting the symref must not follow it to its target")
	}
	if git("symbolic-ref", "HEAD") != "refs/heads/main" {
		t.Errorf("HEAD no longer points at refs/heads/main")
	}
	// A second run is a no-op.
	again, err := PruneForeignRefs(context.Background(), bare)
	if err != nil || len(again) != 0 {
		t.Errorf("second prune = %v, %v; want nothing to do", again, err)
	}
}
