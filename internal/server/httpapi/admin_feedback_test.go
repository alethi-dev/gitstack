package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func newAdminFeedbackServer(t *testing.T) (*httptest.Server, *feedback.PostgresStore, users.User, users.User) {
	t.Helper()
	admin := adminUser()
	bob := bobUser()
	bob.Email = "bob@example.com"
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	fs := feedback.NewPostgresStore(dbtest.Open(t))
	// created_at has second resolution; tick a deterministic clock so
	// "newest first" assertions cannot tie.
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	tick := 0
	fs.SetNow(func() time.Time {
		tick++
		return base.Add(time.Duration(tick) * time.Minute)
	})
	srv.WithFeedback(fs)
	return ts, fs, admin, bob
}

func seedAdminFeedbackItem(t *testing.T, fs *feedback.PostgresStore, kind feedback.Kind, title, author, page string) feedback.Item {
	t.Helper()
	item, err := fs.Create(context.Background(), feedback.CreateInput{
		Kind: kind, Title: title, AuthorULID: author, Page: page,
	})
	if err != nil {
		t.Fatalf("Create(%s): %v", title, err)
	}
	return item
}

func TestAdminFeedbackAPIPaginationAndFilter(t *testing.T) {
	t.Parallel()
	ts, fs, _, bob := newAdminFeedbackServer(t)
	for _, title := range []string{"feat one", "feat two", "feat three"} {
		seedAdminFeedbackItem(t, fs, feedback.KindFeature, title, bob.ULID, "/acme/api")
	}
	seedAdminFeedbackItem(t, fs, feedback.KindBug, "bug one", bob.ULID, "")
	seedAdminFeedbackItem(t, fs, feedback.KindBug, "bug two", bob.ULID, "")

	type listResp struct {
		Total      int              `json:"total"`
		Limit      int              `json:"limit"`
		Offset     int              `json:"offset"`
		NextOffset *int             `json:"next_offset"`
		Items      []map[string]any `json:"items"`
	}
	fetch := func(path string) listResp {
		t.Helper()
		res := doAuthGET(t, ts, path, adminToken)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s = %d", path, res.StatusCode)
		}
		var out listResp
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	all := fetch("/api/v1/admin/feedback")
	if all.Total != 5 || len(all.Items) != 5 || all.NextOffset != nil {
		t.Fatalf("all: total=%d items=%d next=%v", all.Total, len(all.Items), all.NextOffset)
	}

	bugs := fetch("/api/v1/admin/feedback?kind=bug")
	if bugs.Total != 2 || len(bugs.Items) != 2 {
		t.Fatalf("bugs: total=%d items=%d", bugs.Total, len(bugs.Items))
	}
	// Newest first: "bug two" was created after "bug one".
	if bugs.Items[0]["title"] != "bug two" || bugs.Items[1]["title"] != "bug one" {
		t.Fatalf("bugs not newest-first: %v, %v", bugs.Items[0]["title"], bugs.Items[1]["title"])
	}
	// Every item carries its visibility; seeded bugs asked for nothing, so
	// they are private, and features are always public.
	if bugs.Items[0]["visibility"] != "private" {
		t.Fatalf("bug visibility = %v; want private", bugs.Items[0]["visibility"])
	}

	page1 := fetch("/api/v1/admin/feedback?kind=feature&limit=2")
	if page1.Total != 3 || len(page1.Items) != 2 || page1.NextOffset == nil || *page1.NextOffset != 2 {
		t.Fatalf("page1: total=%d items=%d next=%v", page1.Total, len(page1.Items), page1.NextOffset)
	}
	page2 := fetch("/api/v1/admin/feedback?kind=feature&limit=2&offset=2")
	if len(page2.Items) != 1 || page2.NextOffset != nil {
		t.Fatalf("page2: items=%d next=%v", len(page2.Items), page2.NextOffset)
	}

	author, _ := page1.Items[0]["author"].(map[string]any)
	if author == nil || author["handle"] != "bob" || author["email"] != "bob@example.com" {
		t.Fatalf("author missing handle/email: %v", page1.Items[0]["author"])
	}
	if page1.Items[0]["visibility"] != "public" {
		t.Fatalf("feature visibility = %v; want public", page1.Items[0]["visibility"])
	}
	if page1.Items[0]["page"] != "/acme/api" {
		t.Fatalf("page not exposed: %v", page1.Items[0]["page"])
	}

	res := doAuthGET(t, ts, "/api/v1/admin/feedback?kind=nope", adminToken)
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("invalid kind = %d; want 400", res.StatusCode)
	}
	res = doAuthGET(t, ts, "/api/v1/admin/feedback?limit=zero", adminToken)
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("invalid limit = %d; want 400", res.StatusCode)
	}
}

