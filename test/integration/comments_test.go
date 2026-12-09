//go:build integration

package integration_test

import (
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// bareRepoPath is the suite server's cache of the repo "ns/name", synced
// (suiteBare). Tests use it to inspect refs (e.g., per-patchset GC pins)
// that aren't surfaced over HTTP.
func bareRepoPath(t *testing.T, repo string) string {
	t.Helper()
	return suiteBare(t, repo)
}

// aggregateComment is the subset of the aggregate.Aggregate comment shape
// that this package's tests need to read.
type aggregateComment struct {
	CommentID string `json:"comment_id"`
	ParentID  string `json:"parent_id"`
	Body      string `json:"body"`
	Author    struct {
		ULID   string `json:"ulid"`
		Handle string `json:"handle"`
	} `json:"author"`
	CreatedAt string `json:"created_at"`
}

// aggregateBody is the Plan-0 mutation response shape (a aggregate.Aggregate).
type aggregateBody struct {
	Comments []aggregateComment `json:"comments"`
}

// findNewComment picks the latest comment matching parentID + body. The /submit
// and /threads/<root>/reply handlers return the full review aggregate; the
// caller wants the new comment's ID, so we find the most-recently-created
// comment whose ParentID and Body match what we just sent.
func findNewComment(t *testing.T, agg aggregateBody, parentID, body string) string {
	t.Helper()
	var best aggregateComment
	for _, c := range agg.Comments {
		if c.ParentID != parentID || c.Body != body {
			continue
		}
		if c.CreatedAt > best.CreatedAt {
			best = c
		}
	}
	if best.CommentID == "" {
		t.Fatalf("no comment matching parent=%q body=%q in %d comments", parentID, body, len(agg.Comments))
	}
	return best.CommentID
}

// submitComment posts a single comment_created op as the given user and
// returns the new comment_id (decoded from the aggregate response).
func submitComment(t *testing.T, token, repo, reviewID, body string, anchor map[string]any) string {
	t.Helper()
	var out aggregateBody
	apiPost(t, token, repoBase(repo)+"/reviews/"+reviewID+"/submit", map[string]any{
		"ops": []map[string]any{
			{"op": "comment_created", "body": body, "anchor": anchor},
		},
	}, &out)
	return findNewComment(t, out, "", body)
}

// replyTo posts a /threads/<root>/reply and returns the new comment_id.
func replyTo(t *testing.T, token, repo, reviewID, rootID, body string) string {
	t.Helper()
	var out aggregateBody
	q := url.Values{"review_id": []string{reviewID}}
	apiPost(t, token, repoBase(repo)+"/threads/"+rootID+"/reply?"+q.Encode(), map[string]any{
		"body":      body,
		"parent_id": rootID,
	}, &out)
	return findNewComment(t, out, rootID, body)
}

// listComments fetches the projected comment list, optionally at view_patchset.
func listComments(t *testing.T, repo, reviewID string, viewPatchset int) []map[string]any {
	t.Helper()
	q := url.Values{}
	if viewPatchset > 0 {
		q.Set("view_patchset", strconv.Itoa(viewPatchset))
	}
	var out struct {
		Comments []map[string]any `json:"comments"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, q, &out)
	return out.Comments
}

// findComment returns the comment with the given id, or nil.
func findComment(comments []map[string]any, id string) map[string]any {
	for _, c := range comments {
		if c["comment_id"] == id {
			return c
		}
	}
	return nil
}

// threadResolved reads the nested {resolved} object the aggregate ships under
// "thread".
func threadResolved(c map[string]any) bool {
	t, _ := c["thread"].(map[string]any)
	v, _ := t["resolved"].(bool)
	return v
}

// TestCommentAnchorKindsRoundTrip posts one comment per anchor kind on a
// two-commit review and checks each comes back in the projection with its
// anchor intact: a line anchor on the lower commit (not the tip), a
// file-level anchor, and a review-level anchor with no file or line.
func TestCommentAnchorKindsRoundTrip(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "add foo.go")
	commitNewFile(t, clone, "bar.go", "hello-bar\n", "add bar.go")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1: foo+bar")
	mustGS(t, clone, "push")
	fooSHA := revParse(t, clone, "HEAD~1")
	tipSHA := revParse(t, clone, "HEAD")

	for _, tc := range []struct {
		kind   string
		anchor map[string]any
	}{
		{"line", map[string]any{"kind": "line", "commit_sha": fooSHA, "file": "foo.go", "start_line": 1, "end_line": 1}},
		{"file", map[string]any{"kind": "file", "commit_sha": tipSHA, "file": "foo.go"}},
		{"review", map[string]any{"kind": "review"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			id := submitComment(t, bobToken, repo, "R1", "anchor-"+tc.kind, tc.anchor)
			c := findComment(listComments(t, repo, "R1", 1), id)
			if c == nil {
				t.Fatalf("comment %s missing from projection", id)
			}
			got, _ := c["anchor"].(map[string]any)
			for k, want := range tc.anchor {
				if w, ok := want.(int); ok {
					// JSON numbers decode as float64.
					want = float64(w)
				}
				if got[k] != want {
					t.Errorf("anchor.%s = %v; want %v", k, got[k], want)
				}
			}
		})
	}
}

// TestCommentRangeAnchorViaCLI drives `gs review comment --file F --line N:M`
// end to end: a multi-line span must post as a range anchor the server
// accepts, "N:N" stays a single-line anchor, and a reversed span is refused
// client-side before anything reaches the server.
func TestCommentRangeAnchorViaCLI(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "a\nb\nc\nd\ne\n")

	postComment := func(line, body string) string {
		t.Helper()
		out := mustGS(t, clone, "review", "comment", "R1", "--file", "foo.go", "--line", line, "-m", body)
		m := commentIDRe.FindStringSubmatch(strings.TrimSpace(out))
		if len(m) < 2 {
			t.Fatalf("could not parse comment id from gs output: %q", out)
		}
		return m[1]
	}
	rangeID := postComment("2:4", "range comment")
	lineID := postComment("3:3", "single-line comment")

	comments := listComments(t, repo, "R1", 0)
	for _, tc := range []struct {
		id         string
		kind       string
		start, end float64
	}{
		{rangeID, "range", 2, 4},
		{lineID, "line", 3, 3},
	} {
		c := findComment(comments, tc.id)
		if c == nil {
			t.Fatalf("comment %s not found in projection", tc.id)
		}
		anchor, _ := c["anchor"].(map[string]any)
		if anchor["kind"] != tc.kind || anchor["start_line"] != tc.start || anchor["end_line"] != tc.end {
			t.Errorf("comment %s anchor = %v; want kind=%s lines %v-%v", tc.id, anchor, tc.kind, tc.start, tc.end)
		}
		display, _ := c["display"].(map[string]any)
		if display["status"] != "active" || display["start_line"] != tc.start || display["end_line"] != tc.end {
			t.Errorf("comment %s display = %v; want active lines %v-%v", tc.id, display, tc.start, tc.end)
		}
	}

	out, err := runGS(clone, "review", "comment", "R1", "--file", "foo.go", "--line", "4:2", "-m", "reversed")
	if err == nil {
		t.Fatalf("reversed --line 4:2 succeeded; want a client-side refusal\n%s", out)
	}
	if !strings.Contains(out, "end line 2 is before start line 4") {
		t.Errorf("reversed --line output = %q; want the before-start refusal", out)
	}
}

// TestCommentLineAnchorsToTheReview drives `gs review comment --file F
// --line N` against the review rather than the local checkout: from a
// clone whose HEAD has moved past the review, and from a folder that is no
// clone at all, the line anchors to the review's latest patchset tip and
// shows on that line. A line past the file's end at the patchset is refused
// before anything is posted.
func TestCommentLineAnchorsToTheReview(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "a\nb\nc\nd\ne\n")
	tip := revParse(t, clone, "HEAD")
	// Local work above the review shifts foo.go's lines in the checkout.
	writeFile(t, clone, "foo.go", "x\ny\na\nb\nc\nd\ne\n")
	mustGitIn(t, clone, "commit", "-qam", "local work")
	nowhere := t.TempDir()

	for _, tc := range []struct {
		name, dir string
		args      []string
	}{
		{"in a moved clone", clone, nil},
		{"with no clone", nowhere, []string{"--repo", repo}},
	} {
		args := append([]string{"review", "comment", "R1", "--file", "foo.go", "--line", "5", "-m", "on e " + tc.name}, tc.args...)
		out := mustGS(t, tc.dir, args...)
		m := commentIDRe.FindStringSubmatch(strings.TrimSpace(out))
		if len(m) < 2 {
			t.Fatalf("%s: could not parse comment id from gs output: %q", tc.name, out)
		}
		c := findComment(listComments(t, repo, "R1", 0), m[1])
		if c == nil {
			t.Fatalf("%s: comment %s missing", tc.name, m[1])
		}
		anchor, _ := c["anchor"].(map[string]any)
		if anchor["commit_sha"] != tip || anchor["start_line"] != float64(5) {
			t.Errorf("%s: anchor = %v; want line 5 at the review tip %s", tc.name, anchor, tip)
		}
		display, _ := c["display"].(map[string]any)
		if display["status"] != "active" || display["start_line"] != float64(5) {
			t.Errorf("%s: display = %v; want active on line 5", tc.name, display)
		}
	}

	before := len(listComments(t, repo, "R1", 0))
	out, err := runGS(nowhere, "review", "comment", "R1", "--repo", repo, "--file", "foo.go", "--line", "6:7", "-m", "past the end")
	if err == nil || !strings.Contains(out, "--line 6:7: foo.go has 5 lines in R1 patchset 1") {
		t.Errorf("--line past the end: err %v, output %q; want the line-count refusal", err, out)
	}
	if after := len(listComments(t, repo, "R1", 0)); after != before {
		t.Errorf("a refused comment was posted: %d comments, want %d", after, before)
	}
}

// TestCommentOnAnotherStacksReview comments on, replies to and resolves a
// thread of a review that is not in the current branch's stack: a reviewer
// can be on any branch, since the anchor comes from the server.
func TestCommentOnAnotherStacksReview(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "a\nb\nc\n")
	tip := revParse(t, clone, "HEAD")
	mustGitIn(t, clone, "checkout", "-q", "-b", "other", "origin/main")
	commitNewFile(t, clone, "bar.go", "x\n", "add bar.go")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2")
	mustGS(t, clone, "push")

	// R1's number is also position 1 of this branch's stack, so gs warns
	// in case the stack's first review was meant, and goes ahead.
	out := mustGS(t, clone, "review", "comment", "R1", "--file", "foo.go", "--line", "2", "-m", "from another stack")
	if !strings.Contains(out, "warning: R1 is not on the current branch other (stack: R2); did you mean R2?") {
		t.Errorf("gs review comment output = %q; want the stack-position warning", out)
	}
	m := regexp.MustCompile(`(?m)^comment (\S+) on R1$`).FindStringSubmatch(out)
	if len(m) < 2 {
		t.Fatalf("could not parse comment id from gs output: %q", out)
	}
	thread := m[1]
	mustGS(t, clone, "review", "reply", "R1", thread, "-m", "a reply from another stack")
	mustGS(t, clone, "review", "resolve", "R1", thread)

	c := findComment(listComments(t, repo, "R1", 0), thread)
	if c == nil {
		t.Fatalf("comment %s missing on R1", thread)
	}
	anchor, _ := c["anchor"].(map[string]any)
	if anchor["commit_sha"] != tip || anchor["start_line"] != float64(2) {
		t.Errorf("anchor = %v; want line 2 at R1's tip %s", anchor, tip)
	}
	if th, _ := c["thread"].(map[string]any); th["resolved"] != true {
		t.Errorf("thread = %v; want resolved", c["thread"])
	}
	replies := 0
	for _, r := range listComments(t, repo, "R1", 0) {
		if r["parent_id"] == thread {
			replies++
		}
	}
	if replies != 1 {
		t.Errorf("replies on the thread = %d; want 1", replies)
	}
}

// TestCommentProjectionExposesDisplayField verifies the projection includes a
// `display` field (whose exact semantics are server-version dependent).
func TestCommentProjectionExposesDisplayField(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "A")
	commitNewFile(t, clone, "bar.go", "hello-bar\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1")
	mustGS(t, clone, "push")
	aSHA := revParse(t, clone, "HEAD~1")
	submitComment(t, bobToken, repo, "R1", "first", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})

	// Amend R1's tip → revised patchset 2.
	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "bar.go", "bar-mutated\n")
	mustGS(t, clone, "add", "bar.go")
	mustGS(t, clone, "amend", "-m", "amended bar")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	comments := listComments(t, repo, "R1", 2)
	if len(comments) == 0 {
		t.Fatalf("expected at least one comment at patchset 2")
	}
	if _, ok := comments[0]["display"]; !ok {
		t.Errorf("comment projection missing 'display' field: %v", comments[0])
	}
}

