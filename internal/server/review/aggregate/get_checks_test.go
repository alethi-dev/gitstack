package aggregate

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reportMidBuild is a review's per-review check results with a builder's
// report landing during an aggregate build: the first read sees the check
// running, and the report (done, a new checks version) lands just after
// it.
type reportMidBuild struct {
	mu      sync.Mutex
	state   string
	version int
}

func (c *reportMidBuild) reader(context.Context, *registry.Repo, *store.Review) reviewpolicy.CheckReader {
	return func(func() reviewpolicy.CheckPins) (map[string]policyscript.CheckResult, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		res := map[string]policyscript.CheckResult{"triage": {State: c.state}}
		if c.state == policyscript.CheckDone {
			res["triage"] = policyscript.CheckResult{State: c.state, Outcome: "pass"}
		}
		if c.state == policyscript.CheckRunning {
			c.state, c.version = policyscript.CheckDone, c.version+1
		}
		return res, nil
	}
}

func (c *reportMidBuild) checksVersion(context.Context, *registry.Repo, []string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strconv.Itoa(c.version), nil
}

// A check that reports while the aggregate is built leaves a copy that is
// never served as current: the next read builds again and shows the
// report. The cached copy once took the checks version read after the
// build, which already counted the report its verdict had not seen, so
// the review stayed "Waiting on triage" after triage passed.
func TestGetReviewRebuildsAfterACheckReportsMidBuild(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, callerULID := newDeps(t)
	commitMainPolicy(t, repotest.Path(deps.RepoRoot, "tester", "demo"), `
def review(r):
    reqs = [check("triage", per = "review")]
    if r.checks["triage"].state != "done":
        reqs.append(lgtms(1))
    return reqs
`)
	checks := &reportMidBuild{state: policyscript.CheckRunning}
	deps.ReviewChecks = checks.reader
	deps.ChecksVersion = checks.checksVersion
	ctx := context.Background()

	first, _, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("first GetReview: %v", err)
	}
	if first.Approval == nil || len(first.Approval.Pending) == 0 {
		t.Fatalf("first approval = %+v; want it waiting on the running triage", first.Approval)
	}
	second, _, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("second GetReview: %v", err)
	}
	if second == first || second.Approval == nil || len(second.Approval.Pending) != 0 {
		t.Fatalf("second approval = %+v (the cached copy: %v); want a build that saw triage done",
			second.Approval, second == first)
	}
}

// commitMainPolicy makes main of the repo at bare hold body as its
// .gitstack/policy.star.
func commitMainPolicy(t *testing.T, bare, body string) {
	t.Helper()
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sub := git("100644 blob "+git(body, "hash-object", "-w", "--stdin")+"\tpolicy.star\n", "mktree")
	root := git("040000 tree "+sub+"\t.gitstack\n", "mktree")
	git("", "update-ref", "refs/heads/main", git("", "commit-tree", root, "-m", "policy"))
}
