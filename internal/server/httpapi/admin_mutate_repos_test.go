package httpapi

import (
	"net/http"
	"testing"
)

func TestAdminDemoReseed(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/demo/reseed", "", adminToken)
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("demo reseed = %d; want 200", res.StatusCode)
	}
	body := readJSON(t, res)
	if ok, _ := body["ok"].(bool); !ok {
		t.Fatalf("demo reseed ok=false; body=%v", body)
	}
	if repo, _ := body["repo"].(string); repo != "demo/acme-pay" {
		t.Errorf("demo reseed repo = %q; want demo/acme-pay", repo)
	}
}

const setLinkPath = "/api/v1/admin/repos/acme/api/github-link"

const setLinkBody = `{
	"owner": "octo", "repo": "widgets",
	"repo_id": 4242, "installation_id": 7,
	"mirror_enabled": true,
	"allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": false
}`

func TestAdminSetGitHubLinkMissingRepo(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPut, "/api/v1/admin/repos/acme/missing/github-link", setLinkBody, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("PUT github-link on missing repo = %d; want 404", res.StatusCode)
	}
}

func TestAdminSetGitHubLinkBadBody(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPut, setLinkPath, "{not json", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("PUT github-link with malformed body = %d; want 400", res.StatusCode)
	}
}

func TestAdminSetGitHubLinkUnknownField(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	// Valid JSON, but "mirror-enabled" is not a request field (the real key is
	// "mirror_enabled"): strict decoding must reject it rather than silently
	// dropping the flag.
	body := `{"owner": "octo", "repo": "widgets", "mirror-enabled": true}`
	res := doAuthReq(t, ts, http.MethodPut, setLinkPath, body, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("PUT github-link with unknown key = %d; want 400", res.StatusCode)
	}
}

func TestAdminSetGitHubLink(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPut, setLinkPath, setLinkBody, adminToken)
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("admin PUT github-link = %d; want 200", res.StatusCode)
	}
	body := readJSON(t, res)
	link, _ := body["github_link"].(map[string]any)
	if link == nil {
		t.Fatalf("response missing github_link: %v", body)
	}
	if link["owner"] != "octo" || link["repo"] != "widgets" {
		t.Errorf("echoed link = %v/%v; want octo/widgets", link["owner"], link["repo"])
	}
	if id, _ := link["repo_id"].(float64); id != 4242 {
		t.Errorf("echoed repo_id = %v; want 4242", link["repo_id"])
	}
	if link["allow_squash_merge"] != true || link["allow_rebase_merge"] != false {
		t.Errorf("echoed allow flags = squash %v / rebase %v; want true / false",
			link["allow_squash_merge"], link["allow_rebase_merge"])
	}

	// The link must be readable back from the server's own state, not just
	// echoed: the admin repo detail reports the slug + mirror flag.
	detail := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/repos/acme/api", adminToken))
	gh, _ := detail["github"].(map[string]any)
	if gh == nil {
		t.Fatalf("repo detail missing github block: %v", detail)
	}
	if gh["slug"] != "octo/widgets" {
		t.Errorf("repo detail slug = %v; want octo/widgets", gh["slug"])
	}
	if gh["mirror_enabled"] != true {
		t.Errorf("repo detail mirror_enabled = %v; want true", gh["mirror_enabled"])
	}
}

func TestAdminSetGitHubLinkRejectsMalformedOwnerRepo(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	for _, body := range []string{
		`{"owner":"../../etc","repo":"passwd"}`,
		`{"owner":"octo","repo":"a/b"}`,
		`{"owner":"octo/x","repo":"widgets"}`,
		`{"owner":"octo","repo":""}`,
	} {
		res := doAuthReq(t, ts, http.MethodPut, setLinkPath, body, adminToken)
		code := decodeErrCode(t, res)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d; want 400 (%s)", body, res.StatusCode, code)
		}
		if code != "invalid_github_repo" {
			t.Errorf("%s: error code = %q; want invalid_github_repo", body, code)
		}
	}
	// Link unchanged: the fixture repo starts unlinked.
	detail := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/repos/acme/api", adminToken))
	gh, _ := detail["github"].(map[string]any)
	if gh == nil || gh["slug"] != "" {
		t.Errorf("repo detail slug after rejected writes = %v; want empty", detail["github"])
	}
	// An all-empty pair is the documented clear and still succeeds.
	res := doAuthReq(t, ts, http.MethodPut, setLinkPath, `{"owner":"","repo":""}`, adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("PUT empty pair = %d; want 200", res.StatusCode)
	}
}
