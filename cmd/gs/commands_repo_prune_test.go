package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestRepoPrune(t *testing.T) {
	t.Run("ok decodes plan and sends the expected request", func(t *testing.T) {
		var gotMethod, gotPath, gotAuth, gotCT string
		var gotBody struct {
			Keep  []string `json:"keep"`
			Apply bool     `json:"apply"`
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod, gotPath = r.Method, r.URL.Path
			gotAuth, gotCT = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"dry_run":true,"actions":[`+
				`{"branch":"feat/x","merged":true,"on_github":true,"action":"deleted"},`+
				`{"branch":"feat/local","merged":true,"on_github":false,"action":"deleted-local"},`+
				`{"branch":"main","protected":true,"action":"kept-protected"}]}`)
		}))
		defer srv.Close()

		plan, err := requestRepoPrune(context.Background(), srv.URL, "tok123", "alice", "site", []string{"release-*"}, false)
		if err != nil {
			t.Fatalf("requestRepoPrune err = %v", err)
		}
		if gotMethod != http.MethodPost {
			t.Errorf("method = %q; want POST", gotMethod)
		}
		if gotPath != "/api/v1/repos/alice/site/prune-merged" {
			t.Errorf("path = %q; want /api/v1/repos/alice/site/prune-merged", gotPath)
		}
		if gotAuth != "Bearer tok123" {
			t.Errorf("auth = %q; want %q", gotAuth, "Bearer tok123")
		}
		if gotCT != "application/json" {
			t.Errorf("content-type = %q; want application/json", gotCT)
		}
		if len(gotBody.Keep) != 1 || gotBody.Keep[0] != "release-*" {
			t.Errorf("keep = %v; want [release-*]", gotBody.Keep)
		}
		if gotBody.Apply {
			t.Errorf("apply = true; want false for the plan request")
		}
		if !plan.DryRun {
			t.Errorf("plan.DryRun = false; want true")
		}
		if got := plan.deletions(); got != 2 {
			t.Errorf("deletions = %d; want 2", got)
		}
	})

	statusCases := []struct {
		name   string
		status int
	}{
		{"unauthorized", http.StatusUnauthorized},
		{"forbidden", http.StatusForbidden},
		{"not_found", http.StatusNotFound},
		{"bad_request", http.StatusBadRequest},
		{"conflict", http.StatusConflict},
		{"server_error", http.StatusInternalServerError},
	}
	for _, tc := range statusCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"code":"x","message":"boom"}}`)
			}))
			defer srv.Close()

			if _, err := requestRepoPrune(context.Background(), srv.URL, "tok", "a", "b", nil, true); err == nil {
				t.Fatalf("expected error for status %d, got nil", tc.status)
			}
		})
	}
}

func TestPrunePlanDeletions(t *testing.T) {
	p := &prunePlan{Actions: []pruneAction{
		{Branch: "a", Action: "deleted"},
		{Branch: "b", Action: "deleted-local"},
		{Branch: "c", Action: "kept-protected"},
		{Branch: "d", Action: "kept-not-merged"},
		{Branch: "e", Action: "error"},
	}}
	if got := p.deletions(); got != 2 {
		t.Errorf("deletions = %d; want 2", got)
	}
}

// A squash-merged branch shows the commit its changes landed in, so the plan
// can be checked before confirming.
func TestRenderPruneShowsSquashLand(t *testing.T) {
	p := &prunePlan{Actions: []pruneAction{
		{Branch: "fix/merged", Merged: true, MergedBy: "ancestor", OnGitHub: true, Action: "deleted"},
		{Branch: "fix/squashed", Merged: true, MergedBy: "content", LandedAt: "766b5db241780784d73bd2af0a25ee2614b68b97", Action: "deleted-local"},
		{Branch: "wip", Action: "kept-not-merged"},
	}}
	var plan, result bytes.Buffer
	renderPrunePlan(&plan, p)
	renderPruneResult(&result, p)
	for name, out := range map[string]string{"plan": plan.String(), "result": result.String()} {
		lines := strings.Split(out, "\n")
		var merged, squashed string
		for _, l := range lines {
			switch {
			case strings.Contains(l, "fix/merged"):
				merged = l
			case strings.Contains(l, "fix/squashed"):
				squashed = l
			}
		}
		if !strings.Contains(squashed, "squash-merged in 766b5db") || strings.Contains(squashed, "766b5db2417") {
			t.Errorf("%s: squashed line = %q; want the short land commit", name, squashed)
		}
		if strings.Contains(merged, "squash") {
			t.Errorf("%s: merged line = %q; want no squash note", name, merged)
		}
		if strings.Contains(out, "wip") {
			t.Errorf("%s: lists the kept branch:\n%s", name, out)
		}
	}
}

// The plan names policy-kept branches, even when nothing is to be deleted,
// so a staging branch's survival is explained rather than silent.
func TestRenderPrunePlanNamesPolicyKept(t *testing.T) {
	p := &prunePlan{Actions: []pruneAction{
		{Branch: "main", Protected: true, Action: "kept-protected"},
		{Branch: "staging", Protected: true, Action: "kept-policy"},
		{Branch: "release/1.2", Protected: true, Action: "kept-policy"},
	}}
	var out bytes.Buffer
	renderPrunePlan(&out, p)
	want := "no merged branches to prune\n" +
		"kept 2 branch(es) listed in .gitstack/policy.toml [prune] keep or [mirror] github_managed:\n" +
		"  staging\n" +
		"  release/1.2\n"
	if out.String() != want {
		t.Fatalf("plan =\n%s\nwant\n%s", out.String(), want)
	}
}

// An invalid policy.toml (409) surfaces the server's message, which names
// the file.
func TestRequestRepoPruneInvalidPolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"policy_invalid","message":".gitstack/policy.toml: prune.keep: invalid glob \"release/[\""}}`)
	}))
	defer srv.Close()
	_, err := requestRepoPrune(context.Background(), srv.URL, "tok", "alice", "site", nil, false)
	if err == nil || !strings.Contains(err.Error(), `cannot prune alice/site: .gitstack/policy.toml: prune.keep: invalid glob "release/["`) {
		t.Fatalf("err = %v; want the server's policy message", err)
	}
}

func TestPruneHowNamesStalePullRequestCopy(t *testing.T) {
	a := pruneAction{Branch: "feat/sync", Merged: true, MergedBy: "pull-request", PullRequest: 125,
		LandedAt: "42df4408fbf2a3bf34553af67b1c11d869747a0f", Action: "deleted-local"}
	if got, want := pruneHow(a), " (stale copy of PR #125, squash-merged in 42df440)"; got != want {
		t.Fatalf("pruneHow = %q; want %q", got, want)
	}
}

// A merged branch GitHub holds at another commit is kept; the plan says so
// instead of silently leaving it out.
func TestRenderPrunePlanNamesDivergedBranches(t *testing.T) {
	for _, acts := range [][]pruneAction{
		{{Branch: "release-bot", Merged: true, OnGitHub: true, Action: "kept-github-diverged"}},
		{
			{Branch: "fix/a", Merged: true, Action: "deleted-local"},
			{Branch: "release-bot", Merged: true, OnGitHub: true, Action: "kept-github-diverged"},
		},
	} {
		var out bytes.Buffer
		renderPrunePlan(&out, &prunePlan{Actions: acts})
		if !strings.Contains(out.String(), "release-bot") || !strings.Contains(out.String(), "GitHub has at another commit") {
			t.Errorf("plan does not name the diverged branch:\n%s", out.String())
		}
	}
}
