package server_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestHandleCommitDetailPage(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	target := shas[1] // "commit 2"

	res, body := historyGet(t, client, hs.URL+"/tester/demo/commit/"+target)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status: want 200, got %d", res.StatusCode)
	}
	// Full message subject is rendered.
	if !strings.Contains(body, "commit 2") {
		t.Fatalf("body missing commit subject 'commit 2'")
	}
	// The diff is rendered via the shared diff-viewer widget, lazy-loading hunks
	// from the per-commit diff API.
	if !strings.Contains(body, `data-testid="commit-diff"`) {
		t.Fatalf("body missing commit-diff slot")
	}
	if !strings.Contains(body, `data-widget="diff-viewer"`) {
		t.Fatalf("body missing diff-viewer widget mount")
	}
	if !strings.Contains(body, "/api/v1/repos/tester/demo/commit/"+target+"/diff") {
		t.Fatalf("body missing per-commit diff URL")
	}
	// Nav uses pill buttons, not ASCII arrows.
	if strings.Contains(body, "→") || strings.Contains(body, "←") {
		t.Fatalf("commit detail nav still contains ASCII arrows")
	}
}

func TestHandleCommitDetailUnknownSHA(t *testing.T) {
	t.Parallel()
	hs, client, _ := newHistoryServer(t, 1)
	res, _ := historyGet(t, client, hs.URL+"/tester/demo/commit/deadbeefdeadbeefdeadbeefdeadbeefdeadbeef")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown sha: want 404, got %d", res.StatusCode)
	}
}

// TestHandleCommitDetailHistoryNav pins the banner's History link and the
// newer/older steps along main's first-parent history, dimmed at the ends.
func TestHandleCommitDetailHistoryNav(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)

	_, body := historyGet(t, client, hs.URL+"/tester/demo/commit/"+shas[1])
	for _, want := range []string{
		`href="/tester/demo/history/commits">History</a>`,
		`data-testid="commit-nav"`,
		`href="/tester/demo/commit/` + shas[2] + `" title="Newer commit on the default branch" data-testid="commit-newer"`,
		`href="/tester/demo/commit/` + shas[0] + `" title="Older commit on the default branch" data-testid="commit-older"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("middle commit: missing %q", want)
		}
	}
	if strings.Contains(body, `data-testid="commit-landed"`) {
		t.Errorf("middle commit: no review landed it, but the landed line rendered")
	}

	_, body = historyGet(t, client, hs.URL+"/tester/demo/commit/"+shas[2])
	if !strings.Contains(body, `title="The newest commit on the default branch"`) || strings.Contains(body, `data-testid="commit-newer"`) {
		t.Errorf("tip commit: newer should render dimmed, not as a link")
	}
	_, body = historyGet(t, client, hs.URL+"/tester/demo/commit/"+shas[0])
	if !strings.Contains(body, `title="The first commit on the default branch"`) || strings.Contains(body, `data-testid="commit-older"`) {
		t.Errorf("root commit: older should render dimmed, not as a link")
	}
}

// TestHandleCommitDetailLandedVia pins the "Landed via" line on a landed
// review's landed commit. The fixture's R1 predates landed_by, so the line
// says when it landed but not by whom.
func TestHandleCommitDetailLandedVia(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 2)
	_, body := historyGet(t, client, hs.URL+"/tester/demo/commit/"+shas[1])
	for _, want := range []string{
		`data-testid="commit-landed"`,
		`Landed via`,
		`href="/tester/demo/reviews/R1">R1</a>`,
		`>feature</span>`,
		`<time datetime="2026-05-21T09:30:00Z"`,
		`data-history-stamp>May 21 09:30</time>`,
		`data-testid="commit-landed-review">Open review</a>`,
		`href="/tester/demo/history?day=2026-05-21T00%3A00%3A00Z#R1" hx-boost="false" data-testid="commit-landed-history">See in history</a>`,
		`/static/history.js`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	line := body[strings.Index(body, `data-testid="commit-landed"`):]
	line = line[:strings.Index(line, `data-testid="commit-landed-review"`)]
	// No approvals for a legacy land.
	if strings.Contains(line, "approved by") {
		t.Errorf("landed line has approvals:\n%s", line)
	}
}

// A commit in the middle of a rebase land shows "Landed via" its review, as
// the landed tip does; the commit below the land shows none.
func TestHandleCommitDetailLandedViaRebaseMiddle(t *testing.T) {
	t.Parallel()
	hs, client, shas := newRebaseLandedHistoryServer(t)
	for _, sha := range []string{shas[1], shas[2], shas[3]} {
		_, body := historyGet(t, client, hs.URL+"/tester/demo/commit/"+sha)
		if !strings.Contains(body, `data-testid="commit-landed"`) || !strings.Contains(body, `href="/tester/demo/reviews/R1">R1</a>`) {
			t.Errorf("commit %s: missing the Landed via R1 line", sha)
		}
	}
	_, body := historyGet(t, client, hs.URL+"/tester/demo/commit/"+shas[0])
	if strings.Contains(body, `data-testid="commit-landed"`) {
		t.Errorf("the commit below the land shows a Landed via line")
	}
}
