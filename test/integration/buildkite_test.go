//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
)

// The Buildkite connector end to end, against the server's own stand-in for
// Buildkite (GITSTACK_BUILDKITE_MODE=local, served under
// fakebuildkite.Path): a repo owner connects a pipeline, the landing policy
// requires ci (from the repo's only builder), and a land asks Buildkite to build its tip.

// buildkitePolicy requires the stand-in's sandbox/ci pipeline.
var buildkitePolicy = map[string]string{".gitstack/policy.star": starOf(`check("ci")`)}

type connectedBuildkite struct {
	ID            string `json:"id"`
	WebhookURL    string `json:"webhook_url"`
	WebhookSecret string `json:"webhook_secret"`
	FetchToken    string `json:"fetch_token"`
}

// connectBuildkite connects repo to the stand-in's sandbox/ci pipeline as
// alice and points the stand-in's webhook at the integration, as an owner
// pastes the URL and secret into Buildkite.
func connectBuildkite(t *testing.T, repo string) connectedBuildkite {
	t.Helper()
	var got connectedBuildkite
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{
		"kind":     "buildkite",
		"settings": map[string]string{"organization": "sandbox", "pipeline": "ci", "api_token": fakebuildkite.SandboxToken},
	}, &got)
	if got.ID == "" || got.WebhookSecret == "" || !strings.HasPrefix(got.FetchToken, "gsi_") ||
		!strings.HasSuffix(got.WebhookURL, "/hooks/buildkite/"+got.ID) {
		t.Fatalf("connect = %+v", got)
	}
	setFakeWebhook(t, got.WebhookURL, got.WebhookSecret)
	return got
}

func setFakeWebhook(t *testing.T, hook, secret string) {
	t.Helper()
	fakeForm(t, "/webhook", url.Values{"url": {hook}, "secret": {secret}})
}

// fakeForm posts one of the stand-in page's forms.
func fakeForm(t *testing.T, p string, form url.Values) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.PostForm(serverURL+fakebuildkite.Path+p, form)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusSeeOther || strings.Contains(loc, "err=") {
		t.Fatalf("fake buildkite %s: %d %s", p, res.StatusCode, loc)
	}
}

// setBuild moves build number of sandbox/ci to state; the stand-in
// delivers the event to its webhook unless the webhook is unset.
func setBuild(t *testing.T, number, state string) {
	t.Helper()
	fakeForm(t, "/state", url.Values{"org": {"sandbox"}, "pipeline": {"ci"}, "number": {number}, "state": {state}})
}

