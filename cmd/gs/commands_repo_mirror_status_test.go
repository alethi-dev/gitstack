package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

func renderMirrorStatus(status *mirrorStatusResponse) string {
	var buf bytes.Buffer
	printMirrorStatus(render.New(&buf, render.Options{Plain: true}), "dev", "repo", status)
	return buf.String()
}

func mirrorStatusFixture(refs ...mirrorRefStatus) *mirrorStatusResponse {
	s := &mirrorStatusResponse{Refs: refs}
	s.GitHubMirror.Owner = "dev"
	s.GitHubMirror.Repo = "upstream"
	return s
}

// With GitHub unread, a row whose forge_sha differs from the last-pushed sha
// is stale: the forge moved the branch but the mirror never received it
// (issue #243). It must render as stale with both short SHAs.
func TestPrintMirrorStatusStaleRow(t *testing.T) {
	s := mirrorStatusFixture(mirrorRefStatus{
		Ref: "refs/heads/main", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		At: "2026-07-14T02:00:00Z", ForgeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	s.GitHubChecked = false
	out := renderMirrorStatus(s)
	for _, want := range []string{"stale", "aaaaaaa", "bbbbbbb", "GitHub could not be read"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ok") {
		t.Errorf("stale row rendered ok:\n%s", out)
	}
}

// With GitHub unread, a branch that exists on the forge but was never pushed
// renders distinctly.
func TestPrintMirrorStatusNeverPushedRow(t *testing.T) {
	s := mirrorStatusFixture(mirrorRefStatus{
		Ref: "refs/heads/feature", ForgeSHA: "cccccccccccccccccccccccccccccccccccccccc",
	})
	s.GitHubChecked = false
	out := renderMirrorStatus(s)
	for _, want := range []string{"never pushed", "feature", "ccccccc", "GitHub could not be read"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// A row in agreement with the forge and GitHub renders ok with no hint.
func TestPrintMirrorStatusInSyncRow(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/main", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		At: "2026-07-14T02:00:00Z", ForgeSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		GitHubSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}))
	if !strings.Contains(out, "ok") || strings.Contains(out, "stale") {
		t.Errorf("in-sync row did not render ok:\n%s", out)
	}
	if strings.Contains(out, "resync-github") {
		t.Errorf("in-sync row triggered the resync hint:\n%s", out)
	}
}

// User-facing copy rule: no em or en dashes anywhere in the output.
func TestPrintMirrorStatusNoDashes(t *testing.T) {
	out := renderMirrorStatus(mirrorStatusFixture(
		mirrorRefStatus{Ref: "refs/heads/main", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ForgeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		mirrorRefStatus{Ref: "refs/heads/feature", ForgeSHA: "cccccccccccccccccccccccccccccccccccccccc"},
	))
	if strings.ContainsAny(out, "\u2014\u2013") {
		t.Errorf("output contains an em or en dash:\n%s", out)
	}
}

// A failure GitHub's branch protection caused prints the server's hint and
// no resync suggestion: a resync can't get past the protection (#297).
func TestPrintMirrorStatusProtectedRow(t *testing.T) {
	out := renderMirrorStatus(mirrorStatusFixture(mirrorRefStatus{
		Ref: "refs/heads/main", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", At: "2026-07-14T02:00:00Z",
		Error: "remote: error: GH006: Protected branch update failed", Protected: true,
		Hint: "GitHub's branch protection on main refuses GitStack's pushes.",
	}))
	for _, want := range []string{"failing", "GH006", "branch protection on main refuses"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "resync-github") {
		t.Errorf("protected failure suggested a resync:\n%s", out)
	}
}

func checkedFixture(refs ...mirrorRefStatus) *mirrorStatusResponse {
	s := mirrorStatusFixture(refs...)
	s.GitHubChecked = true
	return s
}

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"
)

// The reported bug: a deploy branch pushed to GitHub directly has no push
// record, but GitHub and GitStack agree. With GitHub's live tip it reads ok,
// noted as updated outside GitStack, and suggests nothing.
func TestPrintMirrorStatusCheckedBranchPushedOutsideGitStack(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/production", ForgeSHA: shaC, GitHubSHA: shaC,
	}))
	if !strings.Contains(out, "ok      production ccccccc") || !strings.Contains(out, "updated outside GitStack") {
		t.Errorf("want production ok and noted as updated outside GitStack:\n%s", out)
	}
	if strings.Contains(out, "missing") || strings.Contains(out, "resync-github") {
		t.Errorf("in-sync branch reported missing or suggested a resync:\n%s", out)
	}
}

// Missing (not on GitHub) and stale (GitHub still at the last pushed tip)
// are safe to resync, and the hint says the resync leaves changed branches
// alone.
func TestPrintMirrorStatusCheckedMissingAndStale(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(
		mirrorRefStatus{Ref: "refs/heads/feature", ForgeSHA: shaC},
		mirrorRefStatus{Ref: "refs/heads/main", SHA: shaA, ForgeSHA: shaB, GitHubSHA: shaA},
	))
	for _, want := range []string{
		"missing feature ccccccc not on GitHub",
		"stale   main GitHub has aaaaaaa, GitStack has bbbbbbb",
		"next: gs repo resync-github   (catches GitHub up; leaves branches changed on GitHub alone)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// A rollback on GitHub: GitHub's tip is neither GitStack's nor the last one
// gs pushed. It reads as moved, with no plain resync suggestion; the only
// hint names --force for that branch.
func TestPrintMirrorStatusCheckedMovedOnGitHub(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/production", SHA: shaB, ForgeSHA: shaB, GitHubSHA: shaA, GitHubMoved: true,
	}))
	for _, want := range []string{
		"moved   production GitHub has aaaaaaa, GitStack has bbbbbbb; changed outside GitStack, so gs leaves it",
		"keep GitHub's version:   gs repo pull-github --force production",
		"keep GitStack's version: gs repo resync-github --force production",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "catches GitHub up") {
		t.Errorf("moved branch got a plain resync suggestion:\n%s", out)
	}
}

