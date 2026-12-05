package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestFindingDismissalsAPI(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithFindingDismissals(findings.NewStore(c.db, c.db))
	bare := seedOpenReview(t, c.srv, "tester", "demo", "R1")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{ReviewID: "R2", Repo: "tester/demo", BranchName: "old",
		BaseBranch: "main", PositionInStack: 1, Status: store.StatusLanded, DefaultMergeKind: "squash", CreatedAt: "2026-05-22T10:00:00Z",
		AuthorULID: testerULID(t, c.srv)}, ""); err != nil {
		t.Fatal(err)
	}
	webhookBuilder(t, c, "triage-bot")
	const base = "/api/v1/repos/tester/demo/reviews/"
	body := map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go:9f2c", "reason": "Input is an enum"}

	// A reader cannot dismiss; a writer needs a reason, a builder that
	// exists and an open review.
	if status, _ := c.do(t, "POST", "dev2-token", base+"R1/findings/dismiss", body); status != 403 {
		t.Fatalf("reader dismiss = %d, want 403", status)
	}
	for _, tc := range []struct {
		review string
		body   map[string]any
		status int
		code   string
	}{
		{"R1", map[string]any{"builder": "triage-bot", "check": "security", "key": "k", "reason": " "}, 422, "invalid_reason"},
		{"R1", map[string]any{"builder": "nobody", "check": "security", "key": "k", "reason": "r"}, 404, "unknown_builder"},
		{"R2", body, 409, "review_closed"},
		{"R9", body, 404, "unknown_review_id"},
		{"R1", map[string]any{"builder": "triage-bot", "check": "security"}, 400, "bad_request"},
	} {
		status, got := c.do(t, "POST", "test-token", base+tc.review+"/findings/dismiss", tc.body)
		if errObj, _ := got["error"].(map[string]any); status != tc.status || errObj["code"] != tc.code {
			t.Errorf("dismiss %s %v = %d %v, want %d %s", tc.review, tc.body, status, got, tc.status, tc.code)
		}
	}

	status, got := c.do(t, "POST", "test-token", base+"R1/findings/dismiss", body)
	d, _ := got["dismissal"].(map[string]any)
	if status != 200 || d["by"] != "tester" || d["patchset"] != float64(1) || d["reason"] != "Input is an enum" || d["builder"] != "triage-bot" {
		t.Fatalf("dismiss = %d %v", status, got)
	}
	status, got = c.do(t, "GET", "dev2-token", base+"R1/findings/dismissals", nil)
	list, _ := got["dismissals"].([]any)
	if status != 200 || len(list) != 1 || list[0].(map[string]any)["key"] != "sqli:db/q.go:9f2c" {
		t.Fatalf("list = %d %v", status, got)
	}
	undo := map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go:9f2c"}
	if status, _ := c.do(t, "POST", "test-token", base+"R1/findings/undismiss", undo); status != 204 {
		t.Fatalf("undismiss = %d", status)
	}
	if status, _ := c.do(t, "POST", "test-token", base+"R1/findings/undismiss", undo); status != 404 {
		t.Fatalf("second undismiss = %d, want 404", status)
	}
}
