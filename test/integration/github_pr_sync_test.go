//go:build integration

package integration_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestGitHubPRSync is the end-to-end proof of the GitHub PR-sync feature.
// It boots a dedicated gitstack-server in *local* GitHub
// App mode with a webhook secret set, links a repo to a (local) GitHub repo,
// and then drives the whole inbound → materialize → render → write-back → eject
// flow with signed webhook payloads and authed HTTP calls.
//
// Why a dedicated server (not the shared suite server in TestMain): the inbound
// path needs local GitHub App mode + a webhook secret, which the shared server
// is not configured for. This test owns its server, port, and data dir so it
// stays hermetic and never perturbs the rest of the suite.
//
// The fetch problem (no network in tests): the materializer fetches
// refs/pull/<n>/head from provider.RemoteURL. In local mode RemoteURL resolves
// to a bare repo at <localRepoRoot>/<owner>/<repo>.git. We create that bare
// ourselves and populate it with a real refs/pull/<n>/head commit, so the
// server's *real* `git fetch` (a subprocess against a local path) succeeds with
// no network — driven purely through the running server's production wiring,
// with no SetRunGit stub.
func TestGitHubPRSync(t *testing.T) {
	const (
		webhookSecret = "topsecret"
		ghOwner       = "octo"
		ghRepoName    = "widgets"
		prNumber      = 12
		handle        = "prsync"
	)

	srv := bootPRSyncServer(t, webhookSecret)

	// --- 1. Repo + GitHub link + base branch commit -------------------------
	ns := handle
	repoQual := ns + "/" + ghRepoName

	// Create the GitStack repo (plain create — own bare under the repo root).
	apiPostTo(t, srv, srv.token, "/repos",
		map[string]any{"namespace": ns, "name": ghRepoName}, nil)

	// Clone it and push a base commit to main so the synthetic review renders a
	// real diff against a real base.
	clone := t.TempDir()
	cloneURL := srv.url + "/" + repoQual + ".git"
	mustRunHome(t, srv.home, "", "git", "clone", "-q", cloneURL, clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# widgets\n\nbase content\n")
	mustRun(t, clone, "git", "add", "README.md")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))

	// Link the repo to the local GitHub repo. localProvider.RemoteURL keys off
	// Owner/Repo; the webhook payload's repository.id must equal the local repo
	// id (fnv64a of "owner/name" — see localRepoIDLike). AllowSquashMerge=true
	// so /pr/merge (squash) is permitted (the local-create flow leaves the
	// allow flags false, so we set the full link via the admin API).
	repoID := localRepoIDLike(ghOwner, ghRepoName)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{
		Owner: ghOwner, Repo: ghRepoName, RepoID: repoID, InstallationID: 1,
		MirrorEnabled:    true,
		AllowMergeCommit: true, AllowSquashMerge: true, AllowRebaseMerge: true,
	})

	// Build the "GitHub side" bare that the materializer fetches from, and put a
	// real refs/pull/<n>/head commit in it (a child of the base commit).
	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	headSHA := buildGitHubSidePRHead(t, ghBare, clone, baseSHA, prNumber)

	// --- 2. pull_request opened → projection + materialized review ----------
	prOpened := prEventBody("opened", prPayload{
		Number: prNumber, ID: 900000 + prNumber, Title: "Add a widget",
		State: "open", HeadRef: "feature/widget", HeadSHA: headSHA,
		HeadRepoFullName: ghOwner + "/" + ghRepoName, BaseRef: "main", BaseSHA: baseSHA,
		AuthorLogin: "octo-author", HTMLURL: prHTMLURL(ghOwner, ghRepoName, prNumber),
	}, repoID)
	postWebhook(t, srv, webhookSecret, "pull_request", prOpened, http.StatusOK)

	reviewID := waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", prNumber))
	if got := reviewOrigin(t, srv, repoQual, reviewID); got != "github-pr" {
		t.Fatalf("review %s Origin = %q; want github-pr", reviewID, got)
	}
	if br := reviewBranch(t, srv, repoQual, reviewID); br != fmt.Sprintf("gh-pr/%d", prNumber) {
		t.Fatalf("review branch = %q; want gh-pr/%d", br, prNumber)
	}

	// --- 3. Review page: banner + diff, then CI badge -----------------------
	page := getReviewPage(t, srv, ns, ghRepoName, reviewID)
	assertContains(t, page, `data-testid="pr-synced-banner"`, "PR-synced banner missing")
	assertContains(t, page, fmt.Sprintf("Synced from <b>PR #%d</b>", prNumber), "banner PR number missing")
	assertContains(t, page, "widget.txt", "diff did not render the changed file")

	checkRun := checkRunBody("CI / build", headSHA, "feature/widget", "completed", "success", repoID)
	postWebhook(t, srv, webhookSecret, "check_run", checkRun, http.StatusOK)
	page = getReviewPage(t, srv, ns, ghRepoName, reviewID)
	assertContains(t, page, "CI / build", "CI check name missing")
	assertContains(t, page, "passing", "CI badge (passing) missing after success check_run")

	// --- 4. PR-bound issue_comment → conversation ---------------------------
	convo := issueCommentBody("created", prNumber, 700001,
		"Thanks for the patch!", "octo-reviewer", repoID, true /* isPR */)
	postWebhook(t, srv, webhookSecret, "issue_comment", convo, http.StatusOK)
	page = getReviewPage(t, srv, ns, ghRepoName, reviewID)
	// Conversation comments now render in the diff-viewer's main-panel "Review
	// comments" section (via its externalComments prop), not a side card.
	assertContains(t, page, "Thanks for the patch!", "PR conversation comment missing")

	// --- 5. pull_request_review approved → "approved" chip ------------------
	approval := prReviewBody("submitted", prNumber, 800001, "approved",
		"LGTM", "octo-reviewer", headSHA, repoID)
	postWebhook(t, srv, webhookSecret, "pull_request_review", approval, http.StatusOK)
	page = getReviewPage(t, srv, ns, ghRepoName, reviewID)
	// Formal reviews now render as review-anchored comments with a state chip in
	// the diff-viewer's review-comments section, not a side "Reviews" card.
	assertContains(t, page, "approved", `"approved" review state missing after approving review`)

	// --- 6. Write-back: comment (echo-dedup), then merge (squash) -----------
	commentBefore := countPRComments(t, srv, repoQual, reviewID, prNumber)
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID+"/pr/comment",
		map[string]any{"body": "Merging now."}, nil)
	commentAfterWB := countPRComments(t, srv, repoQual, reviewID, prNumber)
	if commentAfterWB != commentBefore+1 {
		t.Fatalf("after /pr/comment: comment count = %d; want %d (one new gitstack-origin row)",
			commentAfterWB, commentBefore+1)
	}
	// The provider-created comment id is deterministic in local mode:
	// fnv64a("pr-comment/" + full body). Replay that exact comment as the GitHub
	// echo (issue_comment created with the same id) → it must reconcile to the
	// SAME row, not create a second one.
	full := "Merging now."
	echoID := localRepoIDLike("pr-comment", full)
	echo := issueCommentBody("created", prNumber, echoID, full, "gitstack[bot]", repoID, true)
	postWebhook(t, srv, webhookSecret, "issue_comment", echo, http.StatusOK)
	commentAfterEcho := countPRComments(t, srv, repoQual, reviewID, prNumber)
	if commentAfterEcho != commentAfterWB {
		t.Fatalf("after echo issue_comment: comment count = %d; want %d (echo must dedup, not duplicate)",
			commentAfterEcho, commentAfterWB)
	}

	// --- Write-back: new inline review comment renders on the page ----------
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID+"/pr/inline-comment",
		map[string]any{
			"commit_id": headSHA,
			"path":      "widget.txt",
			"line":      1,
			"side":      "RIGHT",
			"body":      "Please rename this.",
		}, nil)
	page = getReviewPage(t, srv, ns, ghRepoName, reviewID)
	assertContains(t, page, "Please rename this.", "new inline review comment did not render after write-back")

	// Merge (squash). The provider stub records the call; the merged→landed
	// transition is owned by the subsequent pull_request closed/merged webhook.
	var mergeResp struct {
		SHA string `json:"sha"`
	}
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID+"/pr/merge",
		map[string]any{"merge_method": "squash"}, &mergeResp)
	if mergeResp.SHA == "" {
		t.Fatalf("/pr/merge returned empty sha")
	}

	merged := prEventBody("closed", prPayload{
		Number: prNumber, ID: 900000 + prNumber, Title: "Add a widget",
		State: "closed", Merged: true, MergedAt: time.Now().UTC().Format(time.RFC3339),
		HeadRef: "feature/widget", HeadSHA: headSHA, BaseRef: "main", BaseSHA: baseSHA,
		MergeCommitSHA: mergeResp.SHA, HTMLURL: prHTMLURL(ghOwner, ghRepoName, prNumber),
	}, repoID)
	postWebhook(t, srv, webhookSecret, "pull_request", merged, http.StatusOK)

	if st := reviewStatusFrom(t, srv, repoQual, reviewID); st != "landed" {
		t.Fatalf("after merged webhook: review status = %q; want landed", st)
	}
	if refExists(ghBareGitStackPath(t, srv, ns, ghRepoName), fmt.Sprintf("refs/heads/gh-pr/%d", prNumber)) {
		t.Fatalf("gh-pr/%d ref was not pruned after merge", prNumber)
	}

	// --- 7. Eject: a fresh PR-synced review detaches and does not re-adopt --
	const ejectPR = 13
	ejectReviewID := setUpSecondPR(t, srv, webhookSecret, ns, ghOwner, ghRepoName,
		repoID, clone, baseSHA, ejectPR)

	var ejectResp struct {
		OK     bool   `json:"ok"`
		Branch string `json:"branch"`
	}
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+ejectReviewID+"/eject", nil, &ejectResp)
	if !ejectResp.OK {
		t.Fatalf("/eject returned ok=false")
	}
	if got := reviewOrigin(t, srv, repoQual, ejectReviewID); got != "" {
		t.Fatalf("after eject: review Origin = %q; want empty (native)", got)
	}
	if strings.HasPrefix(ejectResp.Branch, "gh-pr/") || ejectResp.Branch == "" {
		t.Fatalf("after eject: branch = %q; want a non gh-pr/* native branch", ejectResp.Branch)
	}

	// A later synchronize on the same PR must NOT re-adopt the ejected review.
	ejectHead := buildGitHubSidePRHead(t, ghBare, clone, baseSHA, ejectPR) // advance head
	sync := prEventBody("synchronize", prPayload{
		Number: ejectPR, ID: 900000 + ejectPR, Title: "Eject me", State: "open",
		HeadRef: "feature/eject", HeadSHA: ejectHead, BaseRef: "main", BaseSHA: baseSHA,
		HTMLURL: prHTMLURL(ghOwner, ghRepoName, ejectPR),
	}, repoID)
	postWebhook(t, srv, webhookSecret, "pull_request", sync, http.StatusOK)
	if got := reviewOrigin(t, srv, repoQual, ejectReviewID); got != "" {
		t.Fatalf("after post-eject synchronize: review Origin = %q; want empty (no re-adopt)", got)
	}

	// --- 8. Split guard: 409 pr_synced_review on a PR-synced review ----------
	status, body := apiPostRawTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID+"/split",
		map[string]any{"at_commit_sha": headSHA, "new_title": "nope"})
	if status != http.StatusConflict {
		t.Fatalf("/split on PR-synced review: status = %d; want 409\nbody=%s", status, body)
	}
	assertContains(t, body, "pr_synced_review", "split guard error code missing")
}