// A server that could not read GitHub says so, falls back to the push
// records, and does not suggest a resync it would refuse.
func TestPrintMirrorStatusGitHubUnreadable(t *testing.T) {
	s := mirrorStatusFixture(mirrorRefStatus{Ref: "refs/heads/feature", ForgeSHA: shaC})
	s.GitHubChecked = false
	out := renderMirrorStatus(s)
	if !strings.Contains(out, "never pushed to the mirror") || !strings.Contains(out, "GitHub could not be read") {
		t.Errorf("want the push-record fallback plus the unreadable note:\n%s", out)
	}
	if strings.Contains(out, "next: gs repo resync-github") {
		t.Errorf("suggested a resync the server would refuse:\n%s", out)
	}
}

func TestPrintResyncResultListsSkipped(t *testing.T) {
	var buf bytes.Buffer
	printResyncResult(render.New(&buf, render.Options{Plain: true}), "dev", "repo", &resyncResponse{
		Pushing: []string{"main"},
		Skipped: []resyncSkip{{Branch: "production", GitHubSHA: shaA, ForgeSHA: shaB}, {Branch: "old", GitHubSHA: shaC}},
	})
	out := buf.String()
	for _, want := range []string{
		"production GitHub has aaaaaaa, GitStack has bbbbbbb",
		"old GitHub has ccccccc, gone from GitStack",
		"keep GitHub's version:   gs repo pull-github --force production --force old",
		"keep GitStack's version: gs repo resync-github --force production --force old",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "\u2014\u2013") {
		t.Errorf("output contains an em or en dash:\n%s", out)
	}
}

