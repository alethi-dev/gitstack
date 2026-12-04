//go:build integration

package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestIssueStart starts work on an issue through the real CLI and
// server: gs issue start makes a branch named from the issue at the
// default branch's tip, the branch's first review carries --fixes for it
// without being told, the stack names the issue, and landing the stack
// closes it. Starting it again from elsewhere switches back to the branch.
func TestIssueStart(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "issue", "create", "-t", "Refund webhook sends the wrong amount", "--repo", repo)

	// From a side branch, the issue's branch still starts at main's tip.
	mustGitIn(t, clone, "checkout", "-q", "-b", "elsewhere")
	commitNewFile(t, clone, "side.txt", "side\n", "side work")
	out := mustGS(t, clone, "issue", "start", "I1")
	if !strings.Contains(out, "started i1-refund-webhook-sends-the-wrong-amount for I1") || !strings.Contains(out, "carries --fixes I1") {
		t.Fatalf("gs issue start: %s", out)
	}
	if b := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "--abbrev-ref", "HEAD")); b != "i1-refund-webhook-sends-the-wrong-amount" {
		t.Fatalf("on branch %q", b)
	}
	if base, main := mustGitIn(t, clone, "rev-parse", "HEAD"), mustGitIn(t, clone, "rev-parse", "origin/main"); base != main {
		t.Fatalf("the branch starts at %s, not main's tip %s", base, main)
	}

	commitNewFile(t, clone, "fix.txt", "fix\n", "refund: send the refunded amount")
	out = mustGS(t, clone, "review", "create", "-t", "refund: send the refunded amount")
	if !strings.Contains(out, "fixes I1 (gs issue start)") {
		t.Errorf("review create: %s", out)
	}
	if got := issueStacks(t, clone, repo, "I1"); len(got) != 1 || got[0] != "i1-refund-webhook-sends-the-wrong-amount open" {
		t.Fatalf("I1's stacks = %v", got)
	}
	// Only the first review carries it: a second names nothing more.
	writeFile(t, clone, "more.txt", "more\n")
	mustGitIn(t, clone, "add", "more.txt")
	if out := mustGS(t, clone, "commit", "-m", "refund: test it", "--review", "-t", "refund: test it"); strings.Contains(out, "gs issue start") {
		t.Errorf("second review create: %s", out)
	}

	// Starting it again from another branch switches back, and records
	// nothing new: the stack has reviews already.
	mustGitIn(t, clone, "checkout", "-q", "elsewhere")
	out = mustGS(t, clone, "issue", "start", "I1")
	if !strings.Contains(out, "switched to i1-refund-webhook-sends-the-wrong-amount for I1") || !strings.Contains(out, "gs stack fixes add I1") {
		t.Errorf("gs issue start again: %s", out)
	}

	mustGS(t, clone, "submit", "--stack")
	waitIssueState(t, clone, repo, "I1", "closed")
}

// waitIssueState waits for ref to reach state: a stack's close is queued
// and delivered by a job.
func waitIssueState(t *testing.T, clone, repo, ref, want string) {
	t.Helper()
	var shown struct {
		Issue struct {
			State string `json:"state"`
		} `json:"issue"`
	}
	waitForCondition(t, 30*time.Second, "issue "+ref+" "+want, func() bool {
		stdout, _, err := runGSStreams(homeDir, clone, "issue", "show", ref, "--repo", repo, "--json")
		return err == nil && json.Unmarshal([]byte(stdout), &shown) == nil && shown.Issue.State == want
	})
}