// setUpSecondPR opens a second PR, materializes it, and returns its review id.
func setUpSecondPR(t *testing.T, srv *prSyncServer, secret, ns, ghOwner, ghRepoName string,
	repoID int64, clone, baseSHA string, number int) string {
	t.Helper()
	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	headSHA := buildGitHubSidePRHead(t, ghBare, clone, baseSHA, number)
	body := prEventBody("opened", prPayload{
		Number: number, ID: int64(900000 + number), Title: "Eject me", State: "open",
		HeadRef: "feature/eject", HeadSHA: headSHA, HeadRepoFullName: ghOwner + "/" + ghRepoName,
		BaseRef: "main", BaseSHA: baseSHA,
		HTMLURL: prHTMLURL(ghOwner, ghRepoName, number),
	}, repoID)
	postWebhook(t, srv, secret, "pull_request", body, http.StatusOK)
	repoQual := ns + "/" + ghRepoName
	return waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", number))
}

// =====================================================================
// Dedicated server harness
// =====================================================================

type prSyncServer struct {
	url        string
	apiURL     string
	token      string
	adminToken string // site admin (minted with --admin) for the github-link admin API
	home       string // dedicated HOME — own gs creds, NEVER the shared suite home
	ghRoot     string // local GitHub App repo root
	dataDir    string // GitStack data dir (its database and repo caches)
	proc       *serverProc
}