// A failed push against a branch changed on GitHub (the lease refused it)
// keeps its failure, says GitHub moved, and points at --force rather than a
// plain resync, which would skip it.
func TestPrintMirrorStatusFailingMovedOnGitHub(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/main", SHA: shaB, At: "2026-07-14T02:00:00Z", Error: "! [rejected] main -> main (stale info)",
		ForgeSHA: shaB, GitHubSHA: shaA, GitHubMoved: true,
	}))
	for _, want := range []string{
		"failing main 2026-07-14T02:00:00Z",
		"last confirmed on GitHub: bbbbbbb",
		"GitHub has aaaaaaa, changed outside GitStack, so gs leaves it",
		"keep GitHub's version:   gs repo pull-github --force main",
		"keep GitStack's version: gs repo resync-github --force main",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "catches GitHub up") {
		t.Errorf("suggested a plain resync for a moved branch:\n%s", out)
	}
}

// A failing row whose GitHub tip didn't move is safe to
// resync; one with nothing confirmed says so.
func TestPrintMirrorStatusFailingNotMoved(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/feat", At: "2026-07-14T02:00:00Z", Error: "remote: Repository not found.",
		ForgeSHA: shaB,
	}))
	for _, want := range []string{"nothing confirmed on GitHub yet", "next: gs repo resync-github   (catches GitHub up"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// requestMirrorResync tells the server's own 502s (GitHub unreadable, no
// credentials) from a gateway 502 during a deploy.
func TestRequestMirrorResync502s(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"error":{"code":"github_unreadable","message":"x"}}`, "could not read the branches on GitHub"},
		{`{"error":{"code":"github_credentials","message":"GitStack could not get access"}}`, "GitStack could not get access"},
		{`<html>Bad Gateway</html>`, "may be restarting"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := requestMirrorResync(context.Background(), srv.URL, "t", "dev", "repo", nil)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("body %s: err = %v; want it to mention %q", tc.body, err, tc.want)
		}
	}
}

// A failing branch with no confirmed tip whose GitHub tip differs is not
// called "changed outside GitStack": gs never knew what GitHub had.
func TestPrintMirrorStatusFailingUnconfirmed(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/feat", At: "2026-07-14T02:00:00Z", Error: "! [rejected] feat -> feat (stale info)",
		ForgeSHA: shaB, GitHubSHA: shaA, GitHubMoved: true,
	}))
	for _, want := range []string{"nothing confirmed on GitHub yet", "GitHub has aaaaaaa, GitHub's state for this branch was never confirmed", "--force feat"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "changed outside GitStack") {
		t.Errorf("unconfirmed branch reported as changed outside GitStack:\n%s", out)
	}
}

func TestPrintPullReport(t *testing.T) {
	var rep pullReport
	if err := json.Unmarshal([]byte(`{"dry_run":false,"actions":[
		{"branch":"main","local":"`+shaA+`","github":"`+shaA+`","action":"up-to-date"},
		{"branch":"feat","local":"`+shaA+`","github":"`+shaB+`","action":"pull-ff"},
		{"branch":"new","github":"`+shaB+`","action":"created"},
		{"branch":"prod","local":"`+shaA+`","github":"`+shaB+`","action":"forced"},
		{"branch":"div","local":"`+shaA+`","github":"`+shaB+`","action":"skipped-divergent"},
		{"branch":"rolled","local":"`+shaB+`","github":"`+shaA+`","action":"local-ahead"},
		{"branch":"mine","local":"`+shaC+`","action":"local-only"}]}`), &rep); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printPullReport(render.New(&buf, render.Options{Plain: true}), "dev", "repo", &rep)
	out := buf.String()
	for _, want := range []string{
		"main up to date aaaaaaa",
		"feat fast-forwarded aaaaaaa -> bbbbbbb",
		"new created at bbbbbbb",
		"prod overwritten with GitHub's version aaaaaaa -> bbbbbbb",
		"div skipped: GitHub and GitStack differ (GitHub has bbbbbbb, GitStack has aaaaaaa)",
		"rolled skipped: GitStack is ahead",
		"mine only in GitStack",
		"to keep GitHub's version: gs repo pull-github --force div",
		"to keep GitStack's version: gs repo resync-github --force div",
		"keep it: gs repo pull-github --force rolled",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "\u2014\u2013") {
		t.Errorf("output contains an em or en dash:\n%s", out)
	}
}

func TestRequestRepoPullForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := requestRepoPull(context.Background(), srv.URL, "t", "dev", "repo", pullRequestOptions{})
	if err == nil || !strings.Contains(err.Error(), "only an owner of dev/repo") {
		t.Fatalf("err = %v; want the owner-only message", err)
	}
}

// The default branch is never offered --force, and the guard's skips read
// in plain words.
func TestPrintPullReportGuards(t *testing.T) {
	var rep pullReport
	if err := json.Unmarshal([]byte(`{"default_branch":"main","actions":[
		{"branch":"main","local":"`+shaA+`","github":"`+shaB+`","action":"skipped-divergent"},
		{"branch":"main2","local":"`+shaA+`","github":"`+shaB+`","action":"kept-default"},
		{"branch":"feat","local":"`+shaA+`","github":"`+shaB+`","action":"kept-open-reviews"},
		{"branch":"main3","local":"`+shaA+`","github":"`+shaB+`","action":"held-owner-files"}]}`), &rep); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printPullReport(render.New(&buf, render.Options{Plain: true}), "dev", "repo", &rep)
	out := buf.String()
	for _, want := range []string{
		"main2 skipped: the default branch is never overwritten",
		"land a revert",
		"feat skipped: it has open reviews",
		"main3 held: GitHub's commits change .gitstack/policy.toml or policy.star",
		"a repo owner takes it with: gs repo pull-github --accept-owner-files",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "--force main") {
		t.Errorf("offered --force for the default branch:\n%s", out)
	}
}

// A GitHub-managed branch shows as managed with GitHub's tip and no hints,
// whatever its record says.
func TestPrintMirrorStatusManaged(t *testing.T) {
	out := renderMirrorStatus(checkedFixture(mirrorRefStatus{
		Ref: "refs/heads/production", SHA: shaB, ForgeSHA: shaB, GitHubSHA: shaA, GitHubMoved: true, Managed: true,
	}))
	if !strings.Contains(out, "managed production GitHub has aaaaaaa; GitStack follows GitHub") {
		t.Errorf("managed row missing:\n%s", out)
	}
	if strings.Contains(out, "resync-github") || strings.Contains(out, "pull-github") {
		t.Errorf("managed branch got a hint:\n%s", out)
	}
}

func TestPrintResyncResultManaged(t *testing.T) {
	var buf bytes.Buffer
	printResyncResult(render.New(&buf, render.Options{Plain: true}), "dev", "repo", &resyncResponse{Pushing: []string{}, Managed: []string{"production"}})
	if !strings.Contains(buf.String(), "left to GitHub (managed on GitHub): production") {
		t.Errorf("managed branch not reported:\n%s", buf.String())
	}
}

func TestRequestMirrorResyncForceManaged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"github_managed","message":"production: managed on GitHub"}}`))
	}))
	defer srv.Close()
	_, err := requestMirrorResync(context.Background(), srv.URL, "t", "dev", "repo", []string{"production"})
	if err == nil || !strings.Contains(err.Error(), "production: managed on GitHub") {
		t.Fatalf("err = %v; want the server's managed refusal", err)
	}
}

