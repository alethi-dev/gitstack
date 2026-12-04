package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// One bulk change labels, assigns and closes many issues in one call. A
// GitHub issue takes the close but not a label (GitHub's are labeled on
// GitHub), and its refusal leaves the others changed. Only writers may.
func TestIssuesAPIBulk(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	if err := f.gh.UpsertIssue(context.Background(), githubinbound.Issue{
		Namespace: "root", Name: "site", Number: 7, GitHubID: 7, Title: "gh", State: "open",
		CreatedAt: "2026-07-01T00:00:00Z", UpdatedAt: "2026-07-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"one", "two", "three"} {
		if code, ec, _ := f.do(t, "bob", "POST", "", `{"title":"`+title+`"}`); code != 201 {
			t.Fatalf("create = %d %s", code, ec)
		}
	}
	if code, _, _ := f.do(t, "alice", "POST", "/bulk", `{"refs":["I1"],"add_labels":["bug"]}`); code != 403 {
		t.Fatalf("reader bulk = %d, want 403", code)
	}
	type result struct {
		Results []struct {
			Ref   string `json:"ref"`
			OK    bool   `json:"ok"`
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"results"`
		Changed int `json:"changed"`
	}
	code, ec, raw := f.do(t, "bob", "POST", "/bulk", `{"refs":["I1","I2","#7","I99"],"add_labels":["triage"],"add_assignees":["bob"]}`)
	if code != 200 {
		t.Fatalf("bulk label = %d %s %s", code, ec, raw)
	}
	var got result
	_ = json.Unmarshal(raw, &got)
	if got.Changed != 2 || !got.Results[0].OK || !got.Results[1].OK || got.Results[2].OK || got.Results[2].Error.Code != "issue_elsewhere" || got.Results[3].Error.Code != "issue_not_found" {
		t.Fatalf("bulk label = %s", raw)
	}
	for _, ref := range []string{"I1", "I2"} {
		_, _, raw := f.do(t, "bob", "GET", "/"+ref, "")
		var d struct {
			Issue issueJSON `json:"issue"`
		}
		_ = json.Unmarshal(raw, &d)
		if len(d.Issue.Labels) != 1 || d.Issue.Labels[0].Name != "triage" || len(d.Issue.Assignees) != 1 {
			t.Fatalf("%s after bulk = %+v", ref, d.Issue)
		}
	}
	code, ec, raw = f.do(t, "bob", "POST", "/bulk", `{"refs":["I1","I3"],"state":"closed","reason":"not_planned"}`)
	_ = json.Unmarshal(raw, &got)
	if code != 200 || got.Changed != 2 {
		t.Fatalf("bulk close = %d %s %s", code, ec, raw)
	}
	_, _, raw = f.do(t, "bob", "GET", "/I3", "")
	var d struct {
		Issue issueJSON `json:"issue"`
	}
	_ = json.Unmarshal(raw, &d)
	if d.Issue.State != "closed" || d.Issue.Reason != "not_planned" {
		t.Fatalf("I3 after bulk close = %+v", d.Issue)
	}
	if code, ec, _ := f.do(t, "bob", "POST", "/bulk", `{"refs":["I1"],"state":"closed","reason":"duplicate"}`); code != 400 {
		t.Fatalf("bulk duplicate = %d %s, want 400", code, ec)
	}
	if code, ec, _ := f.do(t, "bob", "POST", "/bulk", `{"refs":["I1"]}`); code != 400 {
		t.Fatalf("bulk nothing = %d %s, want 400", code, ec)
	}
}