type landRefusal struct {
	Error struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func landAPI(t *testing.T, repo, reviewID string) (int, landRefusal) {
	t.Helper()
	status, body := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/"+reviewID+"/land", map[string]any{})
	var r landRefusal
	_ = json.Unmarshal([]byte(body), &r)
	return status, r
}

// landAsksForChecks lands reviewID, the top of a draft stack whose checks
// have not run, and answers the tip they were asked for. The land raises
// the ready line to reviewID (ready_raised), and that raise is what asks:
// the land asks itself (checks_started, naming the tip), or a policy
// evaluation an earlier push queued runs between the raise and the land's
// gate, sees reviewID ready and asks first (checks_pending). Which one
// wins is a race; both are this land's request.
func landAsksForChecks(t *testing.T, repo, reviewID string) string {
	t.Helper()
	tip := serverReviewTip(t, repo, reviewID)
	status, r := landAPI(t, repo, reviewID)
	code := r.Error.Code
	if status != 409 || (code != "checks_started" && code != "checks_pending") || r.Error.Details["ready_raised"] != reviewID {
		t.Fatalf("first land of %s = %d %+v, want checks_started or checks_pending, raising the ready line", reviewID, status, r)
	}
	if code == "checks_started" && r.Error.Details["tip_sha"] != tip {
		t.Fatalf("checks_started on %v, want the review's tip %s", r.Error.Details["tip_sha"], tip)
	}
	return tip
}

// startedBuild is the number of the build a checks_started refusal asked
// for: the stand-in's newest build of the refusal's tip, once the delivery
// job sends it.
func startedBuild(t *testing.T, r landRefusal) string {
	t.Helper()
	sha, _ := r.Error.Details["tip_sha"].(string)
	if sha == "" {
		t.Fatalf("checks_started names no tip: %+v", r.Error)
	}
	return newestBuild(t, sha)
}

// newestBuild waits for the stand-in to have a build of sha and answers
// the newest one's number.
func newestBuild(t *testing.T, sha string) string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		var newest int64
		for _, b := range listBuilds(t, sha) {
			newest = max(newest, b.Number)
		}
		if newest > 0 {
			return strconv.FormatInt(newest, 10)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no build of %s\n%s", sha, serverProcess.tail())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// fakeBuild reads one build's env from the stand-in's API.
func fakeBuild(t *testing.T, number string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", serverURL+fakebuildkite.Path+"/api/v2/organizations/sandbox/pipelines/ci/builds/"+number, nil)
	req.Header.Set("Authorization", "Bearer "+fakebuildkite.SandboxToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var b map[string]any
	if err := json.NewDecoder(res.Body).Decode(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuildkiteLandWaitsForTheBuild(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	bk := connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	// The land asks Buildkite for a build of the tip.
	tip := landAsksForChecks(t, repo, "R1")
	number := newestBuild(t, tip)
	b := fakeBuild(t, number)
	env, _ := b["env"].(map[string]any)
	if b["commit"] != tip || b["branch"] != "feat" || env["GITSTACK_REPO"] != repo || env["GITSTACK_TARGET"] != "batch" || env["GITSTACK_STACK"] != "feat" {
		t.Fatalf("build = %v", b)
	}
	// Asking again finds the same build: the land waits on it.
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("second land = %d %+v, want checks_pending", status, r)
	}

	// The CI agent clones with the fetch token and fetches the tip by id.
	work := t.TempDir()
	fetchURL := strings.Replace(serverURL, "http://", "http://buildkite:"+bk.FetchToken+"@", 1) + "/" + repo + ".git"
	if out, err := exec.Command("git", "clone", "-q", fetchURL, work).CombinedOutput(); err != nil {
		t.Fatalf("clone with the fetch token: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", work, "fetch", "-q", "origin", tip).CombinedOutput(); err != nil {
		t.Fatalf("fetch the review tip by id: %v\n%s", err, out)
	}

	// gs submit waits for the checks and lands once the signed webhook
	// says the build passed.
	done := make(chan error, 1)
	var out string
	go func() {
		var err error
		out, err = runGS(clone, "submit", "R1")
		done <- err
	}()
	time.Sleep(2 * time.Second)
	setBuild(t, number, "running")
	setBuild(t, number, "passed")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("gs submit: %v\n%s", err, out)
		}
	case <-time.After(90 * time.Second):
		status, r := landAPI(t, repo, "R1")
		var agg map[string]any
		apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &agg)
		t.Fatalf("gs submit did not land after the build passed; land now = %d %+v; checks %v", status, r, agg["checks"])
	}
	if st := reviewStatus(t, repo, "R1"); st != "landed" {
		t.Fatalf("R1 status = %q, want landed\n%s", st, out)
	}
}

func TestBuildkiteFailedBuildRefusesTheLand(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	setBuild(t, newestBuild(t, landAsksForChecks(t, repo, "R1")), "failed")
	status, r := landAPI(t, repo, "R1")
	if status != 409 || r.Error.Code != "checks_failed" {
		t.Fatalf("land after a failed build = %d %+v, want checks_failed", status, r)
	}
	if checks, _ := r.Error.Details["checks"].([]any); len(checks) != 1 || checks[0] != "ci" {
		t.Fatalf("failing checks = %v", r.Error.Details["checks"])
	}
}

func TestBuildkiteLostWebhookIsPolled(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	bk := connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	number := newestBuild(t, landAsksForChecks(t, repo, "R1"))
	// The delivery never comes: the stand-in has no webhook to send to.
	setFakeWebhook(t, "", "")
	setBuild(t, number, "passed")
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, r := landAPI(t, repo, "R1")
		if status == 200 {
			break
		}
		if r.Error.Code != "checks_pending" || time.Now().After(deadline) {
			t.Fatalf("land while the poll catches up = %d %+v", status, r)
		}
		time.Sleep(time.Second)
	}
	setFakeWebhook(t, bk.WebhookURL, bk.WebhookSecret)
	if st := reviewStatus(t, repo, "R1"); st != "landed" {
		t.Fatalf("R1 = %q, want landed", st)
	}
}

// A pipeline with no webhook at all reports only through the poll, which
// reads the build GitStack started from the moment it was sent.
func TestBuildkiteWithoutWebhookIsPolled(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	bk := connectBuildkite(t, repo)
	setFakeWebhook(t, "", "")
	t.Cleanup(func() { setFakeWebhook(t, bk.WebhookURL, bk.WebhookSecret) })
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")
	number := newestBuild(t, landAsksForChecks(t, repo, "R1"))
	setBuild(t, number, "passed")
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, r := landAPI(t, repo, "R1")
		if status == 200 {
			break
		}
		if r.Error.Code != "checks_pending" || time.Now().After(deadline) {
			t.Fatalf("land while the poll catches up = %d %+v", status, r)
		}
		time.Sleep(time.Second)
	}
	if st := reviewStatus(t, repo, "R1"); st != "landed" {
		t.Fatalf("R1 = %q, want landed", st)
	}
}

func TestBuildkiteWebhookRefusesForgedDeliveries(t *testing.T) {
	repo, _ := newRepoAndCloneWith(t, buildkitePolicy)
	bk := connectBuildkite(t, repo)
	for _, tc := range []struct {
		name, hook, header string
		want               int
	}{
		{"no signature", bk.WebhookURL, "", 401},
		{"wrong secret", bk.WebhookURL, "timestamp=" + strings.Repeat("1", 10) + ",signature=00", 401},
		{"unknown integration", serverURL + "/hooks/buildkite/01NOSUCHINTEGRATION", "", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", tc.hook, strings.NewReader(`{"event":"build.finished","build":{"state":"passed"}}`))
			if tc.header != "" {
				req.Header.Set("X-Buildkite-Signature", tc.header)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.want {
				t.Fatalf("delivery = %d, want %d", res.StatusCode, tc.want)
			}
		})
	}
}
