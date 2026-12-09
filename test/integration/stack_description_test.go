//go:build integration

package integration_test

import (
	"net/url"
	"strings"
	"testing"
)

// TestStackDescriptionLifecycle exercises stack descriptions end to end
// through the real CLI + server: set a stack-level description, see it in
// `gs stack`, restructure the stack (split), confirm the description is
// untouched, then clear it.
func TestStackDescriptionLifecycle(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1 = A-B")
	mustGS(t, clone, "push")

	// Set the description via the CLI.
	out := mustGS(t, clone, "stack", "describe", "-m", "Feature stack: A then B, lands bottom-up.")
	if !strings.Contains(out, "set stack description for feat") {
		t.Errorf("expected confirmation; got:\n%s", out)
	}

	// `gs stack` shows it above the reviews.
	out = mustGS(t, clone, "stack")
	if !strings.Contains(out, "Feature stack: A then B, lands bottom-up.") {
		t.Errorf("expected description in gs stack output; got:\n%s", out)
	}

	// Restructure: split R1 and push the reshaped manifest. The description
	// is keyed by branch, not by any review, so both the split and the
	// manifest push must leave it unchanged.
	aSHA := revParse(t, clone, "HEAD~1")
	mustGS(t, clone, "review", "split", "R1", "--at", aSHA)
	out = mustGS(t, clone, "stack")
	if !strings.Contains(out, "Feature stack: A then B, lands bottom-up.") {
		t.Errorf("description lost after split; got:\n%s", out)
	}
	mustGS(t, clone, "push")
	out = mustGS(t, clone, "stack")
	if !strings.Contains(out, "Feature stack: A then B, lands bottom-up.") {
		t.Errorf("description lost after manifest push; got:\n%s", out)
	}
	if !strings.Contains(out, "R2") {
		t.Errorf("expected R2 after split + push; got:\n%s", out)
	}

	// Clear it.
	out = mustGS(t, clone, "stack", "describe", "--clear")
	if !strings.Contains(out, "cleared stack description for feat") {
		t.Errorf("expected clear confirmation; got:\n%s", out)
	}
	out = mustGS(t, clone, "stack")
	if strings.Contains(out, "Feature stack: A then B, lands bottom-up.") {
		t.Errorf("description still shown after clear; got:\n%s", out)
	}
}

// TestStackDescriptionRetiredOnStackClose covers retire-on-stack-close end
// to end through the real wiring: land the stack, run gs cleanup (whose
// remote branch delete goes through the server's post-receive hook, which
// retires the description), then recreate a stack on the same branch name
// and assert the old description does not silently attach to it. The
// description is read over the API, as gs reads it, wherever the server
// keeps it.
func TestStackDescriptionRetiredOnStackClose(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	const branch = "feat"
	mustGitIn(t, clone, "checkout", "-q", "-b", branch)
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "close-target")
	mustGS(t, clone, "push")

	const stale = "Original stack: retire me on close."
	mustGS(t, clone, "stack", "describe", "-m", stale)

	if got := stackDescription(t, repo, branch); got != stale {
		t.Fatalf("description before close = %q; want %q", got, stale)
	}

	// Land the stack and retire the branch.
	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1"); err != nil {
		t.Fatalf("submit: %v\n%s", err, out)
	}
	mustGS(t, clone, "cleanup")

	// A new stack reusing the branch name starts clean: a description the
	// close left behind would attach to the branch again.
	mustGS(t, clone, "switch", "-c", branch)
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	if got := stackDescription(t, repo, branch); got != "" {
		t.Fatalf("description survived stack close: %q", got)
	}
	reviewCreate(t, clone, "HEAD~1..HEAD", "reused-branch review")
	mustGS(t, clone, "push")
	out := mustGS(t, clone, "stack")
	if strings.Contains(out, stale) {
		t.Errorf("stale description attached to recreated branch; got:\n%s", out)
	}
}

// TestStackDescribeRequiresText pins the non-TTY contract: without -m (and
// without --clear) the command fails with a usage error instead of silently
// clearing the description.
func TestStackDescribeRequiresText(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	mustGS(t, clone, "push")

	out, err := runGS(clone, "stack", "describe")
	if err == nil {
		t.Fatalf("expected error without -m; got success:\n%s", out)
	}
	if !strings.Contains(out, "description required") {
		t.Errorf("expected 'description required' in error; got:\n%s", out)
	}

	// --clear with -m is a conflict: silently discarding the message would
	// surprise; the command must refuse instead.
	out, err = runGS(clone, "stack", "describe", "--clear", "-m", "text")
	if err == nil {
		t.Fatalf("expected error for --clear with -m; got success:\n%s", out)
	}
	if !strings.Contains(out, "--clear conflicts") {
		t.Errorf("expected conflict error; got:\n%s", out)
	}
}

// stackDescription is branch's stack description in repo, read over the
// API as gs reads it (the branch manifest endpoint carries it).
func stackDescription(t *testing.T, repo, branch string) string {
	t.Helper()
	var out struct {
		Description string `json:"description"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/branches/"+url.PathEscape(branch)+"/manifest", nil, &out)
	return out.Description
}