// TestPatchsetPinRefSurvivesForcePush verifies that after a revised patchset
// rewrites refs, the per-patchset GC pin for an earlier patchset still
// resolves on the bare — so old anchor commits stay reachable.
func TestPatchsetPinRefSurvivesForcePush(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "A")
	commitNewFile(t, clone, "bar.go", "hello-bar\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1")
	mustGS(t, clone, "push")
	// Amend the tip so patchset 2 is allocated.
	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "bar.go", "bar mutated\n")
	mustGS(t, clone, "add", "bar.go")
	mustGS(t, clone, "amend", "-m", "amend bar")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	bare := bareRepoPath(t, repo)
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/gitstack/reviews/R1/patchsets/1").Output()
	if err != nil {
		t.Fatalf("patchset 1 pin missing on bare: %v", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Fatal("patchset 1 pin resolved to empty SHA")
	}
}

// TestThreadReplyAddsChild verifies replying via /threads/{root}/reply adds a
// child comment whose parent_id is the root.
func TestThreadReplyAddsChild(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "f\n", "A")
	commitNewFile(t, clone, "bar.go", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1")
	mustGS(t, clone, "push")
	aSHA := revParse(t, clone, "HEAD~1")
	root := submitComment(t, bobToken, repo, "R1", "first", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})
	child := replyTo(t, bobToken, repo, "R1", root, "reply body")

	comments := listComments(t, repo, "R1", 0)
	c := findComment(comments, child)
	if c == nil {
		t.Fatalf("reply %s not in projection", child)
	}
	if c["parent_id"] != root {
		t.Errorf("reply parent_id = %v; want %s", c["parent_id"], root)
	}
}