// TestIssueTemplates files issues from the repo's templates through the
// real CLI and server: --template takes the file's name or the template's
// name, adds its title prefix, uses its text when -m is empty and puts on
// its labels, even for a reader, whose own labels are refused; an unknown
// template is refused.
func TestIssueTemplates(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/issue_templates/bug_report.md": "---\nname: Bug report\nabout: Something is broken\ntitle: \"Bug: \"\nlabels: bug, triage\n---\n**Steps**\n1.\n",
		".gitstack/issue_templates/feature.md":    "---\nname: Feature request\nlabels: [feature]\n---\nWhat should it do?\n",
	})
	var listed struct {
		Templates []struct {
			Slug   string   `json:"slug"`
			Name   string   `json:"name"`
			Labels []string `json:"labels"`
		} `json:"templates"`
	}
	apiGet(t, aliceToken, "/repos/"+repo+"/issues/templates", nil, &listed)
	if len(listed.Templates) != 2 || listed.Templates[0].Slug != "bug_report" || listed.Templates[0].Name != "Bug report" || len(listed.Templates[0].Labels) != 2 {
		t.Fatalf("templates = %+v", listed.Templates)
	}

	type made struct {
		Issue struct {
			Title  string `json:"title"`
			Body   string `json:"body"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
		} `json:"issue"`
	}
	show := func(ref string) made {
		t.Helper()
		stdout, errOut, err := runGSStreams(homeDir, clone, "issue", "show", ref, "--repo", repo, "--json")
		var m made
		if err != nil || json.Unmarshal([]byte(stdout), &m) != nil {
			t.Fatalf("gs issue show %s: %v\n%s%s", ref, err, stdout, errOut)
		}
		return m
	}
	labels := func(m made) string {
		var names []string
		for _, l := range m.Issue.Labels {
			names = append(names, l.Name)
		}
		return strings.Join(names, ",")
	}

	mustGS(t, clone, "issue", "create", "--template", "bug_report", "-t", "Refunds round the wrong way", "--repo", repo)
	if m := show("I1"); m.Issue.Title != "Bug: Refunds round the wrong way" || !strings.HasPrefix(m.Issue.Body, "**Steps**") || labels(m) != "bug,triage" {
		t.Errorf("I1 = %+v", m)
	}
	mustGS(t, clone, "issue", "create", "--template", "Feature request", "-t", "Export to CSV", "-m", "My own text.", "--label", "csv", "--repo", repo)
	if m := show("I2"); m.Issue.Title != "Export to CSV" || m.Issue.Body != "My own text." || labels(m) != "csv,feature" {
		t.Errorf("I2 = %+v", m)
	}
	if out, err := runGS(clone, "issue", "create", "--template", "nope", "-t", "x", "--repo", repo); err == nil || !strings.Contains(out, "no issue template nope") {
		t.Errorf("unknown template = %v:\n%s", err, out)
	}
}

// TestIssueListFilters lists issues through the real CLI: bare gs issue
// is the open issues assigned to you, and list narrows by --mine, --label,
// --assignee and --author; gs issue open prints the issue's URL.
func TestIssueListFilters(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "issue", "create", "-t", "Mine and labeled", "--label", "bug", "--assign", "alice", "--repo", repo)
	mustGS(t, clone, "issue", "create", "-t", "Bob's", "--assign", "bob", "--repo", repo)
	mustGS(t, clone, "issue", "create", "-t", "Nobody's", "--repo", repo)

	has := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("missing %q in:\n%s", w, out)
			}
		}
	}
	lacks := func(out string, not ...string) {
		t.Helper()
		for _, w := range not {
			if strings.Contains(out, w) {
				t.Errorf("unexpected %q in:\n%s", w, out)
			}
		}
	}
	out := mustGS(t, clone, "issue")
	has(out, "I1")
	lacks(out, "I2", "I3")
	out = mustGS(t, clone, "issue", "list", "--mine")
	has(out, "I1")
	lacks(out, "I2", "I3")
	out = mustGS(t, clone, "issue", "list", "--assignee", "bob")
	has(out, "I2")
	lacks(out, "I1 ", "I3")
	out = mustGS(t, clone, "issue", "list", "--assignee", "none")
	has(out, "I3")
	lacks(out, "I1 ", "I2")
	out = mustGS(t, clone, "issue", "list", "--label", "bug", "--author", "alice")
	has(out, "I1")
	lacks(out, "I2", "I3")
	out = mustGS(t, clone, "issue", "open", "I2", "--json")
	has(out, `"url":`, "/"+repo+"/issues/I2")
}

// issueEventLines is ref's history from gs issue show --json, one line
// per event: "kind actor detail".
func issueEventLines(t *testing.T, clone, repo, ref string) []string {
	t.Helper()
	stdout, errOut, err := runGSStreams(homeDir, clone, "issue", "show", ref, "--repo", repo, "--json")
	if err != nil {
		t.Fatalf("gs issue show %s: %v\n%s", ref, err, errOut)
	}
	var shown struct {
		Events []struct {
			Kind        string   `json:"kind"`
			Actor       string   `json:"actor"`
			Added       []string `json:"added"`
			Removed     []string `json:"removed"`
			From, To    string
			Reason      string   `json:"reason"`
			DuplicateOf string   `json:"duplicate_of"`
			Branch      string   `json:"branch"`
			Review      string   `json:"review"`
			Reviews     []string `json:"reviews"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(stdout), &shown); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout)
	}
	var out []string
	for _, e := range shown.Events {
		line := e.Kind + " " + e.Actor
		for _, a := range e.Added {
			line += " +" + a
		}
		for _, r := range e.Removed {
			line += " -" + r
		}
		if e.To != "" {
			line += " " + e.From + " -> " + e.To
		}
		for _, s := range []string{e.Reason, e.DuplicateOf, e.Branch, e.Review, strings.Join(e.Reviews, ",")} {
			if s != "" {
				line += " " + s
			}
		}
		out = append(out, line)
	}
	return out
}

// TestIssueEvents changes an issue every way the timeline shows through
// the real CLI and server, and reads its history back: labels, assignees,
// title, close reasons and reopens, and a stack that names it, lands and
// closes it.
func TestIssueEvents(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "issue", "create", "-t", "Login drops the token", "--label", "bug", "--repo", repo)
	mustGS(t, clone, "issue", "create", "-t", "Older report", "--repo", repo)
	mustGSAs(t, "bob", clone, "issue", "edit", "I1", "--label", "+auth", "--label", "-bug", "--assign", "+bob", "--repo", repo)
	mustGS(t, clone, "issue", "edit", "I1", "-t", "Login drops the CSRF token", "--repo", repo)
	mustGS(t, clone, "issue", "close", "I1", "--duplicate-of", "I2", "--repo", repo)
	mustGS(t, clone, "issue", "reopen", "I1", "--repo", repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "fix-login")
	commitNewFile(t, clone, "login.txt", "token\n", "login: keep the token")
	mustGS(t, clone, "review", "create", "-t", "login: keep the token", "--fixes", "I1")
	mustGS(t, clone, "submit", "--stack")
	waitIssueState(t, clone, repo, "I1", "closed")

	got := issueEventLines(t, clone, repo, "I1")
	want := []string{
		"labeled alice +bug",
		"labeled bob +auth -bug",
		"assigned bob +bob",
		"retitled alice Login drops the token -> Login drops the CSRF token",
		"closed alice duplicate I2",
		"reopened alice",
		"linked alice fix-login R1",
		"closed alice completed fix-login R1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