func bootPRSyncServer(t *testing.T, webhookSecret string) *prSyncServer {
	t.Helper()
	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	ghRoot := filepath.Join(dataDir, "github")
	dbURL := serverDB(t, dataDir)

	envFile := filepath.Join(home, "server.env")

	var url, token, adminToken string
	proc, err := bootOnFreePort(func(port int) ([]string, string, error) {
		url = fmt.Sprintf("http://127.0.0.1:%d", port)

		envBody := strings.Join(append([]string{
			"GITSTACK_PUBLIC_URL=" + url,
			"GITSTACK_LISTEN=" + fmt.Sprintf("127.0.0.1:%d", port),
			"GITSTACK_SOCKET=" + filepath.Join(dataDir, "server.sock"),
			"GITSTACK_SECRET_KEY=pr-sync-integration-secret-key",
			"GITSTACK_DATABASE_URL=" + dbURL,
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			"GITSTACK_GH_APP_MODE=local",
			"GITSTACK_GH_APP_LOCAL_REPO_ROOT=" + ghRoot,
			"GITSTACK_GH_APP_WEBHOOK_SECRET=" + webhookSecret,
			// Process webhooks synchronously so these end-to-end assertions observe
			// each delivery's effect immediately (production default is async).
			"GITSTACK_GH_WEBHOOK_SYNC=true",
			// pr_fork_checks_test.go's webhook builder listens on this machine.
			"GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=true",
			// No demo repo: seeding is most of a cold boot.
			"GITSTACK_SEED_DEMO=false",
		}, storageEnv(dataDir)...), "\n")
		if err := os.WriteFile(envFile, []byte(envBody), 0o600); err != nil {
			return nil, "", fmt.Errorf("write server env: %w", err)
		}

		// Mint device tokens BEFORE serve (the server reads the users store once
		// at boot; tokens minted afterwards are invisible to it). prsync-admin
		// is a site admin: setGitHubLink drives the admin github-link API as it.
		token = mintTokenWithEnv(t, envFile, "prsync")
		adminToken = mintTokenWithEnv(t, envFile, "prsync-admin", "--admin")

		return append(os.Environ(), "HOME="+home, "GITSTACK_ENV_FILE="+envFile), url, nil
	})
	if err != nil {
		t.Fatalf("pr-sync server not ready: %v", err)
	}
	t.Cleanup(proc.stop)

	// Seed credentials into our OWN dedicated HOME so `git clone`/`git push`
	// against this server find the token. Critically NOT the shared suite home:
	// persist-gs-creds writes $HOME/.config/gs/config, and clobbering the shared
	// alice creds would repoint every other suite test at this (soon-dead)
	// server. All git/gs commands for this server therefore run with HOME=home.
	if err := persistGSCredsWithEnv(t, envFile, home, url, token); err != nil {
		t.Fatalf("persist creds: %v", err)
	}

	return &prSyncServer{
		url: url, apiURL: url + "/api/v1", token: token, adminToken: adminToken,
		home: home, ghRoot: ghRoot, dataDir: dataDir, proc: proc,
	}
}

