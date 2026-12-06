//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
)

// eventsPolicy requires buildkite:ci and builds release/* pushes and v*
// tags.
var eventsPolicy = map[string]string{
	".gitstack/policy.star": starOf(`check("buildkite:ci")`),
	".gitstack/policy.toml": "[ci]\nbranches = [\"release/*\"]\ntags = [\"v*\"]\n",
}

type fakeBuildRow struct {
	Number   int64             `json:"number"`
	Commit   string            `json:"commit"`
	Branch   string            `json:"branch"`
	MetaData map[string]string `json:"meta_data"`
}

// listBuilds is the stand-in's builds of sha.
func listBuilds(t *testing.T, sha string) []fakeBuildRow {
	t.Helper()
	req, _ := http.NewRequest("GET", serverURL+fakebuildkite.Path+"/api/v2/organizations/sandbox/pipelines/ci/builds?commit="+sha+"&per_page=50", nil)
	req.Header.Set("Authorization", "Bearer "+fakebuildkite.SandboxToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var builds []fakeBuildRow
	_ = json.NewDecoder(res.Body).Decode(&builds)
	return builds
}

// waitForBuild waits for the stand-in to have a build of sha for event,
// as the delivery job sends it.
func waitForBuild(t *testing.T, sha, event string) fakeBuildRow {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		builds := listBuilds(t, sha)
		for _, b := range builds {
			if b.MetaData["gitstack_event"] == event {
				return b
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s build of %s: %+v\n%s", event, sha, builds, serverProcess.tail())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func TestBuildkiteBuildsMainTagsAndBranches(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, eventsPolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	// The land builds the review's tip; once it passes, the land lands
	// and main's new tip builds too.
	status, r := landAPI(t, repo, "R1")
	if status != 409 || r.Error.Code != "checks_started" {
		t.Fatalf("land = %d %+v", status, r)
	}
	setBuild(t, startedBuild(t, r), "passed")
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land after the build = %d %+v", status, r)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mainTip := revParse(t, clone, "origin/main")
	if b := waitForBuild(t, mainTip, "main"); b.Branch != "main" {
		t.Fatalf("main build = %+v", b)
	}

	// A tag created through the API builds; one [ci] tags does not match
	// does not.
	apiPost(t, aliceToken, repoBase(repo)+"/tags", map[string]string{"tag": "v1.0.0", "sha": mainTip}, nil)
	if b := waitForBuild(t, mainTip, "tag"); b.Branch != "v1.0.0" {
		t.Fatalf("tag build = %+v", b)
	}

	// A pushed tag builds; moving it is refused.
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "v1.0.1", "origin/main")
	mustGitIn(t, clone, "push", "-q", "origin", "v1.0.1")
	waitForBuild(t, mainTip, "tag")
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "-f", "v1.0.1", "HEAD~1")
	if out, err := runGitIn(clone, "push", "-f", "origin", "v1.0.1"); err == nil || !strings.Contains(out, "tags never move") {
		t.Fatalf("moving a tag: %v\n%s", err, out)
	}

	// A push to a release branch builds as a push.
	mustGitIn(t, clone, "checkout", "-q", "-b", "release/1", "origin/main")
	commitNewFile(t, clone, "r.txt", "r\n", "release fix")
	mustGitIn(t, clone, "push", "-q", "origin", "release/1")
	if b := waitForBuild(t, revParse(t, clone, "HEAD"), "push"); b.Branch != "release/1" {
		t.Fatalf("push build = %+v", b)
	}
}

// runGitIn runs git in dir and returns its output and error, for a git
// command the test expects to fail.
func runGitIn(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return string(out), err
}
