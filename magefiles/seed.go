//go:build mage

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// hashObject writes content as a blob into the bare repo and returns its sha.
func hashObject(ctx context.Context, gitDir, content string) (string, error) {
	out, err := cmd.Output(ctx,
		cmd.WithCMD("git", "--git-dir="+gitDir, "hash-object", "-w", "--stdin"),
		cmd.WithStdin(strings.NewReader(content)))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// mktree builds a tree object from "mode type sha\tname" lines.
func mktree(ctx context.Context, gitDir, treeSpec string) (string, error) {
	out, err := cmd.Output(ctx,
		cmd.WithCMD("git", "--git-dir="+gitDir, "mktree"),
		cmd.WithStdin(strings.NewReader(treeSpec)))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func commitTree(ctx context.Context, gitDir, tree, msg string) (string, error) {
	out, err := cmd.Output(ctx,
		cmd.WithCMD("git", "--git-dir="+gitDir, "commit-tree", tree, "-m", msg),
		cmd.WithEnv(
			"GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@sandbox",
			"GIT_COMMITTER_NAME=dev", "GIT_COMMITTER_EMAIL=dev@sandbox"),
	)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// seedMain writes the default branch (main) into the bare repo: README.md,
// go.mod, main.go. Ports the "seeding default branch
// (main)" block of scripts/sandbox-up.sh. pushSeedMain pushes it to the
// server.
func seedMain(ctx context.Context, bare, repoName string) error {
	goMod := fmt.Sprintf("module %s\n\ngo 1.25\n", repoName)
	mainGo := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello, world\")\n}\n"
	readme := fmt.Sprintf("# %s\n\nA throwaway sandbox repo.\n", repoName)

	readmeBlob, _ := hashObject(ctx, bare, readme)
	goModBlob, _ := hashObject(ctx, bare, goMod)
	mainBlob, err := hashObject(ctx, bare, mainGo)
	if err != nil {
		return errors.Wrap(err, "hash main.go")
	}
	tree, err := mktree(ctx, bare, strings.Join([]string{
		fmt.Sprintf("100644 blob %s\tREADME.md", readmeBlob),
		fmt.Sprintf("100644 blob %s\tgo.mod", goModBlob),
		fmt.Sprintf("100644 blob %s\tmain.go", mainBlob),
	}, "\n")+"\n")
	if err != nil {
		return errors.Wrap(err, "mktree main")
	}
	commit, err := commitTree(ctx, bare, tree, "seed sandbox main")
	if err != nil {
		return errors.Wrap(err, "commit-tree main")
	}
	return cmd.Run(ctx, cmd.WithCMD("git", "--git-dir="+bare, "update-ref", "refs/heads/main", commit))
}

// pushSeedMain seeds main in a scratch bare repo inside the sandbox and
// pushes it to dev/<repoName> as dev: the first push of the base branch
// into a new repo goes straight in. The server keeps its repos in the
// storage core, not in a folder the seed could write into.
func pushSeedMain(ctx context.Context, p Profile, repoName string) error {
	scratch := filepath.Join(p.CheckoutDir, "seed-main.git")
	_ = os.RemoveAll(scratch)
	defer os.RemoveAll(scratch)
	if err := cmd.Run(ctx, cmd.WithCMD("git", "init", "-q", "--bare", "--initial-branch=main", scratch)); err != nil {
		return errors.Wrap(err, "init the seed's scratch repo")
	}
	if err := seedMain(ctx, scratch, repoName); err != nil {
		return err
	}
	url := fmt.Sprintf("%s/dev/%s.git", p.BaseURL(), repoName)
	if err := runAsUser(ctx, p, "dev", p.CheckoutDir, "git", "--git-dir="+scratch, "push", "-q", url, "refs/heads/main:refs/heads/main"); err != nil {
		return errors.Wrap(err, "push the seeded main")
	}
	return nil
}

// seedFakeGitHub creates the bare upstream that GH_APP_MODE=local serves.
// Ports the "seeding fake GitHub upstream" block.
func seedFakeGitHub(ctx context.Context, p Profile) error {
	upstream := filepath.Join(p.GitHubDir, "dev", "upstream.git")
	if err := cmd.Run(ctx, cmd.WithCMD("git", "init", "--bare", "--initial-branch=trunk", upstream)); err != nil {
		return errors.Wrap(err, "init fake upstream")
	}
	readmeBlob, err := hashObject(ctx, upstream, "# upstream\n\nFake GitHub upstream for sandbox import/mirror tests.\n")
	if err != nil {
		return err
	}
	tree, err := mktree(ctx, upstream, fmt.Sprintf("100644 blob %s\tREADME.md\n", readmeBlob))
	if err != nil {
		return err
	}
	commit, err := commitTree(ctx, upstream, tree, "seed fake github upstream")
	if err != nil {
		return err
	}
	if err := cmd.Run(ctx, cmd.WithCMD("git", "--git-dir="+upstream, "update-ref", "refs/heads/trunk", commit)); err != nil {
		return err
	}
	return cmd.Run(ctx, cmd.WithCMD("git", "--git-dir="+upstream, "symbolic-ref", "HEAD", "refs/heads/trunk"))
}

// runAsUser runs any command in dir with GS_PROFILE naming the sandbox
// user's auth profile, so both gs (profile resolution) and git (the
// credential-helper dispatcher answers by $GS_PROFILE) authenticate as that
// user. skillRefreshOff keeps the worktree's gs away from the developer's
// installed agent skill.
func runAsUser(ctx context.Context, p Profile, handle, dir, name string, args ...string) error {
	return cmd.Run(ctx,
		cmd.WithDir(dir),
		cmd.WithCMD(name, args...),
		cmd.WithEnv("GS_PROFILE="+sandboxProfileName(p, handle), "GITSTACK_ENV_FILE="+p.EnvFile, "GIT_TERMINAL_PROMPT=0", skillRefreshOff))
}

// gsAs runs a gs subcommand as a sandbox user.
func gsAs(ctx context.Context, p Profile, handle, dir string, args ...string) error {
	return runAsUser(ctx, p, handle, dir, filepath.Join(p.BinDir, "gs"), args...)
}

// seedStack clones the repo as `dev`, builds the 2-commit/2-review stack, pushes
// it, and adds one uncovered tip commit. Ports the "seeding a 2-commit stack with
// two reviews" block. Returns reviews[0] and reviews[-1] review IDs.
func seedStack(ctx context.Context, p Profile, repoName, branch string) (string, string, error) {
	checkout := filepath.Join(p.CheckoutDir, repoName)
	cloneURL := fmt.Sprintf("%s/dev/%s.git", p.BaseURL(), repoName)

	if err := gsAs(ctx, p, "dev", p.CheckoutDir, "clone", cloneURL); err != nil {
		return "", "", errors.Wrap(err, "gs clone")
	}
	for _, args := range [][]string{
		{"config", "user.email", "dev@sandbox"},
		{"config", "user.name", "dev"},
		{"checkout", "-q", "-b", branch},
	} {
		if err := runAsUser(ctx, p, "dev", checkout, "git", args...); err != nil {
			return "", "", errors.Wrapf(err, "git %s", strings.Join(args, " "))
		}
	}

	// Commit 1: wire a greeting package.
	mainGo := fmt.Sprintf("package main\n\nimport (\n\t\"fmt\"\n\n\t\"%s/pkg/greet\"\n)\n\nfunc main() {\n\tfmt.Println(greet.Message(\"gitstack sandbox\"))\n}\n", repoName)
	greetGo := "package greet\n\nfunc Message(name string) string {\n\treturn \"hello, \" + name\n}\n"
	if err := writeFiles(checkout, map[string]string{
		"README.md":          "# " + repoName + "\n\nFeature branch README (differs from main).\n",
		"main.go":            mainGo,
		"pkg/greet/greet.go": greetGo,
	}); err != nil {
		return "", "", err
	}
	if err := runAsUser(ctx, p, "dev", checkout, "git", "add", "README.md", "main.go", "pkg/greet/greet.go"); err != nil {
		return "", "", err
	}
	if err := gsAs(ctx, p, "dev", checkout, "commit", "-m", "wire greeting package"); err != nil {
		return "", "", err
	}

	// Commit 2: add the package test.
	greetTest := "package greet\n\nimport \"testing\"\n\nfunc TestMessage(t *testing.T) {\n\tif got, want := Message(\"world\"), \"hello, world\"; got != want {\n\t\tt.Errorf(\"Message = %q; want %q\", got, want)\n\t}\n}\n"
	if err := writeFiles(checkout, map[string]string{"pkg/greet/greet_test.go": greetTest}); err != nil {
		return "", "", err
	}
	if err := runAsUser(ctx, p, "dev", checkout, "git", "add", "pkg/greet/greet_test.go"); err != nil {
		return "", "", err
	}
	if err := gsAs(ctx, p, "dev", checkout, "commit", "-m", "add greet package test"); err != nil {
		return "", "", err
	}

	// Push the branch, carve two reviews, push the manifest.
	// NOTE: `gs review create` takes --title/-t, NOT -m (the committed
	// scripts/sandbox-up.sh still uses the stale `-m` and is broken against the
	// current CLI; this port uses the correct flag). `gs commit` still uses -m.
	for _, args := range [][]string{
		{"push"},
		{"review", "create", "HEAD~2..HEAD~1", "--title", "wire greeting package"},
		{"review", "create", "HEAD~1..HEAD", "--title", "greet package test"},
		{"push"},
	} {
		if err := gsAs(ctx, p, "dev", checkout, args...); err != nil {
			return "", "", errors.Wrapf(err, "gs %s", strings.Join(args, " "))
		}
	}

	bottomID, topID, err := readReviewIDs(filepath.Join(checkout, ".gitstack", "branch-reviews.json"))
	if err != nil {
		return "", "", err
	}

	// One uncovered branch-tip commit above the top review.
	if err := writeFiles(checkout, map[string]string{
		"docs/uncovered-tip.txt": "This commit is intentionally not covered by a review.\n",
	}); err != nil {
		return "", "", err
	}
	for _, args := range [][]string{
		{"add", "docs/uncovered-tip.txt"},
		{"commit", "-m", "uncovered sandbox tip"},
		{"push", "origin", branch},
	} {
		if err := runAsUser(ctx, p, "dev", checkout, "git", args...); err != nil {
			return "", "", errors.Wrapf(err, "git %s", strings.Join(args, " "))
		}
	}
	return bottomID, topID, nil
}

// writeFiles writes path→content under root, creating parent dirs.
func writeFiles(root string, files map[string]string) error {
	for rel, content := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return errors.Wrapf(err, "write %s", rel)
		}
	}
	return nil
}

// readReviewIDs returns reviews[0].review_id and reviews[-1].review_id.
func readReviewIDs(manifestPath string) (string, string, error) {
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", "", errors.Wrap(err, "read branch-reviews.json")
	}
	var m struct {
		Reviews []struct {
			ReviewID string `json:"review_id"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", "", errors.Wrap(err, "parse branch-reviews.json")
	}
	if len(m.Reviews) < 2 {
		return "", "", errors.Errorf("expected >=2 reviews, got %d", len(m.Reviews))
	}
	return m.Reviews[0].ReviewID, m.Reviews[len(m.Reviews)-1].ReviewID, nil
}

// smokeCheckRefs asserts the manifest ref and patchset-1 refs exist on
// the server, as dev sees them (GitStack hides no refs), matching the
// smoke block of sandbox-up.sh. Fails `mage sandbox up` loudly.
func smokeCheckRefs(ctx context.Context, p Profile, repoName, branch string, reviewIDs ...string) error {
	url := fmt.Sprintf("%s/dev/%s.git", p.BaseURL(), repoName)
	out, err := cmd.Output(ctx,
		cmd.WithDir(p.CheckoutDir),
		cmd.WithCMD("git", "ls-remote", url, "refs/gitstack/*"),
		cmd.WithEnv("GS_PROFILE="+sandboxProfileName(p, "dev"), "GITSTACK_ENV_FILE="+p.EnvFile, "GIT_TERMINAL_PROMPT=0", skillRefreshOff))
	if err != nil {
		return errors.Wrap(err, "git ls-remote the seeded repo")
	}
	refs := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			refs[ref] = true
		}
	}
	manifest := fmt.Sprintf("refs/gitstack/branches/%s/manifest", branch)
	if !refs[manifest] {
		return errors.Errorf("sandbox seed produced no manifest ref %s; gs review create likely did not update the local manifest", manifest)
	}
	for _, id := range reviewIDs {
		if !refs[fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/1", id)] {
			return errors.Errorf("sandbox seed allocated no patchset for review %s", id)
		}
	}
	return nil
}