func mintTokenWithEnv(t *testing.T, envFile, handle string, extra ...string) string {
	t.Helper()
	token, err := mintToken(append(os.Environ(), "GITSTACK_ENV_FILE="+envFile), handle, extra...)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func persistGSCredsWithEnv(t *testing.T, envFile, home, url, token string) error {
	t.Helper()
	cmd := exec.Command(binServer, "dev", "persist-gs-creds", "--server", url, "--token", token)
	cmd.Env = append(os.Environ(), "GITSTACK_ENV_FILE="+envFile, "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w\n%s", err, out)
	}
	return nil
}

// setGitHubLink configures the repo's GitHubLink through the running server's
// admin API (PUT /api/v1/admin/repos/{ns}/{name}/github-link) as the suite's
// bootstrap admin — the same write path an operator uses, so the live server
// applies the write itself and no second process ever touches its SQLite DB.
func setGitHubLink(t *testing.T, srv *prSyncServer, ns, name string, link registry.GitHubLink) {
	t.Helper()
	apiPutTo(t, srv, srv.adminToken, "/admin/repos/"+ns+"/"+name+"/github-link", map[string]any{
		"owner": link.Owner, "repo": link.Repo,
		"repo_id": link.RepoID, "installation_id": link.InstallationID,
		"mirror_enabled":     link.MirrorEnabled,
		"allow_merge_commit": link.AllowMergeCommit,
		"allow_squash_merge": link.AllowSquashMerge,
		"allow_rebase_merge": link.AllowRebaseMerge,
	}, nil)
}

