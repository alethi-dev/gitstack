package adminclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// stub serves canned admin responses and records the last Authorization header.
func stub(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

func TestReposDecodeAndAuth(t *testing.T) {
	var gotAuth string
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/api/v1/admin/repos" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Write([]byte(`{"repos":[{"namespace":"acme","name":"api","owner":"root","collaborators":2}]}`))
	})
	repos, err := New(ts.URL, "tok").Repos(context.Background())
	if err != nil {
		t.Fatalf("Repos: %v", err)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("auth header = %q; want Bearer tok", gotAuth)
	}
	if len(repos) != 1 || repos[0].Name != "api" || repos[0].Collaborators != 2 {
		t.Fatalf("repos = %+v", repos)
	}
}

func TestStatusDecodesVersionAndCore(t *testing.T) {
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"repos":3,"users":5,"admins":1,"version":"1.2.3","uptime_seconds":90}`))
	})
	st, err := New(ts.URL, "tok").Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Repos != 3 || st.Users != 5 || st.Version != "1.2.3" || st.UptimeSeconds != 90 {
		t.Fatalf("status = %+v", st)
	}
}

func TestFeedbackDecodeAndQuery(t *testing.T) {
	var gotQuery string
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		switch r.URL.Path {
		case "/api/v1/admin/feedback":
			w.Write([]byte(`{"total":1,"limit":25,"offset":50,"items":[{"id":"F1","kind":"bug","title":"Broken","author":{"handle":"bob"},"response":"Fixed"}]}`))
		case "/api/v1/admin/feedback/F1":
			w.Write([]byte(`{"id":"F1","kind":"feature","title":"Filters","vote_count":2,"voters":[{"handle":"bob"},{"handle":"root"}]}`))
		default:
			t.Errorf("path = %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	list, err := New(ts.URL, "tok").Feedback(context.Background(), FeedbackFilter{Kind: "bug", Limit: 25, Offset: 50})
	if err != nil {
		t.Fatalf("Feedback: %v", err)
	}
	if gotQuery != "kind=bug&limit=25&offset=50" {
		t.Fatalf("query = %q", gotQuery)
	}
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].Response != "Fixed" || list.Items[0].Author.Handle != "bob" {
		t.Fatalf("list = %+v", list)
	}
	detail, err := New(ts.URL, "tok").FeedbackItem(context.Background(), "F1")
	if err != nil {
		t.Fatalf("FeedbackItem: %v", err)
	}
	if detail.Kind != "feature" || detail.VoteCount != 2 || len(detail.Voters) != 2 {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestFeedbackArchivedFilterAndStatusDecode(t *testing.T) {
	var gotQuery string
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Write([]byte(`{"total":1,"items":[{"id":"F9","kind":"bug","title":"Gone","status":"resolved","archived_at":"2026-06-01T00:00:00Z"}]}`))
	})
	list, err := New(ts.URL, "tok").Feedback(context.Background(), FeedbackFilter{Archived: true})
	if err != nil {
		t.Fatalf("Feedback: %v", err)
	}
	if gotQuery != "archived=1" {
		t.Fatalf("query = %q; want archived=1", gotQuery)
	}
	if len(list.Items) != 1 || list.Items[0].Status != "resolved" || list.Items[0].ArchivedAt == "" {
		t.Fatalf("decoded item = %+v", list.Items[0])
	}
}

func TestWriteVerbs(t *testing.T) {
	cases := []struct {
		name       string
		call       func(c *Client) error
		wantMethod string
		wantPath   string
		wantBody   string // substring, "" to skip
	}{
		{"set-admin", func(c *Client) error { return c.PatchUser(context.Background(), "bob", boolp(true), nil, nil) },
			"PATCH", "/api/v1/admin/users/bob", `"is_admin":true`},
		{"disable", func(c *Client) error { return c.PatchUser(context.Background(), "bob", nil, boolp(true), nil) },
			"PATCH", "/api/v1/admin/users/bob", `"disabled":true`},
		{"set-invite-quota", func(c *Client) error { n := 25; return c.PatchUser(context.Background(), "bob", nil, nil, &n) },
			"PATCH", "/api/v1/admin/users/bob", `"invite_quota":25`},
		{"logout", func(c *Client) error { return c.LogoutUser(context.Background(), "bob") },
			"POST", "/api/v1/admin/users/bob/logout", ""},
		{"delete-user", func(c *Client) error { return c.DeleteUser(context.Background(), "bob") },
			"DELETE", "/api/v1/admin/users/bob", ""},
		{"delete-repo", func(c *Client) error { return c.DeleteRepo(context.Background(), "acme", "api") },
			"DELETE", "/api/v1/repos/acme/api", ""},
		{"visibility", func(c *Client) error { return c.SetRepoVisibility(context.Background(), "acme", "api", "public") },
			"PATCH", "/api/v1/repos/acme/api", `"visibility":"public"`},
		{"restore-main", func(c *Client) error { return c.RestoreRepoMain(context.Background(), "acme", "api", "abc") },
			"POST", "/api/v1/repos/acme/api/restore/main", `"sha":"abc"`},
		{"resync", func(c *Client) error { return c.ResyncRepo(context.Background(), "acme", "api") },
			"POST", "/api/v1/admin/repos/acme/api/resync", ""},
		{"set-plan", func(c *Client) error { _, err := c.SetPlan(context.Background(), "acme", "pro"); return err },
			"PUT", "/api/v1/admin/namespaces/acme/plan", `"tier":"pro"`},
		{"clear-plan", func(c *Client) error { _, err := c.ClearPlan(context.Background(), "acme"); return err },
			"DELETE", "/api/v1/admin/namespaces/acme/plan", ""},
		{"feedback-respond", func(c *Client) error {
			_, err := c.RespondFeedback(context.Background(), "F1", "Fixed")
			return err
		}, "PATCH", "/api/v1/admin/feedback/F1", `"response":"Fixed"`},
		{"feedback-delete", func(c *Client) error { return c.DeleteFeedback(context.Background(), "F1") },
			"DELETE", "/api/v1/admin/feedback/F1", ""},
		{"feedback-resolve", func(c *Client) error {
			_, err := c.SetFeedbackStatus(context.Background(), "F1", "resolved")
			return err
		}, "PATCH", "/api/v1/admin/feedback/F1", `"status":"resolved"`},
		{"feedback-archive", func(c *Client) error { return c.ArchiveFeedback(context.Background(), "F1") },
			"PATCH", "/api/v1/admin/feedback/F1", `"archived":true`},
		{"feedback-restore", func(c *Client) error { return c.RestoreFeedback(context.Background(), "F1") },
			"PATCH", "/api/v1/admin/feedback/F1", `"archived":false`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				b, _ := io.ReadAll(r.Body)
				gotBody = string(b)
				w.Write([]byte(`{"ok":true}`))
			}))
			defer ts.Close()
			if err := tc.call(New(ts.URL, "tok")); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if gotMethod != tc.wantMethod || gotPath != tc.wantPath {
				t.Errorf("%s = %s %s; want %s %s", tc.name, gotMethod, gotPath, tc.wantMethod, tc.wantPath)
			}
			if tc.wantBody != "" && !strings.Contains(gotBody, tc.wantBody) {
				t.Errorf("%s body = %s; want substring %s", tc.name, gotBody, tc.wantBody)
			}
		})
	}
}

func boolp(b bool) *bool { return &b }

func TestGetPlanDecodes(t *testing.T) {
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/admin/namespaces/acme/plan" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Write([]byte(`{"namespace":"acme","owner":"acme","owner_kind":"org","tier":"max"}`))
	})
	got, err := New(ts.URL, "tok").GetPlan(context.Background(), "acme")
	if err != nil {
		t.Fatalf("GetPlan: %v", err)
	}
	if got.Namespace != "acme" || got.Tier != "max" || got.Owner != "acme" || got.OwnerKind != "org" {
		t.Fatalf("plan = %+v", got)
	}
}

func TestRepoNotFoundCarriesCode(t *testing.T) {
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"repo_not_found","message":"no such repo"}}`))
	})
	_, err := New(ts.URL, "tok").Repo(context.Background(), "acme", "missing")
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsErrorCode(err, "repo_not_found") {
		t.Fatalf("err = %v; want repo_not_found code", err)
	}
}

