package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// A server from before mirror-github has no route: gs says it needs a
// newer server instead of "not found".
func TestRequestMirrorGitHubOlderServer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	_, err := requestMirrorGitHub(context.Background(), ts.URL, "tok", "dev", "repo", mirrorGitHubRequest{})
	if err == nil || !strings.Contains(err.Error(), "needs a newer server") {
		t.Fatalf("err = %v; want the newer-server nudge", err)
	}
}

// A refusal reads as the server's message, with the install link.
func TestRequestMirrorGitHubRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"github_app_install_required","message":"The GitStack app is not installed on the acme GitHub account.","details":{"install_url":"/github/install/start?next=%2Fdev%2Frepo%2Fsettings"}}}`))
	}))
	defer ts.Close()
	_, err := requestMirrorGitHub(context.Background(), ts.URL, "tok", "dev", "repo", mirrorGitHubRequest{GitHubOwner: "acme"})
	if err == nil || !strings.Contains(err.Error(), "not installed on the acme") || !strings.Contains(err.Error(), ts.URL+"/github/install/start") {
		t.Fatalf("err = %v; want the message and the install URL", err)
	}
}

// gs follows the pushes through mirror-status and prints each branch.
func TestMirrorGitHubWaitsAndPrintsBranches(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"github_mirror":{"owner":"acme","repo":"repo"},"github_checked":true,"refs":[
			{"ref":"refs/heads/main","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","forge_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			{"ref":"refs/heads/feat","sha":"","error":"protected branch","forge_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			{"ref":"refs/heads/wip","sha":"","forge_sha":"cccccccccccccccccccccccccccccccccccccccc"}]}`))
	}))
	defer ts.Close()
	branches := waitForMirrorPushes(context.Background(), ts.URL, "tok", "dev", "repo", []string{"main", "feat", "wip"}, 10*time.Millisecond)
	var buf bytes.Buffer
	printMirrorGitHub(render.New(&buf, render.Options{Plain: true}), ts.URL, "dev", "repo", "", &mirrorGitHubResponse{
		GitHubURL: "https://github.com/acme/repo", Pushing: []string{"main", "feat", "wip"},
	}, branches)
	out := buf.String()
	for _, want := range []string{
		"created github.com/acme/repo (private) and linked it to dev/repo",
		"main  pushed aaaaaaa",
		"feat  failed: protected branch",
		"wip   still pushing",
		"next: gs repo mirror-status dev/repo",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// A mirror waiting on the app's access says how to finish it.
func TestPrintMirrorGitHubPending(t *testing.T) {
	var buf bytes.Buffer
	printMirrorGitHub(render.New(&buf, render.Options{Plain: true}), "https://gs.test", "dev", "repo", "", &mirrorGitHubResponse{
		GitHubURL: "https://github.com/acme/repo", PendingInstall: true, InstallURL: "/github/install/start",
	}, nil)
	out := buf.String()
	for _, want := range []string{"nothing was pushed", "https://gs.test/github/install/start", "next: gs repo mirror-github dev/repo"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