// =====================================================================
// PR-head / git fixtures
// =====================================================================

// buildGitHubSidePRHead imports the base commit into the GitHub-side bare,
// layers a one-file change on top, and creates refs/pull/<n>/head pointing at
// the new commit. The materializer's `git fetch <ghBare> +refs/pull/<n>/head:...`
// then succeeds against this local path with no network. Returns the head SHA.
func buildGitHubSidePRHead(t *testing.T, ghBare, gitstackClone, baseSHA string, number int) string {
	t.Helper()
	if _, err := os.Stat(ghBare); err != nil {
		// The local GitHub repo bare is created lazily here (the local-create
		// flow isn't used in this test). git init --bare is enough.
		if err := os.MkdirAll(filepath.Dir(ghBare), 0o755); err != nil {
			t.Fatalf("mkdir gh bare parent: %v", err)
		}
		mustRun(t, "", "git", "init", "-q", "--bare", ghBare)
	}
	// Bring the base commit object into the GitHub-side bare so we can commit on
	// top of it. Fetch it directly from the clone (a local path).
	mustRun(t, "", "git", "--git-dir", ghBare, "fetch", "-q", gitstackClone, baseSHA)

	// Build a commit with a unique file per PR number so each PR has a distinct
	// head tree (a real one-file diff on top of the base tree). The file name is
	// "widget.txt" for the primary PR (#12) and "widget-<n>.txt" otherwise, so
	// the primary review's diff asserts on the stable "widget.txt" name.
	file := "widget.txt"
	if number != 12 {
		file = fmt.Sprintf("widget-%d.txt", number)
	}
	blob := strings.TrimSpace(gitStdin(t, ghBare,
		[]byte(fmt.Sprintf("widget %d\n", number)), "hash-object", "-w", "--stdin"))
	headTree := treePlusFile(t, ghBare, baseSHA, file, blob)
	commit := strings.TrimSpace(gitWithEnv(t, ghBare,
		[]string{
			"GIT_AUTHOR_NAME=Octo", "GIT_AUTHOR_EMAIL=octo@example.com",
			"GIT_AUTHOR_DATE=2024-01-20T09:00:00Z",
			"GIT_COMMITTER_NAME=Octo", "GIT_COMMITTER_EMAIL=octo@example.com",
			"GIT_COMMITTER_DATE=2024-01-20T09:00:00Z",
		},
		"commit-tree", headTree, "-p", baseSHA, "-m", fmt.Sprintf("PR #%d head", number)))
	ref := fmt.Sprintf("refs/pull/%d/head", number)
	mustRun(t, "", "git", "--git-dir", ghBare, "update-ref", ref, commit)
	return commit
}

