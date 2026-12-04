//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitThenCloneExistingRepo(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("init%d", n)
	repoQual := "alice/" + repoName

	project := filepath.Join(t.TempDir(), "project")
	writeFile(t, project, "README.md", "# project\n")

	out := mustGS(t, "", "init", "--repo", repoName, project)
	wantOrigin := serverURL + "/" + repoQual + ".git"
	if !strings.Contains(out, "origin: "+wantOrigin) {
		t.Fatalf("gs init output missing origin %q:\n%s", wantOrigin, out)
	}
	if got := strings.TrimSpace(mustGitIn(t, project, "remote", "get-url", "origin")); got != wantOrigin {
		t.Fatalf("origin = %q, want %q", got, wantOrigin)
	}
	if got := strings.TrimSpace(mustGitIn(t, project, "branch", "--show-current")); got != "main" {
		t.Fatalf("branch = %q, want main", got)
	}

	mustGitIn(t, project, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, project, "config", "user.name", "alice")
	mustGitIn(t, project, "checkout", "-q", "-b", "bootstrap")
	mustGS(t, project, "add", "README.md")
	mustGS(t, project, "commit", "-m", "initial project")
	mustGS(t, project, "push")

	cloneDir := filepath.Join(t.TempDir(), "clone")
	mustGS(t, "", "clone", repoQual, cloneDir)
	mustGitIn(t, cloneDir, "checkout", "-q", "bootstrap")
	body, err := os.ReadFile(filepath.Join(cloneDir, "README.md"))
	if err != nil {
		t.Fatalf("read cloned README: %v", err)
	}
	if string(body) != "# project\n" {
		t.Fatalf("cloned README = %q, want project contents", string(body))
	}
}

// TestInitFirstReviewLands follows gs init's own next step on a brand-new
// repo: branch, commit, open a review, land it. init seeds main with an
// empty commit so the first review has a base to stack on and land into.
func TestInitFirstReviewLands(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("initland%d", n)
	repoQual := "alice/" + repoName

	project := filepath.Join(t.TempDir(), "project")
	writeFile(t, project, "README.md", "# project\n")
	mustGS(t, "", "init", "--repo", repoName, project)
	mustGitIn(t, project, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, project, "config", "user.name", "alice")
	seed := strings.TrimSpace(mustGitIn(t, project, "rev-parse", "HEAD"))
	if got := strings.TrimSpace(mustGitIn(t, project, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(got, seed) {
		t.Fatalf("server main = %q, want the seed commit %s", got, seed)
	}

	mustGS(t, project, "switch", "-c", "first")
	mustGS(t, project, "add", "README.md")
	mustGS(t, project, "commit", "-m", "initial project", "--review", "-t", "initial project")
	out := mustGS(t, project, "submit", "R1")
	if !strings.Contains(out, "submitted R1") {
		t.Fatalf("submit output missing submitted line:\n%s", out)
	}
	mustGitIn(t, project, "fetch", "-q", "origin", "main")
	if got := mustGitIn(t, project, "show", "origin/main:README.md"); got != "# project\n" {
		t.Fatalf("origin/main:README.md = %q, want landed content", got)
	}
	if got := reviewStatus(t, repoQual, "R1"); got != "landed" {
		t.Fatalf("R1 status = %q, want landed", got)
	}
}

func TestPushToMainShowsServerReason(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("mainreject%d", n)
	repoQual := "alice/" + repoName
	if out, err := runGS("", "repo", "create", "--seed", repoName); err != nil {
		t.Fatalf("gs repo create --seed %s: %v\n%s", repoName, err, out)
	}

	project := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGitIn(t, project, "init", "-q", "-b", "main")
	mustGitIn(t, project, "remote", "add", "origin", serverURL+"/"+repoQual+".git")
	mustGitIn(t, project, "fetch", "-q", "origin", "main")
	mustGitIn(t, project, "checkout", "-q", "-B", "main", "origin/main")
	mustGitIn(t, project, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, project, "config", "user.name", "alice")
	writeFile(t, project, "README.md", "# project\n")
	mustGS(t, project, "add", "README.md")
	mustGS(t, project, "commit", "-m", "test1")

	out, err := runGS(project, "push")
	if err == nil {
		t.Fatalf("gs push on main succeeded; want rejection")
	}
	if !strings.Contains(out, "server rejected the push:") {
		t.Fatalf("push output missing rejection header:\n%s", out)
	}
	if !strings.Contains(out, "refusing direct push to refs/heads/main") {
		t.Fatalf("push output missing server reason:\n%s", out)
	}
	if strings.Contains(out, "see message above") {
		t.Fatalf("push output still points at missing prior message:\n%s", out)
	}
}

func TestEmptyRepoAllowsFirstMainPushOnly(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("restore%d", n)
	if out, err := runGS("", "repo", "create", repoName); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repoName, err, out)
	}
	repoQual := "alice/" + repoName

	project := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGitIn(t, project, "init", "-q", "-b", "main")
	mustGitIn(t, project, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, project, "config", "user.name", "alice")
	writeFile(t, project, "README.md", "# restored\n")
	mustGitIn(t, project, "add", "README.md")
	mustGitIn(t, project, "commit", "-q", "-m", "restore main")
	mustGitIn(t, project, "remote", "add", "origin", serverURL+"/"+repoQual+".git")
	firstTip := strings.TrimSpace(mustGitIn(t, project, "rev-parse", "HEAD"))

	if out, err := runGS(project, "push"); err != nil {
		t.Fatalf("first main push to empty repo failed: %v\n%s", err, out)
	}
	mustGitIn(t, project, "fetch", "-q", "origin", "main")
	if got := strings.TrimSpace(mustGitIn(t, project, "rev-parse", "refs/remotes/origin/main")); got != firstTip {
		t.Fatalf("origin/main = %s; want %s", got, firstTip)
	}

	writeFile(t, project, "later.txt", "later\n")
	mustGitIn(t, project, "add", "later.txt")
	mustGitIn(t, project, "commit", "-q", "-m", "later direct main")
	out, err := runGS(project, "push")
	if err == nil {
		t.Fatalf("second direct main push succeeded; want rejection\n%s", out)
	}
	if !strings.Contains(out, "refusing direct push to refs/heads/main") {
		t.Fatalf("second push output missing main rejection:\n%s", out)
	}
}

