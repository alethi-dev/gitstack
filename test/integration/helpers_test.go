//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

var repoCounter atomic.Int64

// newRepoAndClone creates a fresh repo on the server (under namespace "alice",
// since alice is the logged-in suite identity), clones it into a tempdir,
// configures the clone as alice, and returns (repoQual, cloneDir). repoQual
// is the slash-qualified "alice/<name>" identifier callers thread through
// any URL or --repo flag.
func newRepoAndClone(t *testing.T) (string, string) {
	t.Helper()
	return newRepoAndCloneWith(t, nil)
}

// newRepoAndCloneWith is newRepoAndClone with extra files (path to body)
// in main's bootstrap commit, e.g. a .gitstack/policy.toml.
func newRepoAndCloneWith(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("itest%d", n)
	if out, err := runGS("", "repo", "create", repoName); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repoName, err, out)
	}
	repoQual := "alice/" + repoName

	// bob and carol need write access to exercise the LGTM / comment paths
	// against alice's repo.
	seedMainWithFiles(t, repoName, files)
	grantCollab(t, repoQual, bobULID, "write")
	grantCollab(t, repoQual, carolULID, "write")

	clone := t.TempDir()
	cloneURL := serverURL + "/" + repoQual + ".git"
	if out, err := exec.Command("git", "clone", "-q", cloneURL, clone).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	mustGitIn(t, clone, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, clone, "config", "user.name", "alice")
	return repoQual, clone
}

// oneLGTMPolicy is main's landing policy for tests of the LGTM gate: the
// default policy needs no LGTM, so they pin the old rule, lgtms(1).
var oneLGTMPolicy = map[string]string{".gitstack/policy.star": starOf("lgtms(1)")}

// starOf is a policy.star whose review(r) returns reqs.
func starOf(reqs string) string { return "def review(r):\n    return [" + reqs + "]\n" }

// seedMainWithFiles pushes the bootstrap commit to the new, empty repo's
// main through the server, as alice: the base file plus files (path to
// body), so main exists before the first clone. The first push to an empty
// repo's main is the one direct push to main the server takes.
func seedMainWithFiles(t *testing.T, repoName string, files map[string]string) {
	t.Helper()
	work := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "--initial-branch=main")
	git("config", "user.email", "alice@gitstack.test")
	git("config", "user.name", "alice")
	writeFile(t, work, ".gitstack-base", "base for "+repoName+"\n")
	git("add", "-f", ".gitstack-base")
	for path, body := range files {
		writeFile(t, work, path, body)
		git("add", "-f", path)
	}
	git("commit", "-q", "-m", "bootstrap main")
	git("push", "-q", serverURL+"/alice/"+repoName+".git", "HEAD:refs/heads/main")
}

// grantCollab grants ulid role on repoQual through the collaborators API,
// as alice (the namespace owner), the path the settings page drives.
func grantCollab(t *testing.T, repoQual, ulid, role string) {
	t.Helper()
	var res struct {
		Status string `json:"status"`
	}
	apiPost(t, aliceToken, "/repos/"+repoQual+"/collaborators",
		map[string]any{"ulid": ulid, "role": role}, &res)
	if res.Status != "granted" {
		t.Fatalf("collaborator grant for %s = %+v", ulid, res)
	}
}

// outsideRepoDir is where gs runs for a call that passes no cwd: an
// empty folder under the suite root, outside any git repository. The test
// package dir would put gs inside this checkout, a GitStack repo whose
// origin no suite profile signs in to, which gs refuses (config/remote.go).
var outsideRepoDir string

// gsCwd is cwd, or outsideRepoDir when cwd is empty.
func gsCwd(cwd string) string {
	if cwd == "" {
		return outsideRepoDir
	}
	return cwd
}

// runGS invokes the gs binary in cwd (empty cwd means outsideRepoDir; for
// most calls you'll pass a clone dir). Returns combined stdout+stderr.
func runGS(cwd string, args ...string) (string, error) {
	return runGSHome(homeDir, cwd, args...)
}