func TestAdminFeedbackAPIDetailIncludesVoters(t *testing.T) {
	t.Parallel()
	ts, fs, admin, bob := newAdminFeedbackServer(t)
	item := seedAdminFeedbackItem(t, fs, feedback.KindFeature, "voted feature", bob.ULID, "/dev/sandbox")
	if _, err := fs.Upvote(context.Background(), item.ID, admin.ULID); err != nil {
		t.Fatalf("Upvote admin: %v", err)
	}
	if _, err := fs.Upvote(context.Background(), item.ID, bob.ULID); err != nil {
		t.Fatalf("Upvote bob: %v", err)
	}

	res := doAuthGET(t, ts, "/api/v1/admin/feedback/"+item.ID, adminToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("detail = %d", res.StatusCode)
	}
	var out struct {
		ID        string `json:"id"`
		VoteCount int    `json:"vote_count"`
		Voters    []struct {
			Handle string `json:"handle"`
			Email  string `json:"email"`
		} `json:"voters"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.ID != item.ID || out.VoteCount != 2 || len(out.Voters) != 2 {
		t.Fatalf("detail: id=%s votes=%d voters=%d", out.ID, out.VoteCount, len(out.Voters))
	}
	emails := map[string]bool{}
	for _, v := range out.Voters {
		emails[v.Email] = true
	}
	if !emails["bob@example.com"] {
		t.Fatalf("voter emails missing bob: %+v", out.Voters)
	}

	missing := doAuthGET(t, ts, "/api/v1/admin/feedback/nope", adminToken)
	missing.Body.Close()
	if missing.StatusCode != 404 {
		t.Fatalf("unknown id = %d; want 404", missing.StatusCode)
	}
}

func TestAdminFeedbackAPIRespond(t *testing.T) {
	t.Parallel()
	ts, fs, admin, bob := newAdminFeedbackServer(t)
	item := seedAdminFeedbackItem(t, fs, feedback.KindBug, "broken thing", bob.ULID, "/dashboard")

	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"response":"Fixed in tonight's build."}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("respond = %d", res.StatusCode)
	}
	var out struct {
		ID          string `json:"id"`
		Response    string `json:"response"`
		RespondedAt string `json:"responded_at"`
		Responder   struct {
			Handle string `json:"handle"`
		} `json:"responder"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.ID != item.ID || out.Response != "Fixed in tonight's build." || out.Responder.Handle != admin.Handle || out.RespondedAt == "" {
		t.Fatalf("response payload = %+v", out)
	}
	got, ok := fs.Get(context.Background(), item.ID)
	if !ok || got.Response != "Fixed in tonight's build." || got.ResponderULID != admin.ULID {
		t.Fatalf("stored response = (%+v, %v)", got, ok)
	}

	detail := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/feedback/"+item.ID, adminToken))
	if detail["response"] != "Fixed in tonight's build." {
		t.Fatalf("detail missing response: %v", detail["response"])
	}

	empty := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"response":" "}`, adminToken)
	empty.Body.Close()
	if empty.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty response = %d; want 400", empty.StatusCode)
	}
	missing := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/nope", `{"response":"x"}`, adminToken)
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing response = %d; want 404", missing.StatusCode)
	}
}

func TestAdminFeedbackAPIStatus(t *testing.T) {
	t.Parallel()
	ts, fs, _, bob := newAdminFeedbackServer(t)
	item := seedAdminFeedbackItem(t, fs, feedback.KindBug, "flaky login", bob.ULID, "/login")

	// Resolve.
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"status":"resolved"}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("resolve = %d; want 200", res.StatusCode)
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.ID != item.ID || out.Status != feedback.StatusResolved {
		t.Fatalf("resolve payload = %+v", out)
	}
	if got, _ := fs.Get(context.Background(), item.ID); got.Status != feedback.StatusResolved {
		t.Fatalf("stored status = %q; want resolved", got.Status)
	}

	// Reopen.
	reopen := readJSON(t, doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"status":"open"}`, adminToken))
	if reopen["status"] != feedback.StatusOpen {
		t.Fatalf("reopen status = %v; want open", reopen["status"])
	}
	if got, _ := fs.Get(context.Background(), item.ID); got.Status != feedback.StatusOpen {
		t.Fatalf("stored status after reopen = %q; want open", got.Status)
	}

	// Invalid status is a 400.
	bad := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"status":"wontfix"}`, adminToken)
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid status = %d; want 400", bad.StatusCode)
	}

	// Unknown id is a 404.
	missing := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/nope", `{"status":"resolved"}`, adminToken)
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing status = %d; want 404", missing.StatusCode)
	}

	// An empty patch body carries no field to apply.
	empty := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{}`, adminToken)
	empty.Body.Close()
	if empty.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty patch = %d; want 400", empty.StatusCode)
	}
}