func TestRepoRestoreReanchorsSeededRecreate(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := build3ReviewStack(t, clone)
	base := revParse(t, clone, "refs/heads/main")
	_, name, ok := strings.Cut(repo, "/")
	if !ok {
		t.Fatalf("repo %q missing namespace", repo)
	}

	status, body := apiCallRaw(t, "DELETE", aliceToken, repoBase(repo), nil)
	if status != 200 {
		t.Fatalf("delete repo status = %d: %s", status, body)
	}
	if out, err := runGS("", "repo", "create", "--seed", name); err != nil {
		t.Fatalf("recreate repo: %v\n%s", err, out)
	}

	mustGitIn(t, clone, "checkout", "-q", branch)
	out := mustGS(t, clone, "repo", "restore", "--base", "main")
	if !strings.Contains(out, "restored main") {
		t.Fatalf("restore output missing main line:\n%s", out)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin", "main")
	if got := revParse(t, clone, "refs/remotes/origin/main"); got != base {
		t.Fatalf("origin/main = %s; want restored base %s", got, base)
	}
	list := mustGS(t, clone, "review", "list", "--all", "--branch", branch)
	for _, want := range []string{"R1", "R2", "R3"} {
		if !strings.Contains(list, want) {
			t.Fatalf("review list missing %s after restore:\n%s", want, list)
		}
	}
}

func TestCloneHydratesCheckedOutBranch(t *testing.T) {
	t.Parallel()
	repo, original := newRepoAndClone(t)
	build3ReviewStack(t, original)

	ns, name, ok := strings.Cut(repo, "/")
	if !ok {
		t.Fatalf("repo %q missing namespace", repo)
	}
	// No request moves HEAD, so the fixture points it at feat in the truth.
	truthSetHead(t, suiteDataDir(), serverRepoID(t, suiteDataDir(), ns, name), "feat")

	fresh := filepath.Join(t.TempDir(), "fresh")
	mustGS(t, "", "clone", repo, fresh)
	out := mustGS(t, fresh, "status")
	if !strings.Contains(out, "on feat · R3 of 3") {
		t.Fatalf("fresh gs clone did not hydrate checked-out review branch:\n%s", out)
	}
}

func TestGSCloneCheckoutCommitPushReviewSubmitFlow(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("flow%d", n)
	if out, err := runGS("", "repo", "create", repoName); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repoName, err, out)
	}
	repoQual := "alice/" + repoName
	seedMainWithFiles(t, repoName, nil)
	grantCollab(t, repoQual, bobULID, "write")

	cloneDir := filepath.Join(t.TempDir(), "clone")
	mustGS(t, "", "clone", repoQual, cloneDir)
	mustGitIn(t, cloneDir, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, cloneDir, "config", "user.name", "alice")

	mustGS(t, cloneDir, "checkout", "feature/flow")
	if got := strings.TrimSpace(mustGitIn(t, cloneDir, "branch", "--show-current")); got != "feature/flow" {
		t.Fatalf("branch after gs checkout = %q, want feature/flow", got)
	}
	writeFile(t, cloneDir, "flow.txt", "flow\n")
	mustGS(t, cloneDir, "add", "flow.txt")
	mustGS(t, cloneDir, "commit", "-m", "flow change")
	mustGS(t, cloneDir, "push")
	reviewCreate(t, cloneDir, "HEAD~1..HEAD", "flow review")
	mustGS(t, cloneDir, "push")

	lgtmAs(t, bobToken, repoQual, "R1")
	out, err := runGS(cloneDir, "submit", "R1", "--squash")
	if err != nil {
		t.Fatalf("gs submit: %v\n%s", err, out)
	}
	if !strings.Contains(out, "submitted R1") {
		t.Fatalf("submit output missing submitted line:\n%s", out)
	}
	if got := reviewStatus(t, repoQual, "R1"); got != "landed" {
		t.Fatalf("R1 status = %q, want landed", got)
	}
	mustGitIn(t, cloneDir, "fetch", "-q", "origin", "main")
	if got := mustGitIn(t, cloneDir, "show", "origin/main:flow.txt"); got != "flow\n" {
		t.Fatalf("origin/main:flow.txt = %q, want landed content", got)
	}
}

