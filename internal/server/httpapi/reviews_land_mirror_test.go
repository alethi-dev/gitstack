package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A commit made on GitHub's main after GitStack last pulled it (a CMS
// commit) no longer leaves the two mains apart after a land: the land goes
// on top of it, reaches GitHub before GitStack's main moves, and the
// mirror's own push of the move confirms it, so the land reports the mirror
// ok and the branch's mirror record is clean at the new tip.
func TestLandOnTopOfGitHubCommitKeepsMirrorLevel(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, _, c2 := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/main", base)
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	cms := commitFile(t, target, base, "cms.txt", "post\n")
	mustUpdateRef(t, target, "refs/heads/main", cms)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land = %d %s", res.StatusCode, raw)
	}
	var out struct {
		NewBaseSHA   string            `json:"new_base_sha"`
		GitHubMirror map[string]string `json:"github_mirror"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.GitHubMirror["state"] != "ok" {
		t.Fatalf("github_mirror = %v; want ok", out.GitHubMirror)
	}
	forge := revParse(t, bare, "refs/heads/main")
	github := revParse(t, target, "refs/heads/main")
	if forge != out.NewBaseSHA || github != forge {
		t.Fatalf("forge main %s, GitHub main %s; want both at %s", forge, github, out.NewBaseSHA)
	}
	if parent := revParse(t, bare, forge+"^"); parent != cms {
		t.Errorf("landed on %s; want on GitHub's %s", parent, cms)
	}
	rows, err := srv.repos.ListGitHubMirrorRefStatus(context.Background(), "tester", "demo")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Ref == "refs/heads/main" {
			found = true
			if r.SHA != forge || r.Error != "" {
				t.Errorf("main mirror record = %+v; want clean at %s", r, forge)
			}
		}
	}
	if !found {
		t.Error("no mirror record for main")
	}
	// The land also moved feat onto R2's restacked tip, and the mirror
	// queue pushes that move to the stand-in after the response. Wait for
	// it: a push still writing into the stand-in when the test ends races
	// its temp dir's removal.
	waitMirrorRef(t, target, "refs/heads/feat", revParse(t, bare, "refs/heads/feat"))
}

func revParse(t *testing.T, bare, rev string) string {
	t.Helper()
	out, err := newGitCmd(bare, "rev-parse", rev).Output()
	if err != nil {
		t.Fatalf("rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

// When GitHub turns the land's own push down (a protection rule, a token
// that cannot write), the land still happens on GitStack and its response
// says at once that GitHub does not have it, rather than "pending" while the
// mirror queue retries.
func TestLandReportsGitHubRefusalAtOnce(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, _, c2 := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/main", base)
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	hook := filepath.Join(target, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho protected >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land = %d %s", res.StatusCode, raw)
	}
	var out struct {
		NewBaseSHA   string            `json:"new_base_sha"`
		GitHubMirror map[string]string `json:"github_mirror"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if got := revParse(t, target, "refs/heads/main"); got != base {
		t.Errorf("GitHub main = %s; want untouched %s", got, base)
	}
	// Let the queue's next retry through, so the test does not wait out the
	// whole retry schedule on shutdown.
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if out.GitHubMirror["state"] != "failed" || !strings.Contains(out.GitHubMirror["error"], "protected") {
		t.Fatalf("github_mirror = %v; want failed with GitHub's refusal", out.GitHubMirror)
	}
	if got := revParse(t, bare, "refs/heads/main"); got != out.NewBaseSHA {
		t.Errorf("forge main = %s; want the land %s", got, out.NewBaseSHA)
	}
}