func TestAdminFeedbackAPIArchiveAndRestore(t *testing.T) {
	t.Parallel()
	ts, fs, _, bob := newAdminFeedbackServer(t)
	keep := seedAdminFeedbackItem(t, fs, feedback.KindFeature, "keep active", bob.ULID, "")
	item := seedAdminFeedbackItem(t, fs, feedback.KindBug, "archive me", bob.ULID, "/x")

	type listResp struct {
		Total int              `json:"total"`
		Items []map[string]any `json:"items"`
	}
	fetch := func(path string) listResp {
		t.Helper()
		res := doAuthGET(t, ts, path, adminToken)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s = %d", path, res.StatusCode)
		}
		var out listResp
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// Archive one item.
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"archived":true}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("archive = %d; want 200", res.StatusCode)
	}
	var archivedOut struct {
		ArchivedAt string `json:"archived_at"`
	}
	if err := json.NewDecoder(res.Body).Decode(&archivedOut); err != nil {
		t.Fatal(err)
	}
	if archivedOut.ArchivedAt == "" {
		t.Fatalf("archived item missing archived_at")
	}

	// The active list now excludes it; the archived list includes it.
	active := fetch("/api/v1/admin/feedback")
	if active.Total != 1 || active.Items[0]["id"] != keep.ID {
		t.Fatalf("active list = %+v; want only %s", active, keep.ID)
	}
	archived := fetch("/api/v1/admin/feedback?archived=1")
	if archived.Total != 1 || archived.Items[0]["id"] != item.ID {
		t.Fatalf("archived list = %+v; want only %s", archived, item.ID)
	}
	// "true" is also accepted for the flag.
	if got := fetch("/api/v1/admin/feedback?archived=true"); got.Total != 1 {
		t.Fatalf("archived=true list total = %d; want 1", got.Total)
	}

	// Restore returns it to the active set.
	restore := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/feedback/"+item.ID, `{"archived":false}`, adminToken)
	restore.Body.Close()
	if restore.StatusCode != http.StatusOK {
		t.Fatalf("restore = %d; want 200", restore.StatusCode)
	}
	if fetch("/api/v1/admin/feedback").Total != 2 {
		t.Fatalf("active list after restore = %d; want 2", fetch("/api/v1/admin/feedback").Total)
	}
	if fetch("/api/v1/admin/feedback?archived=1").Total != 0 {
		t.Fatalf("archived list after restore should be empty")
	}
	if got, _ := fs.Get(context.Background(), item.ID); got.ArchivedAt != "" {
		t.Fatalf("restored item still archived: %q", got.ArchivedAt)
	}
}

func TestAdminFeedbackAPIDelete(t *testing.T) {
	t.Parallel()
	ts, fs, _, bob := newAdminFeedbackServer(t)
	item := seedAdminFeedbackItem(t, fs, feedback.KindFeature, "remove me", bob.ULID, "")

	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/feedback/"+item.ID, "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d; want 200", res.StatusCode)
	}
	if _, ok := fs.Get(context.Background(), item.ID); ok {
		t.Fatalf("deleted item still exists")
	}
	missing := doAuthGET(t, ts, "/api/v1/admin/feedback/"+item.ID, adminToken)
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted detail = %d; want 404", missing.StatusCode)
	}

	res = doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/feedback/"+item.ID, "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("delete missing = %d; want 404", res.StatusCode)
	}
}
