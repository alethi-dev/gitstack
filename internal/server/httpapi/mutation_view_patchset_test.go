package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// TestMutationResponseHonorsViewPatchset: the review page's islands save a
// mutation's response aggregate under the URL they read, which names the
// patchset on screen. The response must be that patchset's aggregate (its
// comment placement differs from the latest's), and its ETag must not
// validate the other patchset's URL, or a client that stored one under the
// other would keep the wrong placement through every 304.
func TestMutationResponseHonorsViewPatchset(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	rec.OwnerULID = testerULID(t, srv)
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	api := ts.URL + "/api/v1/repos/acme/site"

	// read decodes an aggregate response: the line comment's placement
	// status, the body, and the strong ETag (compression weakens it).
	read := func(res *http.Response) (string, any, string) {
		t.Helper()
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d: %s", res.Request.Method, res.Request.URL, res.StatusCode, body)
		}
		var agg aggregate.Aggregate
		if err := json.Unmarshal(body, &agg); err != nil {
			t.Fatal(err)
		}
		status := ""
		for _, c := range agg.Comments {
			if c.CommentID == reviewfixture.LineComment && c.Display != nil {
				status = string(c.Display.Status)
			}
		}
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatal(err)
		}
		return status, v, strings.TrimPrefix(res.Header.Get("ETag"), "W/")
	}

	// The comment was written on patchset 1, so it is active there and
	// outdated on patchset 2.
	submit := api + "/reviews/R1/submit"
	comment := `{"ops":[{"op":"comment_created","body":"hi","anchor":{"kind":"change"}}]}`
	ps1Status, ps1Body, ps1ETag := read(authedPost(t, submit+"?view_patchset=1", comment))
	if ps1Status != "active" {
		t.Fatalf("comment viewing patchset 1: line comment %q; want active", ps1Status)
	}
	getStatus, getBody, getETag := read(authedGet(t, api+"/reviews/R1?view_patchset=1"))
	if getStatus != ps1Status || !reflect.DeepEqual(getBody, ps1Body) || getETag != ps1ETag {
		t.Fatalf("the mutation response differs from GET ?view_patchset=1 (etag %s vs %s)", ps1ETag, getETag)
	}

	latestStatus, _, latestETag := read(authedPost(t, submit, comment))
	if latestStatus != "outdated" {
		t.Fatalf("comment with no view_patchset: line comment %q; want outdated (latest)", latestStatus)
	}
	_, _, ps2ETag := read(authedGet(t, api+"/reviews/R1?view_patchset=2"))
	if ps2ETag != latestETag {
		t.Fatalf("latest ETag %s != patchset 2 ETag %s; naming the latest must not cost a refetch", latestETag, ps2ETag)
	}
	stale := authedGetWithETag(t, api+"/reviews/R1?view_patchset=1", latestETag)
	stale.Body.Close()
	if stale.StatusCode != http.StatusOK {
		t.Fatalf("patchset 1 revalidated with patchset 2's ETag = %d; want 200", stale.StatusCode)
	}
}
