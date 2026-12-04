//go:build integration

package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestStackFixesAddRemove names an issue on a carved stack and takes it out
// again through the real CLI and server: add pushes the reference and the
// server links it, a reference with a prefix no tracker uses is refused at
// push with the stack's fixes left as they were and no recovery latched,
// and remove drops the link, so the land closes nothing it no longer names.
func TestStackFixesAddRemove(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-fixes")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "fixes later")
	created := mustGS(t, clone, "issue", "create", "-t", "Flaky login", "--repo", repo)
	if !strings.Contains(created, "I1") {
		t.Fatalf("gs issue create: %s", created)
	}

	out := mustGS(t, clone, "stack", "fixes", "add", "I1")
	if !strings.Contains(out, "fixes I1 (closes when the whole stack lands)") {
		t.Errorf("add: %s", out)
	}
	if got := issueStacks(t, clone, repo, "I1"); len(got) != 1 || got[0] != "feat-fixes open" {
		t.Errorf("I1's stacks after add = %v, want [feat-fixes open]", got)
	}
	if out := mustGS(t, clone, "stack", "fixes"); !strings.Contains(out, "fixes I1") {
		t.Errorf("gs stack fixes: %s", out)
	}

	// A prefix no tracker uses: refused, the fixes stay as they were, and
	// nothing is latched, so the next push goes through.
	out, err := runGS(clone, "stack", "fixes", "add", "X9")
	if err == nil || !strings.Contains(out, "X9: no issue tracker of this repo uses that prefix") || !strings.Contains(out, "next: gs stack fixes add <ref>") {
		t.Errorf("add X9 = %v:\n%s", err, out)
	}
	m, err := manifest.Load(clone)
	if err != nil || len(m.Fixes) != 1 || m.Fixes[0] != "I1" {
		t.Errorf("manifest fixes after the refusal = %v (%v), want [I1]", m, err)
	}
	mustGS(t, clone, "push")

	out = mustGS(t, clone, "stack", "fixes", "remove", "I1")
	if !strings.Contains(out, "fixes no issue") {
		t.Errorf("remove: %s", out)
	}
	if got := issueStacks(t, clone, repo, "I1"); len(got) != 0 {
		t.Errorf("I1's stacks after remove = %v, want none", got)
	}
	if out, err := runGS(clone, "stack", "fixes", "remove", "I1"); err == nil || !strings.Contains(out, "does not name I1") {
		t.Errorf("removing it twice = %v:\n%s", err, out)
	}

	// The land closes nothing the stack stopped naming.
	mustGS(t, clone, "submit", "R1", "--squash")
	var shown struct {
		Issue struct {
			State string `json:"state"`
		} `json:"issue"`
	}
	stdout, _, err := runGSStreams(homeDir, clone, "issue", "show", "I1", "--repo", repo, "--json")
	if err != nil || json.Unmarshal([]byte(stdout), &shown) != nil || shown.Issue.State != "open" {
		t.Errorf("I1 after the land = %q (%v), want open", stdout, err)
	}
}

// issueStacks is "<branch> <state>" for each stack that names ref, from
// gs issue show --json.
func issueStacks(t *testing.T, clone, repo, ref string) []string {
	t.Helper()
	stdout, errOut, err := runGSStreams(homeDir, clone, "issue", "show", ref, "--repo", repo, "--json")
	if err != nil {
		t.Fatalf("gs issue show %s: %v\n%s", ref, err, errOut)
	}
	var shown struct {
		Stacks []struct {
			Branch string `json:"branch"`
			State  string `json:"state"`
		} `json:"stacks"`
	}
	if err := json.Unmarshal([]byte(stdout), &shown); err != nil {
		t.Fatalf("decode gs issue show: %v\n%s", err, stdout)
	}
	out := []string{}
	for _, s := range shown.Stacks {
		out = append(out, s.Branch+" "+s.State)
	}
	return out
}
