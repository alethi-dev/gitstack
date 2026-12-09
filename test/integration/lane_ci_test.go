//go:build integration

package integration_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLaneCIApprovalThroughGS drives CI approval on a contributor's lane
// with gs on both sides. eve's lane changes a workflow file, on a repo whose
// required check a webhook builder reports. eve cannot approve and is told
// to wait; bob, a maintainer, is pointed at gs review ci, which refuses
// until he names --allow-ci-changes and then asks the builder for a build.
// The flag confirms only the tip whose files gs printed: a push after the
// refusal is refused as a new patchset, and the next plain run lists the
// files again. --cancel withdraws the approval, and once approved again
// the builder's result on the new request gates the land.
func TestLaneCIApprovalThroughGS(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var deliveries []plannerDelivery
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d plannerDelivery
		_ = json.Unmarshal(b, &d)
		mu.Lock()
		deliveries = append(deliveries, d)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(builder.Close)
	builds := func() int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, d := range deliveries {
			if d.Event == "checks" {
				n++
			}
		}
		return n
	}

	repo, _ := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("webhook:test")`)})
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	var conn struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": builder.URL + "/build"}}, &conn)

	// eve's lane changes the CI it would run.
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "fix.txt", "a fix\n")
	writeFile(t, eve, ".github/workflows/ci.yml", "on: push\njobs: {}\n")
	mustGSAs(t, "eve", eve, "add", "fix.txt", ".github/workflows/ci.yml")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the bug")
	mustGSAs(t, "eve", eve, "review", "create", "-t", "fix: the bug")
	id := loadManifest(t, eve).Reviews[0].ReviewID

	// eve cannot approve her own lane's CI, and waits for a maintainer.
	if out, err := runGSAs(t, "eve", eve, "review", "ci", id); err == nil || !strings.Contains(out, "gs: a maintainer approves CI for a contributor's lane\n") {
		t.Fatalf("contributor gs review ci: err %v\n%s", err, out)
	}
	if out := mustGSAs(t, "eve", eve, "stack"); !strings.Contains(out, "needs CI approval") || !strings.Contains(out, "next: wait for a maintainer to approve CI") {
		t.Fatalf("contributor gs stack:\n%s", out)
	}

	// bob is pointed at gs review ci.
	bobParent := t.TempDir()
	mustGSAs(t, "bob", bobParent, "clone", repo, "bob")
	bob := filepath.Join(bobParent, "bob")
	mustGSAs(t, "bob", bob, "checkout", "@eve/fix")
	if out := mustGSAs(t, "bob", bob, "stack"); !strings.Contains(out, "needs CI approval") || !strings.Contains(out, "next: gs review ci "+id+"\n") {
		t.Fatalf("maintainer gs stack:\n%s", out)
	}
	if out := mustGSAs(t, "bob", bob, "review", "show", id); !strings.Contains(out, "ci: needs approval\n") || !strings.Contains(out, ".github/workflows/ci.yml  +2") {
		t.Fatalf("maintainer gs review show:\n%s", out)
	}

	// The workflow change needs --allow-ci-changes; without it nothing runs.
	out, err := runGSAs(t, "bob", bob, "review", "ci", id)
	for _, want := range []string{
		"warning: this review changes the CI you are about to run\n",
		"  .github/workflows/ci.yml  +2\n",
		"gs: CI not approved\n",
		"next: gs review diff " + id + ", then gs review ci " + id + " --allow-ci-changes",
	} {
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("gs review ci without --allow-ci-changes: err %v, want %q in:\n%s", err, want, out)
		}
	}
	if n := builds(); n != 0 {
		t.Fatalf("the builder got %d build requests before the approval", n)
	}

	// eve changes ci.yml again after bob was shown it: --allow-ci-changes
	// confirms the tip gs printed, which is no longer the latest, so the
	// server refuses it and nothing runs.
	writeFile(t, eve, ".github/workflows/ci.yml", "on: push\njobs: {build: {}}\n")
	mustGSAs(t, "eve", eve, "add", ".github/workflows/ci.yml")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the workflow")
	mustGSAs(t, "eve", eve, "push")
	if out, err := runGSAs(t, "bob", bob, "review", "ci", id, "--allow-ci-changes"); err == nil || !strings.Contains(out, id+" moved to a new patchset") {
		t.Fatalf("gs review ci --allow-ci-changes after eve's push: err %v\n%s", err, out)
	}
	if n := builds(); n != 0 {
		t.Fatalf("the builder got %d build requests for a tip bob was never shown", n)
	}
	out, err = runGSAs(t, "bob", bob, "review", "ci", id)
	if err == nil || !strings.Contains(out, "warning: this review changes the CI you are about to run\n") ||
		!strings.Contains(out, "  .github/workflows/ci.yml  +2\n") || !strings.Contains(out, "gs: CI not approved\n") {
		t.Fatalf("gs review ci after eve's push: err %v\n%s", err, out)
	}

	out = mustGSAs(t, "bob", bob, "review", "ci", id, "--allow-ci-changes")
	if !strings.Contains(out, "approved CI for "+id+" at ") || !strings.Contains(out, "  webhook:test requested\n") ||
		!strings.Contains(out, "next: gs submit "+id+" once checks pass") {
		t.Fatalf("gs review ci --allow-ci-changes:\n%s", out)
	}
	waitForCondition(t, 10*time.Second, "the builder asked for a build", func() bool { return builds() == 1 })
	if out := mustGSAs(t, "bob", bob, "review", "show", id); !strings.Contains(out, "ci: approved by bob on patchset 2 (") {
		t.Fatalf("gs review show after the approval:\n%s", out)
	}
	if out := mustGSAs(t, "eve", eve, "stack"); !strings.Contains(out, "checks pending") || !strings.Contains(out, "next: wait for checks") {
		t.Fatalf("contributor gs stack after the approval:\n%s", out)
	}

	// --cancel takes the approval back.
	out = mustGSAs(t, "bob", bob, "review", "ci", id, "--cancel")
	if !strings.Contains(out, "cancelled CI for "+id+" at ") || !strings.Contains(out, ", approval withdrawn\n") ||
		!strings.Contains(out, "next: gs review ci "+id+" to approve it again") {
		t.Fatalf("gs review ci --cancel:\n%s", out)
	}
	if out := mustGSAs(t, "bob", bob, "stack"); !strings.Contains(out, "needs CI approval") {
		t.Fatalf("maintainer gs stack after the cancel:\n%s", out)
	}

	// Approved again, the builder's pass on the new request is what lets
	// the lane land.
	tip := serverReviewTip(t, repo, id)
	_, _ = runGSAs(t, "bob", bob, "review", "ci", id)
	mustGSAs(t, "bob", bob, "review", "ci", id, "--allow-ci-changes")
	waitForCondition(t, 10*time.Second, "the builder asked again", func() bool { return builds() == 2 })
	mu.Lock()
	var again plannerDelivery
	for _, d := range deliveries {
		if d.Event == "checks" {
			again = d
		}
	}
	mu.Unlock()
	if again.Target.SHA != tip {
		t.Fatalf("the second approval asked for %+v; want the lane's tip %s", again, tip)
	}
	if status, r := landAPI(t, repo, id); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land before the result = %d %+v; want checks_pending", status, r)
	}
	if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+tip+"/checks",
		map[string]string{"request": again.Request, "name": "webhook:test", "outcome": "pass"}); status != 201 {
		t.Fatalf("pass = %d %s", status, body)
	}
	if status, r := landAPI(t, repo, id); status != 200 {
		t.Fatalf("land after the builder's pass = %d %+v", status, r)
	}
}

// TestLaneLandCIFilesThroughGS drives a writer's land of a contributor's
// lane that changes CI setup files. eve's lane changes go.mod, which setup
// reads: bob's gs submit, which would start the lane's CI, prints the
// warning and the files and lands nothing, and the builder hears nothing.
// Once bob approves CI with --allow-ci-changes, the land waits on that
// run. A lane that changes Buildkite's pipeline is owner-controlled: bob's
// land is refused for an owner's LGTM before any CI starts.
func TestLaneLandCIFilesThroughGS(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	builds := 0
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d plannerDelivery
		_ = json.Unmarshal(b, &d)
		if d.Event == "checks" {
			mu.Lock()
			builds++
			mu.Unlock()
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(builder.Close)
	built := func() int {
		mu.Lock()
		defer mu.Unlock()
		return builds
	}

	repo, _ := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("webhook:test")`)})
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": builder.URL + "/build"}}, nil)

	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	lane := func(branch, path, body string) string {
		t.Helper()
		mustGSAs(t, "eve", eve, "switch", "-c", branch)
		writeFile(t, eve, path, body)
		mustGSAs(t, "eve", eve, "add", path)
		mustGSAs(t, "eve", eve, "commit", "-m", branch+": change "+path)
		mustGSAs(t, "eve", eve, "review", "create", "-t", branch+": change "+path)
		return loadManifest(t, eve).Reviews[0].ReviewID
	}
	toolID := lane("tool", "go.mod", "module x\n\ngo 1.27\n")

	bobParent := t.TempDir()
	mustGSAs(t, "bob", bobParent, "clone", repo, "bob")
	bob := filepath.Join(bobParent, "bob")
	mustGSAs(t, "bob", bob, "checkout", "@eve/tool")
	out, err := runGSAs(t, "bob", bob, "submit", toolID, "--no-wait")
	for _, want := range []string{
		"warning: this review changes the CI you are about to run\n",
		"  go.mod  +3\n",
		"gs: CI not approved; nothing landed\n",
		"next: gs review diff " + toolID + ", then gs review ci " + toolID + " --allow-ci-changes, then gs submit",
	} {
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("gs submit of a lane that changes go.mod: err %v, want %q in:\n%s", err, want, out)
		}
	}
	if n := built(); n != 0 {
		t.Fatalf("the builder got %d build requests from an unconfirmed land", n)
	}
	mustGSAs(t, "bob", bob, "review", "ci", toolID, "--allow-ci-changes")
	waitForCondition(t, 10*time.Second, "the builder asked for a build", func() bool { return built() == 1 })
	if status, r := landAPI(t, repo, toolID); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land after the approval = %d %+v; want checks_pending", status, r)
	}

	// A lane that changes the Buildkite pipeline needs an owner's LGTM.
	mustGSAs(t, "eve", eve, "switch", "main")
	pipeID := lane("pipe", ".buildkite/pipeline.yml", "steps: []\n")
	mustGSAs(t, "bob", bob, "checkout", "@eve/pipe")
	out, err = runGSAs(t, "bob", bob, "submit", pipeID, "--no-wait")
	if err == nil || !strings.Contains(out, "owners_approval_required") {
		t.Fatalf("gs submit of a lane that changes .buildkite: err %v\n%s", err, out)
	}
	if n := built(); n != 1 {
		t.Fatalf("the builder got %d build requests; want only the approved one", n)
	}
}
