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

// eventsPolicy requires ci.
var eventsPolicy = map[string]string{".gitstack/policy.star": starOf(`check("ci")`)}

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

// A land asks a builder for nothing by itself: the review's checks ran
// before it, and main runs only what push(p) asks for, here nothing.
func TestBuildkiteLandStartsNoMainBuild(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, eventsPolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	// The land builds the review's tip; once it passes, the land lands,
	// and main's new tip gets no build: the policy's push(p) asks for none.
	setBuild(t, newestBuild(t, landAsksForChecks(t, repo, "R1")), "passed")
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land after the build = %d %+v", status, r)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mainTip := revParse(t, clone, "origin/main")
	// The delivery job runs every 10 seconds; give it two passes.
	time.Sleep(12 * time.Second)
	for _, b := range listBuilds(t, mainTip) {
		if b.Branch == "main" || b.MetaData["gitstack_ref"] == "refs/heads/main" {
			t.Fatalf("a build of main after the land: %+v", b)
		}
	}

	// A pushed tag never moves.
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "v1.0.1", "origin/main")
	mustGitIn(t, clone, "push", "-q", "origin", "v1.0.1")
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "-f", "v1.0.1", "HEAD~1")
	if out, err := runGitIn(clone, "push", "-f", "origin", "v1.0.1"); err == nil || !strings.Contains(out, "tags never move") {
		t.Fatalf("moving a tag: %v\n%s", err, out)
	}
}

// runGitIn runs git in dir and returns its output and error, for a git
// command the test expects to fail.
func runGitIn(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return string(out), err
}
