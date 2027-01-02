package httpapi

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/release"
)

// ownerRewrites reads an upload as the git side does and keeps it.
type ownerRewrites struct {
	fakeRewrites
	commits, bundle string
	lease           map[string]string
	by              string
	blocking        []string
}

func (f *ownerRewrites) CheckRewrite(ctx context.Context, req gitserver.CheckRewriteRequest) (gitserver.Rewrite, error) {
	commits, err := io.ReadAll(req.CommitMap)
	if err != nil {
		return gitserver.Rewrite{}, err
	}
	bundle, err := io.ReadAll(req.Bundle)
	if err != nil {
		return gitserver.Rewrite{}, err
	}
	f.commits, f.bundle, f.lease, f.by = string(commits), string(bundle), req.Lease, req.ActorULID
	rw, err := f.answer("check", req.Repo.String())
	rw.Report.Blocking = f.blocking
	return rw, err
}

func (f *ownerRewrites) CancelRewrite(_ context.Context, repo gitserver.RepoID, id string) error {
	_, err := f.answer("cancel", repo.String(), id)
	return err
}

func (f *ownerRewrites) ResumeRewrite(_ context.Context, req gitserver.ResumeRewriteRequest) (gitserver.Rewrite, error) {
	return f.answer("retry", req.Repo.String(), req.ID)
}

func TestOwnerRewrites(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	fake := &ownerRewrites{}
	f.srv.WithRewrites(fake)
	const base = "/api/v1/repos/alice/demo/rewrites"
	send := func(method, path, token, contentType string, body io.Reader) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, f.url+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode >= 400 {
			return res.StatusCode, errCode(t, res)
		}
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	upload := func(token string, parts ...string) (int, string) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for i := 0; i < len(parts); i += 2 {
			w, err := form.CreateFormField(parts[i])
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(w, parts[i+1])
		}
		_ = form.Close()
		return send(http.MethodPost, base, token, form.FormDataContentType(), &body)
	}
	// More than the JSON API's body cap: a bundle has its own.
	bundle := strings.Repeat("b", maxAPIBodyBytes+1)
	whole := []string{"refs", `{"refs/heads/main":"m"}`, "commit_map", "old new\n", "bundle", bundle}

	status, out := upload(aliceToken, whole...)
	if status != http.StatusOK || !strings.Contains(out, `/alice/demo/settings/rewrites/rw1"`) {
		t.Fatalf("upload: %d %s", status, out)
	}
	if fake.commits != "old new\n" || fake.bundle != bundle || fake.lease["refs/heads/main"] != "m" || fake.by != f.alice.ULID {
		t.Errorf("the git side got %q, %d bytes, %v, by %q", fake.commits, len(fake.bundle), fake.lease, fake.by)
	}
	if status, out := send(http.MethodGet, base, aliceToken, "", nil); status != http.StatusOK || !strings.Contains(out, `"deletes":false`) || !strings.Contains(out, `"id":"rw1"`) {
		t.Errorf("list: %d %s", status, out)
	}
	if status, _ := send(http.MethodDelete, base+"/rw1", aliceToken, "", nil); status != http.StatusNoContent {
		t.Errorf("cancel: %d", status)
	}
	if status, _ := send(http.MethodPost, base+"/rw1/retry", aliceToken, "", nil); status != http.StatusOK {
		t.Errorf("retry: %d", status)
	}
	want := "check alice/demo,list alice/demo,cancel alice/demo rw1,retry alice/demo rw1"
	if got := strings.Join(fake.asked, ","); got != want {
		t.Fatalf("asked %s, want %s", got, want)
	}

	fake.blocking = []string{"@" + f.alice.ULID + "/fix (R1)", "later (R4)"}
	if status, out := upload(aliceToken, whole...); status != http.StatusOK || !strings.Contains(out, `"blocking":["@alice/fix (R1)","later (R4)"]`) {
		t.Errorf("stacks in the way: %d %s", status, out)
	}
	want += ",check alice/demo"

	// Nobody else, and no agent, whoever it belongs to.
	agent := f.agentToken(t, f.alice)
	for _, tt := range []struct{ who, token, code string }{{"a writer", bobToken, "forbidden"}, {"the owner's agent", agent, "agent_cannot_rewrite"}} {
		if status, code := upload(tt.token, whole...); status != http.StatusForbidden || code != tt.code {
			t.Errorf("%s uploads: %d %s", tt.who, status, code)
		}
		if status, code := send(http.MethodDelete, base+"/rw1", tt.token, "", nil); status != http.StatusForbidden || code != tt.code {
			t.Errorf("%s cancels: %d %s", tt.who, status, code)
		}
	}
	for what, parts := range map[string][]string{
		"no refs":            {"commit_map", "x", "bundle", "x"},
		"refs not JSON":      {"refs", "main", "commit_map", "x", "bundle", "x"},
		"no commit map":      {"refs", "{}", "bundle", "x"},
		"no bundle":          {"refs", "{}", "commit_map", "x"},
		"parts turned round": {"refs", "{}", "bundle", "x", "commit_map", "x"},
	} {
		if status, code := upload(aliceToken, parts...); status != http.StatusBadRequest || code != "bad_request" {
			t.Errorf("%s: %d %s", what, status, code)
		}
	}
	if got := strings.Join(fake.asked, ","); got != want {
		t.Errorf("a refused request reached the git side: %s", got)
	}

	f.srv.cfg.Limits.MaxPackBytes = 1
	if status, code := upload(aliceToken, whole...); status != http.StatusRequestEntityTooLarge || code != "rewrite_too_large" {
		t.Errorf("over the size limit: %d %s", status, code)
	}
	f.srv.cfg.Limits.MaxPackBytes = 0
	f.srv.rewriteUpload.Lock()
	defer f.srv.rewriteUpload.Unlock()
	if status, code := upload(aliceToken, whole...); status != http.StatusServiceUnavailable || code != gitserver.RewriteBusy {
		t.Errorf("a second upload at once: %d %s", status, code)
	}
}

