package local

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// PullTags creates a tag only GitHub has, objects included, keeps a tag
// GitStack has at another object, and answers a webhook's echo of a tag
// GitStack already has without reaching the mirror.
func TestPullTags(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	// A release commit only GitHub has, tagged with an annotated tag, and a
	// tag both sides have at different commits.
	rel := gittest.WriteCommits(t, f.gh, gittest.Commit{
		Ref: "refs/heads/release", Parent: f.base, Files: map[string]string{"r": "r\n"}, Message: "release",
	})[0]
	gittest.Git(t, f.gh, "-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "v1.0.0", "-m", "v1.0.0", rel)
	annotated := tipOf(t, f.gh, "refs/tags/v1.0.0")
	gittest.Git(t, f.gh, "update-ref", "refs/tags/v0.9.0", rel)
	gittest.Git(t, f.bare, "update-ref", "refs/tags/v0.9.0", f.base)
	sendToCore(t, f.bare, "refs/tags/v0.9.0")

	acts, err := f.srv.PullTags(ctx, gitserver.PullTagsRequest{Repo: devRepo})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]gitserver.TagAction{}
	for _, a := range acts {
		got[a.Tag] = a
	}
	if a := got["v1.0.0"]; a.Action != gitserver.TagCreated || a.GitHub != annotated {
		t.Fatalf("v1.0.0 = %+v; want created at %s", a, annotated)
	}
	if a := got["v0.9.0"]; a.Action != gitserver.TagConflict || a.Local != f.base || a.GitHub != rel {
		t.Fatalf("v0.9.0 = %+v; want a conflict that keeps %s", a, f.base)
	}
	dir := coreDir(t, f.bare)
	if tipOf(t, dir, "refs/tags/v1.0.0") != annotated || tipOf(t, dir, "v1.0.0^{commit}") != rel {
		t.Fatal("v1.0.0 did not reach the truth with its objects")
	}
	if tipOf(t, dir, "refs/tags/v0.9.0") != f.base {
		t.Fatal("v0.9.0 moved")
	}
	if tipOf(t, dir, "refs/heads/release") != "" {
		t.Fatal("a tag pull created a branch")
	}

	// The echo: the webhook reports the object GitStack has, so no fetch
	// (and no credentials) is needed.
	calls := f.creds.calls
	acts, err = f.srv.PullTags(ctx, gitserver.PullTagsRequest{Repo: devRepo, Tags: []string{"v1.0.0"}, Reported: map[string]string{"v1.0.0": annotated}})
	if err != nil || len(acts) != 1 || acts[0].Action != gitserver.TagUpToDate {
		t.Fatalf("echo = %+v, %v; want up to date", acts, err)
	}
	if f.creds.calls != calls {
		t.Fatal("the echo reached the mirror")
	}

	f.creds.err = errors.New("no token")
	var step *gitserver.StepError
	if _, err := f.srv.PullTags(ctx, gitserver.PullTagsRequest{Repo: devRepo, Tags: []string{"v2"}}); !errors.As(err, &step) || step.Step != "remote_url" {
		t.Fatalf("pull without credentials = %v; want remote_url step", err)
	}
}