// treePlusFile returns a tree SHA equal to baseSHA's tree plus one added file
// (path→blob). It uses a temporary index in the bare repo.
func treePlusFile(t *testing.T, bare, baseSHA, path, blob string) string {
	t.Helper()
	idx := filepath.Join(t.TempDir(), "index")
	env := []string{"GIT_INDEX_FILE=" + idx}
	gitWithEnv(t, bare, env, "read-tree", baseSHA+"^{tree}")
	gitWithEnv(t, bare, env, "update-index", "--add", "--cacheinfo", "100644", blob, path)
	return strings.TrimSpace(gitWithEnv(t, bare, env, "write-tree"))
}

// =====================================================================
// Webhook payload builders
// =====================================================================

type prPayload struct {
	Number           int
	ID               int64
	Title            string
	Body             string
	State            string
	Merged           bool
	HeadRef          string
	HeadSHA          string
	HeadRepoFullName string
	BaseRef          string
	BaseSHA          string
	AuthorLogin      string
	HTMLURL          string
	MergeCommitSHA   string
	MergedAt         string
	ClosedAt         string
	// Reviewers are the PR's requested reviewers (GitHub always sends the
	// list; none encodes as []).
	Reviewers []prReviewerRef
}

// prReviewerRef is one requested_reviewers entry.
type prReviewerRef struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// requestedReviewersJSON is a payload's requested_reviewers value: [] for
// none, like GitHub.
func requestedReviewersJSON(in []prReviewerRef) []prReviewerRef {
	if in == nil {
		return []prReviewerRef{}
	}
	return in
}

func prEventBody(action string, p prPayload, repoID int64) []byte {
	m := map[string]any{
		"action": action,
		"pull_request": map[string]any{
			"number": p.Number, "id": p.ID, "title": p.Title, "body": p.Body,
			"state": p.State, "merged": p.Merged,
			"user": map[string]any{"login": p.AuthorLogin},
			"head": map[string]any{
				"ref": p.HeadRef, "sha": p.HeadSHA,
				"repo": map[string]any{"full_name": p.HeadRepoFullName},
			},
			"base":                map[string]any{"ref": p.BaseRef, "sha": p.BaseSHA},
			"html_url":            p.HTMLURL,
			"merge_commit_sha":    p.MergeCommitSHA,
			"merged_at":           p.MergedAt,
			"closed_at":           p.ClosedAt,
			"updated_at":          "2024-01-20T12:00:00Z",
			"requested_reviewers": requestedReviewersJSON(p.Reviewers),
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	}
	return mustJSON(m)
}

// checkRunBody is a check_run delivery for a run in a check suite on
// branch of the repo, as GitHub sends one for a push or a same-repo pull
// request (a fork's suite has no head branch, and its runs never count for
// a required check).
func checkRunBody(name, headSHA, branch, status, conclusion string, repoID int64) []byte {
	return mustJSON(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": 555001, "name": name, "head_sha": headSHA,
			"status": status, "conclusion": conclusion,
			"completed_at": "2024-01-20T12:05:00Z",
			"check_suite":  map[string]any{"id": 555000, "head_branch": branch, "pull_requests": []any{}},
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	})
}