// replacedCommits says one commit was replaced.
type replacedCommits struct{ fakeRewrites }

func (*replacedCommits) RewrittenCommits(_ context.Context, _ gitserver.RepoID, shas []string) (map[string]string, error) {
	out := map[string]string{}
	for _, sha := range shas {
		if strings.HasPrefix(sha, "aa") {
			out[sha] = strings.Repeat("b", 40)
		}
	}
	return out, nil
}

// An upload that brings back only files says where an owner allows them.
func TestRewriteThatBringsBackFilesSaysWhereToAllowThem(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	rec, ok := f.srv.repos.Get(t.Context(), "alice", "demo")
	if !ok {
		t.Fatal("no repo")
	}
	file := strings.Repeat("ab", 20)
	for _, tt := range []struct {
		allow []string
		want  string
	}{
		{[]string{file}, "/alice/demo/settings/removed-file?file=" + file + `"`},
		{nil, "it has " + file[:12] + ": " + file + `"`},
	} {
		w := httptest.NewRecorder()
		f.srv.writeRewriteUploadErr(w, httptest.NewRequest(http.MethodPost, "/", nil), rec, &gitserver.RewriteRefusal{
			Code: gitserver.RewriteBringsBack, Message: "it has " + file[:12], Items: []string{file}, Allow: tt.allow})
		if got := w.Body.String(); w.Code != http.StatusConflict || !strings.Contains(got, tt.want) {
			t.Errorf("allow %v: %d %s, want %s", tt.allow, w.Code, got, tt.want)
		}
	}
}

// A gs from before rewrites is told to upgrade, only on a rewritten repo and
// once there is a release to upgrade to.
func TestOldSyncOnARewrittenRepo(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	get := func(version string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.url+"/api/v1/repos/alice/demo/branches/none/manifest", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		if version != "" {
			req.Header.Set(protocol.HeaderClient, version)
		}
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode, res.Header.Get(protocol.HeaderMinClient)
	}
	rewrites := &rewritesIn{}
	f.srv.WithRewrites(rewrites)
	for _, tt := range []struct {
		state, latest, version string
		refused                bool
	}{
		{gitserver.RewriteDone, "0.25.0", "0.24.0", true},
		{gitserver.RewriteSwitched, "0.26.0", "0.24.0", true},
		{gitserver.RewriteDone, "0.24.0", "0.24.0", false}, // nothing to upgrade to yet
		{gitserver.RewriteDone, "0.25.0", "0.25.0", false},
		{gitserver.RewriteDone, "0.25.0", "dev", false},
		{gitserver.RewriteDone, "0.25.0", "", false}, // not gs
		{gitserver.RewriteVerified, "0.25.0", "0.24.0", false},
		{gitserver.RewriteUndone, "0.25.0", "0.24.0", false},
	} {
		rewrites.state = tt.state
		f.srv.WithRelease(release.NewStatic(tt.latest))
		status, min := get(tt.version)
		if refused := status == http.StatusUpgradeRequired; refused != tt.refused || refused && min != rewrittenMinClient {
			t.Errorf("%+v: %d, min %q", tt, status, min)
		}
	}
}

// rewritesIn is a repo with one rewrite in state.
type rewritesIn struct {
	fakeRewrites
	state string
}

func (f *rewritesIn) ListRewrites(context.Context, gitserver.RepoID) ([]gitserver.Rewrite, error) {
	return []gitserver.Rewrite{{ID: "rw1", State: f.state}}, nil
}

func TestRewrittenCommits(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	get := func(shas ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.url+"/api/v1/repos/alice/demo/rewritten-commits?sha="+strings.Join(shas, "&sha="), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, strings.TrimSpace(string(body))
	}
	old, other := strings.Repeat("a", 40), strings.Repeat("c", 40)
	if status, body := get(old); status != http.StatusOK || body != `{"commits":{}}` {
		t.Errorf("a server with no rewrites: %d %s", status, body)
	}
	f.srv.WithRewrites(&replacedCommits{})
	if status, body := get(old, other); status != http.StatusOK || body != `{"commits":{"`+old+`":"`+strings.Repeat("b", 40)+`"}}` {
		t.Errorf("= %d %s", status, body)
	}
	for _, bad := range [][]string{{""}, {"main"}, {old[:10]}, make([]string, 101)} {
		if status, _ := get(bad...); status != http.StatusBadRequest {
			t.Errorf("%.40q = %d, want 400", bad, status)
		}
	}
}