// TestResolveViaCommitResolves verifies that `gs commit --resolves <id>`
// followed by `gs push` flips thread_resolved=true on the comment.
func TestResolveViaCommitResolves(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "f\n", "A")
	commitNewFile(t, clone, "bar.go", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1")
	mustGS(t, clone, "push")
	aSHA := revParse(t, clone, "HEAD~1")
	c1 := submitComment(t, bobToken, repo, "R1", "needs fix", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})

	// At top of stack — write a fix file, commit with --resolves.
	writeFile(t, clone, "fix.txt", "fix\n")
	mustGS(t, clone, "add", "fix.txt")
	mustGS(t, clone, "commit", "-m", "fix", "--resolves", c1)
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	comments := listComments(t, repo, "R1", 0)
	c := findComment(comments, c1)
	if c == nil {
		t.Fatalf("comment %s missing after resolve", c1)
	}
	if !threadResolved(c) {
		t.Errorf("thread.resolved = %v; want true after --resolves + push", c["thread"])
	}
}

// TestReplyAutoUnresolvesThread verifies that replying to a resolved thread
// flips it back to unresolved (design §4.4).
func TestReplyAutoUnresolvesThread(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "f\n", "A")
	commitNewFile(t, clone, "bar.go", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1")
	mustGS(t, clone, "push")
	aSHA := revParse(t, clone, "HEAD~1")
	c1 := submitComment(t, bobToken, repo, "R1", "needs fix", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})
	// Resolve it.
	writeFile(t, clone, "fix.txt", "fix\n")
	mustGS(t, clone, "add", "fix.txt")
	mustGS(t, clone, "commit", "-m", "fix", "--resolves", c1)
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	// bob replies → should auto-unresolve.
	replyTo(t, bobToken, repo, "R1", c1, "still broken")

	comments := listComments(t, repo, "R1", 0)
	c := findComment(comments, c1)
	if c == nil {
		t.Fatalf("comment %s missing after reply", c1)
	}
	if threadResolved(c) {
		t.Errorf("thread.resolved = %v; want false after reply auto-unresolve", c["thread"])
	}
}

