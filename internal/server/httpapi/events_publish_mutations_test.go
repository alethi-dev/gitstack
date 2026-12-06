package httpapi

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// These tests pin that every review-mutating handler fans out an SSE event,
// so review pages (and other tabs / observers) can revalidate instead of
// staying stale until reload (issue #126).

// awaitEvent reads sub until an event named name arrives, failing the test
// after a short deadline. Publishes are synchronous onto the subscription's
// buffered channel, so by the time the HTTP response has been read the event
// is already queued; the deadline only guards against a missing publish.
func awaitEvent(t *testing.T, sub *events.Subscription, name string) map[string]any {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-sub.Ch():
			if !ok {
				t.Fatalf("subscription closed while waiting for %q", name)
			}
			if ev.Name != name {
				continue
			}
			var payload map[string]any
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				t.Fatalf("unmarshal %q payload: %v", name, err)
			}
			return payload
		case <-deadline:
			t.Fatalf("no %q event published", name)
		}
	}
}

func authedDelete(t *testing.T, url string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("DELETE", url, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReviewsCreatePublishesStackChanged(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if err := writeBareBranch(bare, "feature"); err != nil {
		t.Fatal(err)
	}
	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feature"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews", `{"branch":"feature","title":"hello"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload := awaitEvent(t, sub, "review.stack_changed")
	if payload["review_id"] != "R1" || payload["branch"] != "feature" {
		t.Errorf("payload = %v", payload)
	}
}

func TestReviewsRetitlePublishesRetitled(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})
	// Subscribe on the branch topic: retitle should reach branch subscribers
	// too (the review page listens on both).
	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/retitle", `{"new_title":"renamed"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload := awaitEvent(t, sub, "review.retitled")
	if payload["review_id"] != "R1" || payload["title"] != "renamed" {
		t.Errorf("payload = %v", payload)
	}
}

func TestReviewsSplitPublishesStackChanged(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c2,
			CommitSHAs: []string{c1, c2},
		}},
	})
	// Seeding R1 directly bypasses the ID allocator; keep it past 1 so the
	// split's allocation doesn't collide with the seeded review.
	sub := srv.bus.Subscribe(events.ReviewTopic(repotest.ID("tester", "demo"), "R1"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/split",
		`{"at_commit_sha":"`+c1+`","new_title":"upper half"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload := awaitEvent(t, sub, "review.stack_changed")
	if payload["review_id"] != "R1" || payload["new_review_id"] != "R2" || payload["branch"] != "feat" {
		t.Errorf("payload = %v", payload)
	}
}

func TestReviewsMergeAdjacentPublishesEvents(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	for i, id := range []string{"R1", "R2"} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: i + 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
		})
	}
	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/merge_adjacent",
		`{"lower_review_id":"R1","upper_review_id":"R2"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	abandoned := awaitEvent(t, sub, "review.abandoned")
	if abandoned["review_id"] != "R2" {
		t.Errorf("abandoned payload = %v", abandoned)
	}
	changed := awaitEvent(t, sub, "review.stack_changed")
	if changed["review_id"] != "R1" || changed["branch"] != "feat" {
		t.Errorf("stack_changed payload = %v", changed)
	}
}

func TestReviewsReorderPublishesStackChanged(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c2}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	branchSub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer branchSub.Close()
	reviewSub := srv.bus.Subscribe(events.ReviewTopic(repotest.ID("tester", "demo"), "R1"))
	defer reviewSub.Close()
	repoSub := srv.bus.Subscribe(events.RepoTopic(repotest.ID("tester", "demo")))
	defer repoSub.Close()

	// New order: R2 (tip c1) below R1 (tip c2); c1 is an ancestor of c2.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder",
		`{"branch":"feat","order":["R2","R1"]}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload := awaitEvent(t, branchSub, "review.stack_changed")
	if payload["branch"] != "feat" {
		t.Errorf("branch payload = %v", payload)
	}
	// Every review topic in the new order hears it too, so open review pages
	// subscribed only to their own review revalidate.
	awaitEvent(t, reviewSub, "review.stack_changed")
	// The repo topic too, for the stacks list page.
	awaitEvent(t, repoSub, "review.stack_changed")
}

func TestReviewsAddRemoveReviewerPublishes(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})
	reviewer, _ := ulid.New()
	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers",
		`{"reviewer_ulid":"`+reviewer+`"}`)
	if res.StatusCode != 200 {
		t.Fatalf("add status %d", res.StatusCode)
	}
	added := awaitEvent(t, sub, "reviewer.added")
	if added["review_id"] != "R1" || added["reviewer"] != reviewer {
		t.Errorf("added payload = %v", added)
	}

	res = authedDelete(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers/"+reviewer)
	if res.StatusCode != 200 {
		t.Fatalf("remove status %d", res.StatusCode)
	}
	removed := awaitEvent(t, sub, "reviewer.removed")
	if removed["review_id"] != "R1" || removed["reviewer"] != reviewer {
		t.Errorf("removed payload = %v", removed)
	}
}

func TestAutomergeTogglePublishesChanged(t *testing.T) {
	t.Parallel()
	ts, srv, _, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer sub.Close()

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/automerge", `{"enabled":true}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload := awaitEvent(t, sub, "automerge.changed")
	if payload["review_id"] != "R1" || payload["branch"] != "feat" || payload["enabled"] != true {
		t.Errorf("payload = %v", payload)
	}

	res = doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/automerge", `{"enabled":false}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	payload = awaitEvent(t, sub, "automerge.changed")
	if payload["enabled"] != false {
		t.Errorf("payload = %v", payload)
	}
}

// A check result names a commit, not a review, so checks.updated must find
// the stacks with an open review at that commit: their review pages listen
// on the branch topic, not the repo topic the stacks page uses.
func TestChecksUpdatedReachesTheCommitsStack(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tipA, tipB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, r := range []struct{ id, branch, tip string }{
		{"R1", "feat", tipA},
		{"R2", "other", tipB},
	} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: r.id, Repo: "tester/demo", BranchName: r.branch, BaseBranch: "main",
			PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: r.tip}},
		})
	}
	feat := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "feat"))
	defer feat.Close()
	other := srv.bus.Subscribe(events.BranchTopic(repotest.ID("tester", "demo"), "other"))
	defer other.Close()
	repo := srv.bus.Subscribe(events.RepoTopic(repotest.ID("tester", "demo")))
	defer repo.Close()

	srv.publishChecksUpdated(context.Background(), "tester", "demo", tipA)

	awaitEvent(t, feat, "checks.updated")
	awaitEvent(t, repo, "checks.updated")
	select {
	case ev := <-other.Ch():
		t.Errorf("other stack heard %q for a commit it doesn't hold", ev.Name)
	default:
	}
}