func TestOrgMembersDecodeAndPaths(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		switch r.Method {
		case "GET":
			w.Write([]byte(`{"org":"acme","seat_count":2,"members":[{"handle":"alice","ulid":"u1","role":"owner"},{"handle":"bob","ulid":"u2","role":"member"}]}`))
		case "DELETE":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Write([]byte(`{"handle":"bob","ulid":"u2","role":"admin"}`))
		}
	})
	cl := New(ts.URL, "tok")

	list, err := cl.OrgMembers(context.Background(), "acme")
	if err != nil {
		t.Fatalf("OrgMembers: %v", err)
	}
	if gotPath != "/api/v1/admin/orgs/acme/members" {
		t.Errorf("list path = %s", gotPath)
	}
	if list.SeatCount != 2 || len(list.Members) != 2 || list.Members[0].Role != "owner" {
		t.Fatalf("list = %+v", list)
	}

	m, err := cl.AddOrgMember(context.Background(), "acme", "bob", "admin")
	if err != nil {
		t.Fatalf("AddOrgMember: %v", err)
	}
	if gotMethod != "POST" || gotPath != "/api/v1/admin/orgs/acme/members" || !strings.Contains(gotBody, `"handle":"bob"`) {
		t.Errorf("add = %s %s body %s", gotMethod, gotPath, gotBody)
	}
	if m.Role != "admin" {
		t.Fatalf("added member = %+v", m)
	}

	if _, err := cl.SetOrgMemberRole(context.Background(), "acme", "bob", "admin"); err != nil {
		t.Fatalf("SetOrgMemberRole: %v", err)
	}
	if gotMethod != "PUT" || gotPath != "/api/v1/admin/orgs/acme/members/bob/role" || !strings.Contains(gotBody, `"role":"admin"`) {
		t.Errorf("set-role = %s %s body %s", gotMethod, gotPath, gotBody)
	}

	if err := cl.RemoveOrgMember(context.Background(), "acme", "bob"); err != nil {
		t.Fatalf("RemoveOrgMember: %v", err)
	}
	if gotMethod != "DELETE" || gotPath != "/api/v1/admin/orgs/acme/members/bob" {
		t.Errorf("remove = %s %s", gotMethod, gotPath)
	}
}