// runGSHome is runGS with an explicit HOME. Use it for tests that exercise
// per-user credentials or logged-out states instead of the suite-wide alice
// identity.
func runGSHome(home, cwd string, args ...string) (string, error) {
	cmd := exec.Command(binGS, args...)
	cmd.Dir = gsCwd(cwd)
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runGSAs invokes gs as the given suite user (alice|bob|carol|dave|eve),
// using that user's seeded credential HOME (see homeForUser).
func runGSAs(t *testing.T, user, cwd string, args ...string) (string, error) {
	t.Helper()
	return runGSHome(homeForUser(t, user), cwd, args...)
}

// mustGSAs is runGSAs but fatals on error. Returns combined output.
func mustGSAs(t *testing.T, user, cwd string, args ...string) string {
	t.Helper()
	out, err := runGSAs(t, user, cwd, args...)
	if err != nil {
		t.Fatalf("gs %s (as %s): %v\n%s", strings.Join(args, " "), user, err, out)
	}
	return out
}

// mustGS is runGS but fatals on error. Returns stdout.
func mustGS(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	out, err := runGS(cwd, args...)
	if err != nil {
		t.Fatalf("gs %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func mustGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// writeFile writes content to dir/name (creating parents) and returns its
// absolute path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// commitNewFile writes a file, git-adds it, and runs gs commit with the given
// message. Designed for fixture setup at top of stack.
func commitNewFile(t *testing.T, dir, name, content, msg string) {
	t.Helper()
	writeFile(t, dir, name, content)
	mustGitIn(t, dir, "add", name)
	mustGS(t, dir, "commit", "-m", msg)
}

// reviewCreate carves a new review. Mid-stack carves defer the auto-push;
// the create that reaches the branch tip pushes and allocates patchsets for
// the whole stack, so only "created Rn" is asserted here.
func reviewCreate(t *testing.T, dir, rangeSpec, title string) {
	t.Helper()
	out := mustGS(t, dir, "review", "create", rangeSpec, "-t", title)
	if !strings.Contains(out, "created R") {
		t.Fatalf("review create: missing 'created Rn' in output: %s", out)
	}
}

// loadManifest reads .gitstack/branch-reviews.json from dir.
func loadManifest(t *testing.T, dir string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	return m
}

// reviewTip returns the TipSHA for reviewID from the local manifest. Fails
// the test if the review isn't present.
func reviewTip(t *testing.T, dir, reviewID string) string {
	t.Helper()
	m := loadManifest(t, dir)
	for _, r := range m.Reviews {
		if r.ReviewID == reviewID {
			return r.TipSHA
		}
	}
	t.Fatalf("review %s not in manifest (reviews=%s)", reviewID, manifestJSON(m))
	return ""
}

func manifestJSON(m *manifest.Manifest) string {
	b, _ := json.MarshalIndent(m, "", "  ")
	return string(b)
}

// revParse resolves a ref/SHA inside dir to a full SHA.
func revParse(t *testing.T, dir, ref string) string {
	t.Helper()
	return strings.TrimSpace(mustGitIn(t, dir, "rev-parse", ref))
}

// buildSingleReviewBranch creates branch `name` with two commits and a single
// review covering both. Returns the repo + clone dir.
func buildSingleReviewBranch(t *testing.T, branch, title string) (string, string) {
	t.Helper()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", branch)
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", title)
	mustGS(t, clone, "push")
	return repo, clone
}

// newSingleReviewClone creates a repo and a clone whose branch "feat" holds
// one commit adding file with content, carved as review R1 and pushed.
// Returns the repo + clone dir.
func newSingleReviewClone(t *testing.T, file, content string) (string, string) {
	t.Helper()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, file, content, "add "+file)
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R1")
	mustGS(t, clone, "push")
	return repo, clone
}

// refExists reports whether ref (a full ref name) resolves in the git
// repository at dir, which may be a bare repo or a clone.
func refExists(dir, ref string) bool {
	return exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", ref).Run() == nil
}

// build3ReviewStack creates a 3-commit branch "feat" off main, pushes the
// branch, then carves R1, R2, R3 (one commit each) and pushes patchsets.
// Files: r1.txt ("r1\n"), r2.txt ("r2\n"), r3.txt ("r3\n").
// Returns the branch name. Thin wrapper around buildNReviewStack for the
// common 3-deep case used by most tests.
func build3ReviewStack(t *testing.T, clone string) string {
	t.Helper()
	return buildNReviewStack(t, clone, 3)
}

// buildNReviewStack creates an n-commit branch "feat" off main, pushes the
// branch, then carves R1..Rn (one commit each) and pushes patchsets. File i
// is named r<i>.txt with content "r<i>\n". Returns the branch name.
//
// Use this for tests that need to exercise deeper stacks (pagination,
// bottom-up submit, manifest scaling). For the common n=3 case, prefer
// build3ReviewStack so test intent stays obvious.
func buildNReviewStack(t *testing.T, clone string, n int) string {
	t.Helper()
	if n < 1 {
		t.Fatalf("buildNReviewStack: n must be >= 1, got %d", n)
	}
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	for i := 1; i <= n; i++ {
		name := fmt.Sprintf("r%d.txt", i)
		commitNewFile(t, clone, name, fmt.Sprintf("r%d\n", i), fmt.Sprintf("R%d commit", i))
	}
	mustGS(t, clone, "push")
	// Carve bottom-up so the server assigns R1=oldest .. Rn=newest, matching
	// what build3ReviewStack has always produced and what call sites expect.
	for i := 1; i <= n; i++ {
		from := n - i + 1
		to := n - i
		rangeSpec := fmt.Sprintf("HEAD~%d..HEAD~%d", from, to)
		if to == 0 {
			rangeSpec = fmt.Sprintf("HEAD~%d..HEAD", from)
		}
		reviewCreate(t, clone, rangeSpec, fmt.Sprintf("R%d", i))
	}
	mustGS(t, clone, "push")
	return "feat"
}

// build2ReviewStackSharedFile builds a "feat" branch where R1 adds shared.txt
// with content "v1\n" and R2 overwrites it with "v2\n". Useful for forcing
// content conflicts in mid-stack amends.
func build2ReviewStackSharedFile(t *testing.T, clone string) string {
	t.Helper()
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "shared.txt", "v2\n", "R2 modifies shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2")
	mustGS(t, clone, "push")
	return "feat"
}