// Guard against publishing an event name the web client's SSE bus doesn't
// listen for (ui/widgets/shared/sse.ts KNOWN_EVENTS): a publish with an
// unknown name is invisible to every browser subscriber. KNOWN_EVENTS is the
// single source of truth in sse.ts (SSEEventName is derived from it), and the
// check is scoped to that array literal, so a match genuinely implies a
// registered EventSource listener. The published names are collected from
// the server source itself, not a hand-kept list: every event-shaped string
// literal in a file that publishes to the bus.
// TestSubmitMixedBundlePublishesCommentCreated pins that a submit bundle
// whose comment comes after another op still publishes comment.created
// with that comment's id.
func TestSubmitMixedBundlePublishesCommentCreated(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	threadID := submitCommentAndReturnID(t, ts.URL)

	sub := srv.bus.Subscribe(events.ReviewTopic(repotest.ID("tester", "demo"), "R1"))
	defer sub.Close()

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/submit",
		`{"ops":[{"op":"thread_resolved","thread_id":"`+threadID+`"},`+
			`{"op":"comment_created","body":"second","anchor":{"kind":"change"}}]}`)
	if res.StatusCode != 200 {
		t.Fatalf("submit status %d", res.StatusCode)
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	var newID string
	for _, c := range agg.Comments {
		if c.CommentID != threadID {
			newID = c.CommentID
		}
	}
	if newID == "" {
		t.Fatal("new comment missing from the submit aggregate")
	}
	payload := awaitEvent(t, sub, "comment.created")
	if payload["comment_id"] != newID {
		t.Errorf("comment.created comment_id = %v, want %s", payload["comment_id"], newID)
	}
}

func TestPublishedEventNamesKnownToWebClient(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..")
	b, err := os.ReadFile(filepath.Join(root, "ui", "widgets", "shared", "sse.ts"))
	if err != nil {
		t.Fatalf("read sse.ts: %v", err)
	}
	ts := string(b)
	start := strings.Index(ts, "const KNOWN_EVENTS = [")
	if start < 0 {
		t.Fatal("sse.ts: KNOWN_EVENTS array literal not found - update this test's markers")
	}
	end := strings.Index(ts[start:], "] as const")
	if end < 0 {
		t.Fatal("sse.ts: KNOWN_EVENTS `] as const` terminator not found - update this test's markers")
	}
	known := ts[start : start+end]

	publishes := regexp.MustCompile(`publishReviewEvent|publishChecksUpdated|\.Publish\(`)
	eventName := regexp.MustCompile(`"((?:review|reviewer|comment|thread|lgtm|automerge|checks|request_re_review|stack)\.[a-z_]+)"`)
	found := map[string]bool{}
	for _, dir := range []string{"internal", filepath.Join("ui", "server")} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") ||
				strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_templ.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil || !publishes.Match(src) {
				return err
			}
			for _, m := range eventName.FindAllSubmatch(src, -1) {
				found[string(m[1])] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if len(found) < 10 {
		t.Fatalf("found only %d published event names - update this test's patterns", len(found))
	}
	for name := range found {
		if !strings.Contains(known, `"`+name+`"`) {
			t.Errorf("sse.ts KNOWN_EVENTS missing %q - browsers will never receive it", name)
		}
	}
}