func issueCommentBody(action string, prNum int, commentID int64, body, login string, repoID int64, isPR bool) []byte {
	issue := map[string]any{"number": prNum}
	if isPR {
		issue["pull_request"] = map[string]any{"url": "https://example/pr"}
	}
	return mustJSON(map[string]any{
		"action": action,
		"issue":  issue,
		"comment": map[string]any{
			"id": commentID, "body": body,
			"user":       map[string]any{"login": login},
			"created_at": "2024-01-20T11:00:00Z", "updated_at": "2024-01-20T11:00:00Z",
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	})
}

func prReviewBody(action string, prNum int, reviewID int64, state, body, login, commitID string, repoID int64) []byte {
	return mustJSON(map[string]any{
		"action": action,
		"review": map[string]any{
			"id": reviewID, "state": state, "body": body,
			"user":      map[string]any{"login": login},
			"commit_id": commitID, "submitted_at": "2024-01-20T11:30:00Z",
		},
		"pull_request": map[string]any{"number": prNum},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	})
}

// =====================================================================
// HTTP helpers (dedicated server)
// =====================================================================

func postWebhook(t *testing.T, srv *prSyncServer, secret, event string, body []byte, wantStatus int) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.url+"/hooks/github", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", signHMAC(secret, body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("webhook %s: %v", event, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != wantStatus {
		t.Fatalf("webhook %s: status = %d; want %d\nbody=%s", event, res.StatusCode, wantStatus, raw)
	}
}

func signHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// localRepoIDLike replicates githubapp.localRepoID (unexported): fnv64a over
// "owner/name", masked to a positive int64. Used both for the repo id in
// payloads and for the deterministic local-provider comment id (echo dedup).
func localRepoIDLike(owner, name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(owner + "/" + name))
	return int64(h.Sum64() & 0x7fffffffffffffff)
}

func apiPostTo(t *testing.T, srv *prSyncServer, token, path string, body, out any) string {
	t.Helper()
	return apiSendTo(t, srv, http.MethodPost, token, path, body, out)
}

func apiPutTo(t *testing.T, srv *prSyncServer, token, path string, body, out any) string {
	t.Helper()
	return apiSendTo(t, srv, http.MethodPut, token, path, body, out)
}

func apiSendTo(t *testing.T, srv *prSyncServer, method, token, path string, body, out any) string {
	t.Helper()
	return apiAt(t, srv.apiURL, method, token, path, body, out)
}

func apiPostRawTo(t *testing.T, srv *prSyncServer, token, path string, body any) (int, string) {
	t.Helper()
	return apiRawAt(t, srv.apiURL, http.MethodPost, token, path, body)
}

func apiGetTo(t *testing.T, srv *prSyncServer, token, path string, out any) string {
	t.Helper()
	return apiAt(t, srv.apiURL, http.MethodGet, token, path, nil, out)
}

// getReviewPage fetches the HTML review page using a dev-login session cookie
// (HTML routes are cookie-authed, unlike the bearer-authed JSON API).
func getReviewPage(t *testing.T, srv *prSyncServer, ns, name, reviewID string) string {
	t.Helper()
	sid := devLoginCookie(t, srv, "prsync")
	url := srv.url + "/" + ns + "/" + name + "/reviews/" + reviewID
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get review page: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("review page %s: status = %d\n%s", url, res.StatusCode, raw)
	}
	return string(raw)
}

func devLoginCookie(t *testing.T, srv *prSyncServer, handle string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.url+"/auth/dev/login",
		strings.NewReader(fmt.Sprintf(`{"handle":%q}`, handle)))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("dev login: %v", err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	for _, c := range res.Cookies() {
		if c.Name == sessions.CookieName {
			return c.Value
		}
	}
	t.Fatalf("dev login: no %s cookie", sessions.CookieName)
	return ""
}

// =====================================================================
// Assertion / projection helpers
// =====================================================================

