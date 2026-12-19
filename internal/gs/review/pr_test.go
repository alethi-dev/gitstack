package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const prTip = "3333333333333333333333333333333333333333"

// prStub serves R65 of grind/tui, which mirrors GitHub pull request #180,
// with its discussion among its comments when gs asks with pr_comments=1.
// It records the paths gs posts to and their bodies.
func prStub(t *testing.T) (*client, map[string]map[string]any) {
	t.Helper()
	posted := map[string]map[string]any{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65", func(w http.ResponseWriter, r *http.Request) {
		agg := map[string]any{
			"review_id": "R65", "origin": "github-pr", "origin_ref": "180",
			"patchsets": []map[string]any{{"num": 1, "kind": "initial", "tip_sha": anchorTip1}, {"num": 2, "kind": "revised", "tip_sha": prTip}},
			"comments":  []map[string]any{},
		}
		if r.URL.Query().Get("pr_comments") == "1" {
			agg["comments"] = []map[string]any{
				{"comment_id": "gh-conv-11", "body": "summary", "author": map[string]any{"handle": "greptile", "name": "greptile"}, "anchor": map[string]any{"kind": "review"}},
				{"comment_id": "gh-rc-21", "body": "P2: ignore build/", "author": map[string]any{"handle": "greptile", "name": "greptile"},
					"anchor":  map[string]any{"kind": "line", "file": ".gitignore", "start_line": 3, "end_line": 3},
					"display": map[string]any{"status": "active", "file": ".gitignore", "start_line": 3, "end_line": 3}},
				{"comment_id": "gh-rc-22", "parent_id": "gh-rc-21", "body": "Valid, fixed", "author": map[string]any{"handle": "contrib", "name": "contrib"}},
			}
		}
		_ = json.NewEncoder(w).Encode(agg)
	})
	record := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			posted[r.URL.Path] = body
			_, _ = w.Write([]byte(answer))
		}
	}
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65/submit", record(`{"pr_comment":{"pr_number":180,"kind":"comment"}}`))
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65/pr/review", record(`{"state":"approved"}`))
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65/pr/reply", record(`{"ok":true}`))
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65/pr/comment", record(`{"ok":true}`))
	cfg, _ := newStub(t, mux)
	return &client{cfg: cfg}, posted
}

func prOpts(out *bytes.Buffer) Options {
	return Options{RepoName: "grind/tui", ReviewID: "R65", Stdout: out}
}

func TestCommentsListThePullRequestsDiscussion(t *testing.T) {
	c, _ := prStub(t)
	var out bytes.Buffer
	if err := runComments(context.Background(), c, prOpts(&out)); err != nil {
		t.Fatal(err)
	}
	want := "gh-conv-11\topen\tgreptile\t\tsummary\n" +
		"gh-rc-21\topen\tgreptile\t.gitignore:3\tP2: ignore build/\n" +
		"gh-rc-21/reply\tcontrib\tValid, fixed\n"
	if got := strings.ReplaceAll(out.String(), "greptile (greptile)", "greptile"); got != want {
		t.Errorf("comments =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestShowNamesThePullRequest(t *testing.T) {
	c, _ := prStub(t)
	var out bytes.Buffer
	opts := prOpts(&out)
	opts.Workdir = t.TempDir()
	if err := runShow(context.Background(), c, opts); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mirrors: GitHub pull request #180", "comments: 3 (2 unresolved threads)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show is missing %q:\n%s", want, out.String())
		}
	}
}