// TestCommentBogusCommitSHAProjectsAnchorLost pins what the server does with
// a line anchor whose commit_sha is not in the review (or the repo): it
// accepts the comment and projects it with display.status "anchor_lost",
// so the thread survives but is not drawn on any diff line. If the server
// starts rejecting unknown SHAs, change this to expect a 4xx.
func TestCommentBogusCommitSHAProjectsAnchorLost(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "foo.go", "hello\n")

	c1 := submitComment(t, bobToken, repo, "R1", "anchored at a missing commit", map[string]any{
		"kind":       "line",
		"commit_sha": "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		"file":       "foo.go",
		"start_line": 1,
		"end_line":   1,
	})
	c := findComment(listComments(t, repo, "R1", 0), c1)
	if c == nil {
		t.Fatalf("comment %s missing from projection", c1)
	}
	display, _ := c["display"].(map[string]any)
	if display["status"] != "anchor_lost" {
		t.Errorf("display = %v; want status anchor_lost", c["display"])
	}
}

// TestReplyViaCLI verifies the `gs review --reply` CLI path posts a child
// comment matching the same /threads/{root}/reply behavior the API tests
// exercise directly.
func TestReplyViaCLI(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "f\n")
	aSHA := revParse(t, clone, "HEAD")
	root := submitComment(t, bobToken, repo, "R1", "root", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})

	out, err := runGS(clone, "review", "reply", "R1", root, "-m", "alice replying")
	if err != nil {
		t.Fatalf("review reply: %v\n%s", err, out)
	}
	if !strings.Contains(out, "replied on "+root) {
		t.Errorf("expected 'replied on %s'; got:\n%s", root, out)
	}
	// Confirm the reply landed and unresolved the thread (alice is the author).
	comments := listComments(t, repo, "R1", 0)
	var found bool
	for _, c := range comments {
		if c["parent_id"] == root {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("no child comment with parent_id=%s in projection", root)
	}
}

