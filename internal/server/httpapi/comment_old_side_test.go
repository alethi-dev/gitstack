package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// An old-side comment that leaves commit_sha out is anchored to the base
// the review page draws the diff against: the recorded base at the bottom
// of the stack, the parent review's tip above it. Its display keeps the
// side, so the page can place it on the removed line.
func TestSubmitOldSideCommentResolvesBase(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	rec.OwnerULID = testerULID(t, srv)
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	api := ts.URL + "/api/v1/repos/acme/site/reviews/"

	post := func(review, text, anchor string) (int, aggregate.Aggregate, string) {
		t.Helper()
		res := authedPost(t, api+review+"/submit",
			`{"ops":[{"op":"comment_created","body":"`+text+`","anchor":`+anchor+`}]}`)
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		var agg aggregate.Aggregate
		if res.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &agg); err != nil {
				t.Fatal(err)
			}
		}
		return res.StatusCode, agg, string(body)
	}
	find := func(agg aggregate.Aggregate, body string) aggregate.Comment {
		t.Helper()
		for _, c := range agg.Comments {
			if c.Body == body {
				return c
			}
		}
		t.Fatalf("posted comment missing from %+v", agg.Comments)
		return aggregate.Comment{}
	}

	for _, tc := range []struct {
		review, wantBase string
	}{
		{"R1", fx.Commits["main"]}, // bottom: the recorded base
		{"R2", fx.Commits["c1"]},   // mid-stack: R1's tip
	} {
		code, agg, body := post(tc.review, "why remove this?", `{"kind":"line","file":"app.txt","start_line":2,"end_line":2,"side":"old"}`)
		if code != http.StatusOK {
			t.Fatalf("%s: submit = %d: %s", tc.review, code, body)
		}
		c := find(agg, "why remove this?")
		if c.Anchor.CommitSHA != tc.wantBase || !c.Anchor.IsOld() {
			t.Errorf("%s: anchor = %+v; want side old at %s", tc.review, c.Anchor, tc.wantBase)
		}
		if c.Display == nil || c.Display.Status != "active" || c.Display.Side != "old" || c.Display.StartLine != 2 {
			t.Errorf("%s: display = %+v; want active on old line 2", tc.review, c.Display)
		}
	}

	// A named commit is kept as given.
	code, agg, body := post("R2", "named", `{"kind":"line","commit_sha":"`+fx.Commits["main"]+`","file":"app.txt","start_line":3,"end_line":3,"side":"old"}`)
	if code != http.StatusOK {
		t.Fatalf("named commit: submit = %d: %s", code, body)
	}
	if c := find(agg, "named"); c.Anchor.CommitSHA != fx.Commits["main"] {
		t.Errorf("named commit rewritten to %s", c.Anchor.CommitSHA)
	}

	for name, anchor := range map[string]string{
		"file anchor":  `{"kind":"file","file":"app.txt","side":"old"}`,
		"unknown side": `{"kind":"line","file":"app.txt","start_line":2,"end_line":2,"side":"left"}`,
		"legacy":       `{"kind":"line","patchset":1,"file":"app.txt","start_line":2,"end_line":2,"side":"old"}`,
	} {
		code, _, body := post("R1", name, anchor)
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal([]byte(body), &e)
		if code != http.StatusBadRequest || e.Error.Code != ops.ErrCodeInvalidAnchor {
			t.Errorf("%s: submit = %d %s; want 400 %s", name, code, body, ops.ErrCodeInvalidAnchor)
		}
	}
}