func TestCommentSaysItWentToGitHub(t *testing.T) {
	c, posted := prStub(t)
	var out bytes.Buffer
	opts := prOpts(&out)
	opts.Message = "please rename"
	if err := runComment(context.Background(), c, opts); err != nil {
		t.Fatal(err)
	}
	if posted["/api/v1/repos/grind/tui/reviews/R65/submit"] == nil {
		t.Fatal("no submit")
	}
	if got := out.String(); got != "commented on GitHub pull request #180 (R65)\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestApproveOnAPullRequestGoesToGitHub(t *testing.T) {
	c, posted := prStub(t)
	var out bytes.Buffer
	if err := runLGTM(context.Background(), c, prOpts(&out)); err != nil {
		t.Fatal(err)
	}
	got := posted["/api/v1/repos/grind/tui/reviews/R65/pr/review"]
	if got["event"] != "APPROVE" || got["commit_id"] != prTip {
		t.Errorf("pr/review body = %v", got)
	}
	if posted["/api/v1/repos/grind/tui/reviews/R65/submit"] != nil {
		t.Error("the approval was also submitted as a native LGTM")
	}
	if out.String() != "approved R65 (GitHub pull request #180)\n" {
		t.Errorf("stdout = %q", out.String())
	}

	opts := prOpts(&out)
	opts.Patchset = 1
	if err := runLGTM(context.Background(), c, opts); err == nil || !strings.Contains(err.Error(), "latest commits") {
		t.Errorf("approving an older patchset: %v", err)
	}
}

func TestRequestChanges(t *testing.T) {
	c, posted := prStub(t)
	var out bytes.Buffer
	opts := prOpts(&out)
	if err := runRequestChanges(context.Background(), c, opts); err == nil {
		t.Error("request-changes with no message went through")
	}
	opts.Message = "handle the empty case"
	if err := runRequestChanges(context.Background(), c, opts); err != nil {
		t.Fatal(err)
	}
	got := posted["/api/v1/repos/grind/tui/reviews/R65/pr/review"]
	if got["event"] != "REQUEST_CHANGES" || got["body"] != "handle the empty case" || got["commit_id"] != prTip {
		t.Errorf("pr/review body = %v", got)
	}
	if out.String() != "requested changes on R65 (GitHub pull request #180)\n" {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestRequestChangesRefusesAReviewOfGitStacksOwn(t *testing.T) {
	c, _ := anchorStub(t)
	err := runRequestChanges(context.Background(), c, Options{RepoName: "demo/web", ReviewID: "R2", Message: "x", Stdout: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "R2 is not a pull request") {
		t.Errorf("err = %v", err)
	}
}

func TestReplyAndResolveOnPullRequestThreads(t *testing.T) {
	c, posted := prStub(t)
	var out bytes.Buffer
	opts := prOpts(&out)
	opts.Message = "thanks"

	opts.ThreadID = "gh-rc-21"
	if err := runReply(context.Background(), c, opts); err != nil {
		t.Fatal(err)
	}
	if got := posted["/api/v1/repos/grind/tui/reviews/R65/pr/reply"]; got["root_id"] != "gh-rc-21" || got["body"] != "thanks" {
		t.Errorf("pr/reply body = %v", got)
	}

	// GitHub's conversation has no threads: a reply is a new comment.
	opts.ThreadID = "gh-conv-11"
	if err := runReply(context.Background(), c, opts); err != nil {
		t.Fatal(err)
	}
	if got := posted["/api/v1/repos/grind/tui/reviews/R65/pr/comment"]; got["body"] != "thanks" {
		t.Errorf("pr/comment body = %v", got)
	}

	if err := runResolve(context.Background(), c, opts); err == nil || !strings.Contains(err.Error(), "resolve it there") {
		t.Errorf("resolve: %v", err)
	}
}

func TestGitHubAuthRefusalSaysWhereToConnect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/grind/tui/reviews/R65/pr/comment", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"github_user_auth_required","message":"Connect your GitHub account to post to GitHub as yourself.","details":{"auth_url":"/github/app/user/start?next=%2Fgrind"}}}`))
	})
	cfg, _ := newStub(t, mux)
	opts := prOpts(&bytes.Buffer{})
	opts.ThreadID, opts.Message = "gh-conv-11", "x"
	err := runReply(context.Background(), &client{cfg: cfg}, opts)
	if err == nil || !strings.Contains(err.Error(), "next: open "+cfg.Server+"/github/app/user/start?next=%2Fgrind") {
		t.Errorf("err = %v", err)
	}
}
