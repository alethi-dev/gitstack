package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/automerge"
)

// A pull request's review (gh-pr/<n>) never lands natively or by
// automerge: its head is an outsider's code that GitHub moves, and the
// pull request merges through POST .../pr/merge.

// Automerge never arms on a pull request's review: it would land whatever
// the pull request's author pushes next.
func TestPRAutomergeRefused(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	l.srv.WithAutomerge(automerge.NewStore(l.db))
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/automerge",
		map[string]any{"enabled": true, "expected_tips": map[string]string{"R1": l.c1}})
	if status != 409 || outErrCode(out) != "pr_automerge" {
		t.Fatalf("automerge on a pull request's review = %d %v; want 409 pr_automerge", status, out)
	}
	if on, _ := l.srv.automerge.Enabled(context.Background(), "tester", "demo", "gh-pr/7"); on {
		t.Fatal("automerge was turned on")
	}
	// Turning it off stays allowed.
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/automerge", map[string]any{"enabled": false}); status != 200 {
		t.Fatalf("automerge off = %d %v; want 200", status, out)
	}
}

// A pull request's review never lands natively, by review or by stack,
// even for an owner skipping checks: it merges on GitHub through Merge PR.
func TestPRNativeLandRefused(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	mustUpdateRef(t, l.bare, "refs/heads/main", commitChecksPolicy(t, l.bare, l.base, `["buildkite:api"]`))
	l.connect(t)
	for name, req := range map[string]struct {
		path string
		body map[string]any
	}{
		"review":      {"/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{}},
		"skip checks": {"/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{"skip_checks": true}},
		"stack":       {"/api/v1/repos/tester/demo/reviews/land_stack", map[string]any{"branch": "gh-pr/7"}},
	} {
		status, out := l.do(t, "POST", "test-token", req.path, req.body)
		if status != 409 || outErrCode(out) != "pr_land" {
			t.Fatalf("%s land of a pull request's review = %d %v; want 409 pr_land", name, status, out)
		}
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("builds = %d; want none", n)
	}
}
