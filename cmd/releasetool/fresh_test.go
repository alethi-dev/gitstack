package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestFresh(t *testing.T) {
	all := []Release{
		{Tag: "v0.11.0"},
		{Tag: "v0.12.0", Draft: true, Assets: []Asset{{Name: "gitstack_0.12.0_checksums.txt"}}},
		{Tag: "v0.12.1", Draft: true},
	}
	if err := Fresh("0.12.2", all); err != nil {
		t.Fatalf("Fresh(0.12.2) = %v; want nil", err)
	}
	for version, want := range map[string]string{
		"0.11.0": "v0.11.0 is already published",
		"0.12.0": "a draft release of v0.12.0 already exists with 1 assets",
		"0.12.1": "a draft release of v0.12.1 already exists with 0 assets",
	} {
		if err := Fresh(version, all); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Fresh(%s) = %v; want an error containing %q", version, err, want)
		}
	}
}

// fresh sees drafts, which check's release list leaves out.
func TestRunFreshSeesDrafts(t *testing.T) {
	srv := releasesServer(t, 5) // v0.5.0 is a draft
	g := &GitHub{API: srv.URL, Repo: "o/r", Token: "tok"}
	all, err := g.AllReleases(context.Background())
	if err != nil || len(all) != 5 || !all[0].Draft || all[0].Tag != "v0.5.0" {
		t.Fatalf("AllReleases = %+v, %v; want 5 with the draft v0.5.0 first", all, err)
	}
	env := map[string]string{"GITHUB_API_URL": srv.URL, "GITHUB_TOKEN": "tok"}
	fresh := func(version string) (int, string) {
		var out, errw bytes.Buffer
		code := run([]string{"fresh", "-repo", "o/r", "-version", version}, func(k string) string { return env[k] }, &out, &errw)
		return code, out.String() + errw.String()
	}
	if code, out := fresh("0.5.0"); code != 1 || !strings.Contains(out, "a draft release of v0.5.0") {
		t.Fatalf("fresh(0.5.0) = %d, %q; want a refusal naming the draft", code, out)
	}
	if code, out := fresh("0.6.0"); code != 0 {
		t.Fatalf("fresh(0.6.0) = %d, %q; want 0", code, out)
	}
	env["GITHUB_TOKEN"] = ""
	if code, _ := fresh("0.6.0"); code != 2 {
		t.Fatalf("fresh without a token = %d; want 2", code)
	}
}