// A tag the two sides disagree on prints as a conflict with the server's
// hint, and no resync hint: a resync never moves a tag. The server marks
// the row as a tag too; the conflict wins.
func TestPrintMirrorStatusTagConflict(t *testing.T) {
	status := mirrorStatusFixture(mirrorRefStatus{
		Ref: "refs/tags/v1.0.0", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", At: "2026-11-22T02:00:00Z",
		Error:       "tag conflict: GitHub has v1.0.0 at aaaa, GitStack keeps bbbb; tags never move",
		TagConflict: true, Tag: true, Hint: "GitStack keeps its own v1.0.0.",
	})
	status.GitHubChecked = true
	out := renderMirrorStatus(status)
	for _, want := range []string{"conflict tag v1.0.0", "GitStack keeps bbbb", "GitStack keeps its own v1.0.0."} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "resync-github") || strings.Contains(out, "failing") {
		t.Errorf("tag conflict got a resync hint or a failing row:\n%s", out)
	}
}

// A tag GitHub has at another object renders as a tag, names both objects
// and the way out, and never suggests a resync or --force, which cannot
// move a tag.
func TestPrintMirrorStatusTagDiffersOnGitHub(t *testing.T) {
	s := mirrorStatusFixture(mirrorRefStatus{
		Ref: "refs/tags/v1", At: "2026-11-22T02:00:00Z", Error: "git push mirror: stale info", Tag: true,
		ForgeSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", GitHubSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", GitHubMoved: true,
	})
	s.GitHubChecked = true
	out := renderMirrorStatus(s)
	for _, want := range []string{"failing tag v1", "GitHub has bbbbbbb, GitStack has aaaaaaa", "gs tag -d v1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"resync-github", "--force", "refs/tags"} {
		if strings.Contains(out, not) {
			t.Errorf("output has %q:\n%s", not, out)
		}
	}
}

