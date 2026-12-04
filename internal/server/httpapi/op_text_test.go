package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// Review data refuses text Postgres cannot store. At the API that is a NUL
// character: encoding/json turns invalid UTF-8 and lone surrogate escapes
// into U+FFFD as it decodes a request, so they arrive stored as U+FFFD and
// only the store's contract (raw bundles) sees them refused. Every write
// path that takes people's text answers a NUL with a plain 400
// invalid_text naming the field, before anything is written: the comment
// paths (submit, reply, edit), the stack description, and the record
// writes (retitle, reviewers, abandon reason, create, a commit's review).
func TestUnstorableTextIsA400(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	rec.OwnerULID = testerULID(t, srv)
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	api := ts.URL + "/api/v1/repos/acme/site"
	// A comment of the caller's own, to edit.
	const mine = "01HZ0000000000000000000C99"
	if res := authedPost(t, api+"/reviews/R1/submit",
		`{"ops":[{"op":"comment_created","comment_id":"`+mine+`","body":"mine","anchor":{"kind":"change"}}]}`); res.StatusCode != http.StatusOK {
		t.Fatalf("seed comment: %d", res.StatusCode)
	}

	for _, tc := range []struct {
		name, url, body, message string
	}{
		{"submit", api + "/reviews/R1/submit",
			`{"ops":[{"op":"comment_created","body":"a\u0000b","anchor":{"kind":"change"}}]}`,
			"op 0: body cannot contain a NUL character"},
		{"submit, another field", api + "/reviews/R1/submit",
			`{"ops":[{"op":"comment_created","body":"fine","anchor":{"kind":"change"},"note":"\u0000"}]}`,
			"op 0: note cannot contain a NUL character"},
		{"submit resolve", api + "/reviews/R1/submit",
			`{"resolves":["\u0000"]}`,
			"thread_id cannot contain a NUL character"},
		{"reply", api + "/threads/" + reviewfixture.LineComment + "/reply?review_id=R1",
			`{"body":"\u0000"}`,
			"body cannot contain a NUL character"},
		{"edit", api + "/comments/" + mine + "/edit?review_id=R1",
			`{"body":"x\u0000"}`,
			"body cannot contain a NUL character"},
		{"description", api + "/branches/stack/description",
			`{"description":"why\u0000"}`,
			"description cannot contain a NUL character"},
		{"retitle", api + "/reviews/R1/retitle",
			`{"new_title":"t\u0000"}`,
			"title cannot contain a NUL character"},
		{"reviewer", api + "/reviews/R1/reviewers",
			`{"reviewer_ulid":"wren\u0000"}`,
			"reviewer cannot contain a NUL character"},
		{"abandon", api + "/reviews/R3/abandon",
			`{"reason":"done\u0000"}`,
			"abandon reason cannot contain a NUL character"},
		{"create", api + "/reviews",
			`{"branch":"stack","title":"t\u0000"}`,
			"title cannot contain a NUL character"},
		{"commit's review", api + "/commits",
			`{"branch":"b","base":"` + strings.Repeat("a", 40) + `","message":"m\u0000\nmore","new_review":true,"files":[{"path":"x","content":"a"}]}`,
			"title cannot contain a NUL character"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := authedPost(t, tc.url, tc.body)
			defer res.Body.Close()
			raw, _ := io.ReadAll(res.Body)
			var env struct {
				Error struct{ Code, Message string } `json:"error"`
			}
			_ = json.Unmarshal(raw, &env)
			if res.StatusCode != http.StatusBadRequest || env.Error.Code != "invalid_text" || env.Error.Message != tc.message {
				t.Fatalf("= %d %s; want 400 invalid_text %q", res.StatusCode, raw, tc.message)
			}
		})
	}
}

// Invalid UTF-8 and lone surrogate escapes never reach the store from the
// API: decoding the request turns them into U+FFFD, which is stored.
func TestInvalidUTF8ArrivesAsReplacement(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	rec.OwnerULID = testerULID(t, srv)
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/acme/site/reviews/R1/retitle", "{\"new_title\":\"a\xff \\udc00\"}")
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out struct {
		Title string `json:"title"`
	}
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode != http.StatusOK || out.Title != "a\ufffd \ufffd" {
		t.Fatalf("= %d %s; want 200 with each bad sequence as U+FFFD", res.StatusCode, raw)
	}
}