func TestCheckoutBranchCommitPushShowsUncoveredCommit(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)

	writeFile(t, clone, "README.md", "# demo\n\n1\n")
	mustGS(t, clone, "checkout", "test_branch")

	out, err := runGS(clone, "commit", "-m", "test1")
	if err == nil {
		t.Fatalf("gs commit without gs add succeeded; want staged-change error:\n%s", out)
	}
	if !strings.Contains(out, "no staged changes") || !strings.Contains(out, "gs add") {
		t.Fatalf("commit output missing staged-change hint:\n%s", out)
	}

	mustGS(t, clone, "add", "README.md")
	mustGS(t, clone, "commit", "-m", "test1")

	stackOut := mustGS(t, clone, "stack", "--commits")
	for _, want := range []string{"c1", "test1", "uncovered"} {
		if !strings.Contains(stackOut, want) {
			t.Fatalf("stack --commits missing %q:\n%s", want, stackOut)
		}
	}

	remoteOut := mustGS(t, clone, "remote")
	if strings.TrimSpace(remoteOut) != "origin" {
		t.Fatalf("remote passthrough output = %q, want origin", remoteOut)
	}

	pushOut := mustGS(t, clone, "push")
	if !strings.Contains(pushOut, "pushed branch test_branch") {
		t.Fatalf("push output missing branch confirmation:\n%s", pushOut)
	}

	bare := suiteBare(t, repo)
	remoteTip := strings.TrimSpace(mustGitIn(t, bare, "rev-parse", "refs/heads/test_branch"))
	if head := revParse(t, clone, "HEAD"); remoteTip != head {
		t.Fatalf("remote test_branch = %s; want local HEAD %s", remoteTip, head)
	}
}

func TestCheckoutExistingBranchCarriesLocalMainCommit(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	mustGitIn(t, clone, "checkout", "-q", "-b", "test_branch")
	mustGitIn(t, clone, "checkout", "-q", "main")

	writeFile(t, clone, "README.md", "# demo\n\n1\n")
	mustGS(t, clone, "add", "README.md")
	mustGS(t, clone, "commit", "-m", "new commit")
	mainTip := revParse(t, clone, "HEAD")

	mustGS(t, clone, "checkout", "test_branch")
	if got := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); got != "test_branch" {
		t.Fatalf("branch after gs checkout = %q, want test_branch", got)
	}
	if got := revParse(t, clone, "HEAD"); got != mainTip {
		t.Fatalf("test_branch HEAD = %s; want carried main commit %s", got, mainTip)
	}
	stackOut := mustGS(t, clone, "stack", "--commits")
	for _, want := range []string{"c1", "new commit", "uncovered"} {
		if !strings.Contains(stackOut, want) {
			t.Fatalf("stack --commits missing %q after checkout:\n%s", want, stackOut)
		}
	}
}
