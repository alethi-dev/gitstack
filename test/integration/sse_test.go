//go:build integration

package integration_test

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// sseEvent is one Server-Sent-Events frame: an event-name + data payload.
// Sufficient for SSE assertions in this suite — we don't need the id/retry
// fields the spec also allows.
type sseEvent struct {
	Name string
	Data string
}

// readSSE opens a streaming GET on gitstack-server and returns up to one
// event-frame per channel send until the context is canceled or the stream
// ends. It's the caller's responsibility to bound runtime via ctx.
//
// Each event ends with a blank line per the SSE spec; we parse frames with
// bufio.Scanner.
func readSSE(t *testing.T, ctx context.Context, urlStr string) <-chan sseEvent {
	t.Helper()
	out := make(chan sseEvent, 32)
	go func() {
		defer close(out)
		req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return
		}
		scanner := bufio.NewScanner(res.Body)
		scanner.Buffer(make([]byte, 64*1024), 1<<20)
		var ev sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if ev.Name != "" || ev.Data != "" {
					select {
					case out <- ev:
					case <-ctx.Done():
						return
					}
					ev = sseEvent{}
				}
			case strings.HasPrefix(line, "event:"):
				ev.Name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				if ev.Data != "" {
					ev.Data += "\n"
				}
				ev.Data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
	}()
	return out
}

// waitForEvent blocks until an event with the given name arrives on ch, or
// the test deadline fires. Returns the event (or fails the test).
func waitForEvent(t *testing.T, ch <-chan sseEvent, want string, timeout time.Duration) sseEvent {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("SSE stream closed before %q event arrived", want)
			}
			if ev.Name == want {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE event %q after %s", want, timeout)
		}
	}
}

// eventsURL builds the gitstack-server SSE URL for a repo ("ns/name"). extra
// is the raw query (e.g. "review=R1" or "branch=feat"). Auth is via the
// Authorization header added by readSSE, not a query param.
func eventsURL(repo, extra string) string {
	return serverURL + "/api/v1/repos/" + repo + "/events?" + extra
}

// TestSSECommentCreatedDelivered verifies that a comment posted after the SSE
// stream is opened arrives as a comment.created event. The server publishes
// to the event bus synchronously on the mutation, so delivery is prompt.
func TestSSECommentCreatedDelivered(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "a.txt", "a\n")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "review=R1"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	// Trigger a comment event from bob.
	apiPost(t, bobToken, repoBase(repo)+"/reviews/R1/submit", map[string]any{
		"ops": []map[string]any{{
			"op":     "comment_created",
			"body":   "sse-test",
			"anchor": map[string]any{"kind": "review"},
		}},
	}, nil)

	waitForEvent(t, ch, "comment.created", 4*time.Second)
}

// TestSSEReviewUpdatedOnNewPatchset verifies that a revised patchset (amend
// + push) on a subscribed review delivers a `review.updated` SSE event with
// the new patchset number.
func TestSSEReviewUpdatedOnNewPatchset(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "a.txt", "a\n")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "review=R1"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	// Amend → patchset 2.
	writeFile(t, clone, "a.txt", "a-amended\n")
	mustGS(t, clone, "add", "a.txt")
	mustGS(t, clone, "amend", "-m", "A amended")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after amend: %v\n%s", err, out)
	}

	ev := waitForEvent(t, ch, "review.updated", 4*time.Second)
	if !strings.Contains(ev.Data, "patchset") {
		t.Errorf("review.updated payload missing patchset: %s", ev.Data)
	}
}

// TestSSELGTMGivenDelivered verifies that recording an LGTM after the stream
// opens delivers a `lgtm.given` event.
func TestSSELGTMGivenDelivered(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "a.txt", "a\n")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "review=R1"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	lgtmAs(t, bobToken, repo, "R1")
	waitForEvent(t, ch, "lgtm.given", 4*time.Second)
}

// TestSSEThreadResolvedDelivered verifies that resolving a thread delivers the
// `thread.resolved` SSE event.
func TestSSEThreadResolvedDelivered(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "a.txt", "a\n")

	// bob comments first so the thread exists.
	var out aggregateBody
	apiPost(t, bobToken, repoBase(repo)+"/reviews/R1/submit", map[string]any{
		"ops": []map[string]any{{
			"op":     "comment_created",
			"body":   "please address",
			"anchor": map[string]any{"kind": "review"},
		}},
	}, &out)
	threadID := findNewComment(t, out, "", "please address")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "review=R1"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	// alice (the review author) resolves the thread.
	apiPost(t, aliceToken, repoBase(repo)+"/threads/"+threadID+"/resolve?review_id=R1", map[string]any{}, nil)
	waitForEvent(t, ch, "thread.resolved", 4*time.Second)
}

// TestSSEStackChangedOnNewReview verifies that the first manifest push
// for a branch (whose review list grows from empty to non-empty)
// delivers a `review.stack_changed` event on the branch topic.
func TestSSEStackChangedOnNewReview(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	mustGS(t, clone, "push")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "branch=feat"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	reviewCreate(t, clone, "HEAD~1..HEAD", "R1")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	waitForEvent(t, ch, "review.stack_changed", 6*time.Second)
}

// TestSSERequestReReviewDelivered verifies the `request_re_review.created`
// SSE event fires when the review author asks for a fresh look.
func TestSSERequestReReviewDelivered(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "a.txt", "a\n")

	// bob LGTMs so there's an active reviewer to ping.
	lgtmAs(t, bobToken, repo, "R1")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "review=R1"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	apiPost(t, aliceToken, repoBase(repo)+"/lgtms/request_re_review",
		map[string]any{"repo": repo, "review_id": "R1", "addressee": bobULID}, nil)
	waitForEvent(t, ch, "request_re_review.created", 4*time.Second)
}

// TestSSEBranchSubscriptionReceivesReviewEvents verifies branch-scoped
// subscribers see review.updated for reviews on that branch.
func TestSSEBranchSubscriptionReceivesReviewEvents(t *testing.T) {
	t.Parallel()
	repo, clone := newSingleReviewClone(t, "a.txt", "a\n")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ch := readSSE(t, ctx, eventsURL(repo, "branch=feat"))
	waitForEvent(t, ch, "hello", 2*time.Second)

	writeFile(t, clone, "a.txt", "a-amended\n")
	mustGS(t, clone, "add", "a.txt")
	mustGS(t, clone, "amend", "-m", "A amended")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	waitForEvent(t, ch, "review.updated", 4*time.Second)
}