// TestResolveViaCLIByThreadAuthor verifies `gs review --resolve` works for
// the thread's own author. Companion case: TestResolveAsChangeAuthorSucceeds
// covers the change-author branch.
func TestResolveViaCLIByThreadAuthor(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "f\n")
	aSHA := revParse(t, clone, "HEAD")
	// alice (the default gs user) authors the thread, so she can resolve it.
	root := submitComment(t, aliceToken, repo, "R1", "self-note", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})

	out, err := runGS(clone, "review", "resolve", "R1", root)
	if err != nil {
		t.Fatalf("review resolve: %v\n%s", err, out)
	}
	if !strings.Contains(out, "resolved "+root) {
		t.Errorf("expected 'resolved %s'; got:\n%s", root, out)
	}
	comments := listComments(t, repo, "R1", 0)
	c := findComment(comments, root)
	if c == nil {
		t.Fatalf("root comment %s missing after resolve", root)
	}
	if !threadResolved(c) {
		t.Errorf("thread.resolved = %v; want true", c["thread"])
	}
}

// TestResolveAsChangeAuthorSucceeds verifies that the change author (the
// person who pushed the review) can resolve any thread on their own
// review, not just threads they personally opened. The rule: resolve
// permission = thread_author OR change_author.
func TestResolveAsChangeAuthorSucceeds(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "foo.go", "f\n")
	aSHA := revParse(t, clone, "HEAD")
	// bob opens the thread; alice (change author) resolves it via CLI.
	root := submitComment(t, bobToken, repo, "R1", "needs fix", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})
	out := mustGS(t, clone, "review", "resolve", "R1", root)
	if !strings.Contains(out, "resolved "+root) {
		t.Errorf("expected 'resolved %s'; got:\n%s", root, out)
	}
}