func TestReviewAuditDecode(t *testing.T) {
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/admin/repos/acme/api/review-audit":
			w.Write([]byte(`{"namespace":"acme","name":"api","walked":3,"invalid":[{"review_id":"R2","ref":"refs/gitstack/reviews/R2/meta","blob_sha":"abc","kind":"validation","error":"bad"}],"foreign_refs":["refs/pull/1/head"]}`))
		case "/api/v1/admin/review-audit":
			w.Write([]byte(`{"scanned":4,"skipped":[],"repos":[{"namespace":"acme","name":"api","walked":3,"invalid":[],"foreign_refs":["refs/pull/1/head"]}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	cl := New(ts.URL, "tok")
	one, err := cl.ReviewAudit(context.Background(), "acme", "api")
	if err != nil {
		t.Fatalf("ReviewAudit: %v", err)
	}
	if one.Walked != 3 || len(one.Invalid) != 1 || one.Invalid[0].Kind != "validation" || len(one.ForeignRefs) != 1 {
		t.Fatalf("report = %+v", one)
	}
	all, err := cl.ReviewAuditAll(context.Background())
	if err != nil {
		t.Fatalf("ReviewAuditAll: %v", err)
	}
	if all.Scanned != 4 || len(all.Repos) != 1 || !all.Repos[0].HasFindings() {
		t.Fatalf("sweep = %+v", all)
	}
}

func TestPruneInvalidReviewsSendsDryRunAndDecodes(t *testing.T) {
	var gotBody string
	ts := stub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/repos/acme/api/prune-invalid-reviews" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(`{"repo":"acme/api","dry_run":true,"findings":[{"review_id":"R2","kind":"validation","error":"bad"}],"refs":["refs/gitstack/reviews/R2/meta"]}`))
	})
	rep, err := New(ts.URL, "tok").PruneInvalidReviews(context.Background(), "acme", "api", true)
	if err != nil {
		t.Fatalf("PruneInvalidReviews: %v", err)
	}
	if !strings.Contains(gotBody, `"dry_run":true`) {
		t.Errorf("body = %s; want dry_run true", gotBody)
	}
	if !rep.DryRun || len(rep.Findings) != 1 || len(rep.Refs) != 1 {
		t.Fatalf("report = %+v", rep)
	}
}
