package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// fakeRewrites answers the operator's half; the rest is not asked.
type fakeRewrites struct {
	gitserver.Rewrites
	asked []string
	err   error
}

func (f *fakeRewrites) answer(call ...string) (gitserver.Rewrite, error) {
	f.asked = append(f.asked, strings.Join(call, " "))
	return gitserver.Rewrite{ID: "rw1", State: gitserver.RewriteDone, CreatedBy: "gone",
		Steps: map[string]gitserver.RewriteStep{gitserver.RewriteStepApp: {DoneAt: time.Unix(1, 0), SkippedBy: "gone"}}}, f.err
}

func (f *fakeRewrites) AnyRewritten(context.Context) (bool, error) { return true, f.err }

func (f *fakeRewrites) GitHubOpen(context.Context, gitserver.RepoID) (bool, error) {
	return true, f.err
}

func (f *fakeRewrites) ListRewrites(_ context.Context, repo gitserver.RepoID) ([]gitserver.Rewrite, error) {
	rw, err := f.answer("list", repo.String())
	return []gitserver.Rewrite{rw}, err
}

func (f *fakeRewrites) UndoRewrite(_ context.Context, repo gitserver.RepoID, id, _ string) (gitserver.Rewrite, error) {
	return f.answer("undo", repo.String(), id)
}

func (f *fakeRewrites) SkipRewriteStep(_ context.Context, repo gitserver.RepoID, id, step, _ string) (gitserver.Rewrite, error) {
	return f.answer("skip", repo.String(), id, step)
}

func (f *fakeRewrites) RecoverRewrite(_ context.Context, repo gitserver.RepoID, _ string) (gitserver.Rewrite, error) {
	return f.answer("recover", repo.String())
}

func TestAdminRewrites(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	fake := &fakeRewrites{}
	srv.WithRewrites(fake)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	var list struct{ Rewrites []gitserver.Rewrite }
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/rewrites?repo=acme/api", adminToken), &list)
	if len(list.Rewrites) != 1 || list.Rewrites[0].ID != "rw1" {
		t.Fatalf("list: %+v", list)
	}
	for _, tt := range []struct{ action, body, asked string }{
		{"undo", `{"repo":"acme/api","id":"rw1"}`, "undo acme/api rw1"},
		{"skip", `{"repo":"acme/api","id":"rw1","step":"app"}`, "skip acme/api rw1 app"},
		{"recover", `{"repo":"acme/api"}`, "recover acme/api"},
	} {
		before := auditCount(t, srv)
		res := doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/rewrites/"+tt.action, tt.body, adminToken)
		var rw gitserver.Rewrite
		decodeInto(t, res, &rw)
		if rw.State != gitserver.RewriteDone || rw.Steps["app"].SkippedBy == "" || fake.asked[len(fake.asked)-1] != tt.asked {
			t.Errorf("%s: %+v, asked %q", tt.action, rw, fake.asked)
		}
		if wrote := auditCount(t, srv) - before; (wrote == 1) != (tt.action == "skip") {
			t.Errorf("%s wrote %d audit rows here; the others write theirs with the change", tt.action, wrote)
		}
	}

	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{&gitserver.RewriteRefusal{Code: gitserver.RewriteRefsMoved, Message: "it moved", Items: []string{"refs/heads/main"}}, 409, "refs_moved"},
		{&gitserver.RewriteRefusal{Code: gitserver.RewriteNotFound, Message: "none"}, 404, "rewrite_not_found"},
		{errors.New("secret detail"), 500, "rewrite_undo"},
	} {
		fake.err = tt.err
		res := doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/rewrites/undo", `{"repo":"acme/api","id":"rw1"}`, adminToken)
		var out struct {
			Error struct{ Code, Message string }
		}
		err := json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		if err != nil || res.StatusCode != tt.status || out.Error.Code != tt.code || strings.Contains(out.Error.Message, "secret") {
			t.Errorf("%v: %d %+v, %v", tt.err, res.StatusCode, out, err)
		}
	}
	fake.err = nil
	for path, status := range map[string]int{"/api/v1/admin/rewrites": 400, "/api/v1/admin/rewrites?repo=acme/none": 404} {
		res := doAuthGET(t, ts, path, adminToken)
		res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("%s = %d, want %d", path, res.StatusCode, status)
		}
	}
}

// The deploy tooling reads this before a rollback.
func TestHealthSaysWhetherAnyRepoWasRewritten(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	fake := &fakeRewrites{}
	health := func() map[string]any {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if v, ok := health()["rewritten_repos"]; ok {
		t.Errorf("with no rewrites wired: %v", v)
	}
	srv.WithRewrites(fake)
	if v := health()["rewritten_repos"]; v != true {
		t.Errorf("rewritten_repos = %v", v)
	}
	fake.err = errors.New("down")
	if v, ok := health()["rewritten_repos"]; ok {
		t.Errorf("when the database cannot say: %v", v)
	}
}