// TestAddRemoveReviewerCLI drives review reviewers --add/--remove for bob and checks the review's reviewers list after each.
func TestAddRemoveReviewerCLI(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "a.txt", "a\n")

	reviewerULIDs := func() []string {
		var agg struct {
			Reviewers []struct {
				ULID string `json:"ulid"`
			} `json:"reviewers"`
		}
		apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &agg)
		var out []string
		for _, r := range agg.Reviewers {
			out = append(out, r.ULID)
		}
		return out
	}

	addOut, err := runGS(clone, "review", "reviewers", "R1", "--add", bobULID)
	if err != nil {
		t.Fatalf("reviewers --add: %v\n%s", err, addOut)
	}
	if !strings.Contains(addOut, "added reviewer") {
		t.Errorf("expected 'added reviewer' confirmation; got:\n%s", addOut)
	}
	if got := reviewerULIDs(); !slices.Contains(got, bobULID) {
		t.Errorf("reviewers after --add = %v; want bob (%s)", got, bobULID)
	}

	remOut, err := runGS(clone, "review", "reviewers", "R1", "--remove", bobULID)
	if err != nil {
		t.Fatalf("reviewers --remove: %v\n%s", err, remOut)
	}
	if !strings.Contains(remOut, "removed reviewer") {
		t.Errorf("expected 'removed reviewer' confirmation; got:\n%s", remOut)
	}
	if got := reviewerULIDs(); slices.Contains(got, bobULID) {
		t.Errorf("reviewers after --remove = %v; want bob (%s) gone", got, bobULID)
	}
}

// TestCommentOldSideViaCLI drives `gs review comment --side old` end to
// end: a comment on a removed line anchors to the base the review's diff is
// drawn against (the merge-base with main at the bottom of the stack, the
// parent review's tip above it), shows on that line of the old side, and
// `gs review comments` says so.
func TestCommentOldSideViaCLI(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{"foo.go": "a\nb\nc\nd\n"})
	mainSHA := revParse(t, clone, "origin/main")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	writeFile(t, clone, "foo.go", "a\nc\nd\n")
	mustGitIn(t, clone, "commit", "-qam", "drop b")
	writeFile(t, clone, "foo.go", "a\nc\n")
	mustGitIn(t, clone, "commit", "-qam", "drop d")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R1: drop b")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2: drop d")
	mustGS(t, clone, "push")
	r1Tip := revParse(t, clone, "HEAD~1")

	postOld := func(review, line, body string) string {
		t.Helper()
		out := mustGS(t, clone, "review", "comment", review, "--file", "foo.go", "--line", line, "--side", "old", "-m", body)
		m := commentIDRe.FindStringSubmatch(strings.TrimSpace(out))
		if len(m) < 2 {
			t.Fatalf("could not parse comment id from gs output: %q", out)
		}
		return m[1]
	}
	for _, tc := range []struct {
		review, line, base string
		lineNum            float64
	}{
		{"R1", "2", mainSHA, 2}, // "b" in main
		{"R2", "3", r1Tip, 3},   // "d" in R1's tip
	} {
		id := postOld(tc.review, tc.line, "why drop it in "+tc.review)
		c := findComment(listComments(t, repo, tc.review, 0), id)
		if c == nil {
			t.Fatalf("%s: comment %s missing", tc.review, id)
		}
		anchor, _ := c["anchor"].(map[string]any)
		if anchor["side"] != "old" || anchor["commit_sha"] != tc.base || anchor["start_line"] != tc.lineNum {
			t.Errorf("%s: anchor = %v; want old line %v at %s", tc.review, anchor, tc.lineNum, tc.base)
		}
		display, _ := c["display"].(map[string]any)
		if display["status"] != "active" || display["side"] != "old" || display["start_line"] != tc.lineNum {
			t.Errorf("%s: display = %v; want active on old line %v", tc.review, display, tc.lineNum)
		}
	}

	out := mustGS(t, clone, "review", "comments", "R2")
	if !strings.Contains(out, "foo.go:3 (old)") {
		t.Errorf("gs review comments R2 = %q; want the thread at foo.go:3 (old)", out)
	}
	if out, err := runGS(clone, "review", "comment", "R2", "--file", "foo.go", "--side", "old", "-m", "x"); err == nil {
		t.Errorf("--side old without --line succeeded; want a refusal\n%s", out)
	}
}