// A --tags pull names each created tag and each conflict, and counts the
// rest.
func TestPrintPullTags(t *testing.T) {
	var rep pullReport
	if err := json.Unmarshal([]byte(`{"tags":[
		{"tag":"v1","github":"`+shaB+`","action":"created"},
		{"tag":"v2","local":"`+shaA+`","github":"`+shaB+`","action":"conflict"},
		{"tag":"v3","local":"`+shaA+`","github":"`+shaA+`","action":"up-to-date"},
		{"tag":"v4","local":"`+shaA+`","github":"`+shaA+`","action":"up-to-date"},
		{"tag":"mine","local":"`+shaC+`","action":"local-only"}]}`), &rep); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printPullTags(render.New(&buf, render.Options{Plain: true}), &rep)
	out := buf.String()
	for _, want := range []string{
		"v1 created at bbbbbbb",
		"v2 conflict (GitHub has bbbbbbb, GitStack keeps aaaaaaa)",
		"2 already in sync, 1 only in GitStack",
		"tags never move",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "v3") || strings.ContainsAny(out, "\u2014\u2013") {
		t.Errorf("in-sync tag listed by name, or a dash:\n%s", out)
	}
}

// --tags asks the server for tags.
func TestRequestRepoPullSendsTags(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"actions":[],"tags":[]}`))
	}))
	defer srv.Close()
	if _, err := requestRepoPull(context.Background(), srv.URL, "t", "dev", "repo", pullRequestOptions{Tags: true}); err != nil {
		t.Fatal(err)
	}
	if body["tags"] != true {
		t.Fatalf("request body = %v; want tags true", body)
	}
}

// A resync's tag plan is printed: the tags it creates, and the ones left
// alone with how to settle them.
func TestPrintResyncResultTags(t *testing.T) {
	var buf bytes.Buffer
	printResyncResult(render.New(&buf, render.Options{Plain: true}), "dev", "repo", &resyncResponse{
		Pushing: []string{}, PushingTags: []string{"v1", "v2"},
		SkippedTags: []resyncTagSkip{{Tag: "v0", GitHubSHA: "bbbbbbbbbb", ForgeSHA: "aaaaaaaaaa"}},
	})
	out := buf.String()
	for _, want := range []string{"creating tags GitHub lacks: v1, v2", "v0 GitHub has bbbbbbb, GitStack has aaaaaaa", "gs tag -d"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