// waitForReviewOnBranch polls the reviews list until a review whose branch_name
// matches appears, and returns its id. The materializer runs synchronously in
// the webhook handler, so one pass is usually enough; we poll briefly to avoid
// flakiness. The list endpoint does not expose origin/origin_ref, but it does
// expose branch_name, and the materializer parks PR-synced reviews on gh-pr/<n>
// — so branch_name uniquely identifies a freshly-materialized PR review.
func waitForReviewOnBranch(t *testing.T, srv *prSyncServer, repoQual, branch string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var out struct {
			Reviews []struct {
				ReviewID   string `json:"review_id"`
				BranchName string `json:"branch_name"`
			} `json:"reviews"`
		}
		apiGetTo(t, srv, srv.token, repoBase(repoQual)+"/reviews", &out)
		for _, r := range out.Reviews {
			if r.BranchName == branch {
				return r.ReviewID
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no review on branch %q found for %s", branch, repoQual)
	return ""
}

func reviewAggregate(t *testing.T, srv *prSyncServer, repoQual, reviewID string) map[string]any {
	t.Helper()
	var out map[string]any
	apiGetTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID, &out)
	return out
}

func reviewOrigin(t *testing.T, srv *prSyncServer, repoQual, reviewID string) string {
	t.Helper()
	agg := reviewAggregate(t, srv, repoQual, reviewID)
	if v, ok := agg["origin"].(string); ok {
		return v
	}
	return ""
}

func reviewBranch(t *testing.T, srv *prSyncServer, repoQual, reviewID string) string {
	t.Helper()
	agg := reviewAggregate(t, srv, repoQual, reviewID)
	if v, ok := agg["branch_name"].(string); ok {
		return v
	}
	return ""
}

func reviewStatusFrom(t *testing.T, srv *prSyncServer, repoQual, reviewID string) string {
	t.Helper()
	agg := reviewAggregate(t, srv, repoQual, reviewID)
	if v, ok := agg["status"].(string); ok {
		return v
	}
	return ""
}

// countPRComments returns the number of PR conversation comments shown on the
// review page. The API does not expose the PR comment list directly, so we
// scrape the rendered HTML and regex-count distinct gh-conv-<id> markers.
func countPRComments(t *testing.T, srv *prSyncServer, repoQual, reviewID string, prNum int) int {
	t.Helper()
	page := getReviewPage(t, srv, repoQualNS(repoQual), repoQualName(repoQual), reviewID)
	// Conversation comments flow into the diff-viewer as synthetic comments with
	// ids "gh-conv-<github id>". Each id appears more than once in the page now
	// (the widget's props JSON plus the left-rail "#review-comment-<id>" shortcut),
	// so count *distinct* ids to measure the number of PR conversation comments.
	re := regexp.MustCompile(`gh-conv-[0-9]+`)
	seen := map[string]struct{}{}
	for _, id := range re.FindAllString(page, -1) {
		seen[id] = struct{}{}
	}
	return len(seen)
}

func repoQualNS(q string) string   { return strings.SplitN(q, "/", 2)[0] }
func repoQualName(q string) string { return strings.SplitN(q, "/", 2)[1] }

// ghBareGitStackPath is the GitStack server's cache of the repo, synced,
// for branch-ref assertions.
func ghBareGitStackPath(t *testing.T, srv *prSyncServer, ns, name string) string {
	t.Helper()
	return serverBare(t, gitServer{dataDir: srv.dataDir, url: srv.url, token: srv.adminToken}, ns, name)
}

// =====================================================================
// Low-level git + misc helpers
// =====================================================================

func mustRun(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// mustRunHome is mustRun with an explicit HOME (and GIT_TERMINAL_PROMPT=0) so
// git uses the dedicated server's credential helper, not the shared suite home.
func mustRunHome(t *testing.T, home, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "HOME="+home, "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

func gitStdin(t *testing.T, bare string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Stdin = strings.NewReader(string(stdin))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func gitWithEnv(t *testing.T, bare string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// pushBaseBranch pushes the current branch to main on the dedicated server,
// using a HOME that carries our persisted creds.
func pushBaseBranch(t *testing.T, srv *prSyncServer, clone string) {
	t.Helper()
	mustRunHome(t, srv.home, clone, "git", "push", "-q", "origin", "HEAD:main")
}

func assertContains(t *testing.T, haystack, needle, msg string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("%s: missing %q", msg, needle)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func prHTMLURL(owner, repo string, n int) string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, n)
}
