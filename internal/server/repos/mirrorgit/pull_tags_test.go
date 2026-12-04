package mirrorgit

import (
	"context"
	"strings"
	"testing"
)

func tagAction(acts []TagAction, tag string) TagAction {
	for _, a := range acts {
		if a.Tag == tag {
			return a
		}
	}
	return TagAction{Tag: tag, Action: "<absent>"}
}

func tagObject(t *testing.T, bare, tag string) string {
	t.Helper()
	out, err := LocalTags(context.Background(), bare, []string{tag})
	if err != nil {
		t.Fatal(err)
	}
	return out[tag]
}

// A tag made on GitHub, on a commit GitStack does not have, comes over with
// its objects: the annotated tag object and the commit it names.
func TestPullTagsCreatesMissingTagWithObjects(t *testing.T) {
	gs, gh, base := pullRepos(t)
	// A commit only GitHub has, on no branch GitStack knows.
	onlyGH := commitOnParent(t, gh, base, "release build")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/release", onlyGH)
	mustGit(t, "", "--git-dir", gh, "-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "v1.0.0", "-m", "v1.0.0", onlyGH)
	ghObj := strings.TrimSpace(gitCapture(t, gh, "rev-parse", "refs/tags/v1.0.0"))

	acts, err := PullTags(context.Background(), gs, gh, TagPullOptions{Tags: []string{"v1.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if a := tagAction(acts, "v1.0.0"); a.Action != TagCreated || a.GitHub != ghObj {
		t.Fatalf("action = %+v; want created at %s", a, ghObj)
	}
	if got := tagObject(t, gs, "v1.0.0"); got != ghObj {
		t.Fatalf("GitStack's v1.0.0 = %q; want the annotated tag object %s", got, ghObj)
	}
	if got := strings.TrimSpace(gitCapture(t, gs, "rev-parse", "v1.0.0^{commit}")); got != onlyGH {
		t.Fatalf("v1.0.0 peels to %s; want %s", got, onlyGH)
	}
	if out := gitCapture(t, gs, "for-each-ref", incomingTagPrefix); strings.TrimSpace(out) != "" {
		t.Errorf("tracking refs left behind: %s", out)
	}
	if out := gitCapture(t, gs, "for-each-ref", "refs/heads/release"); strings.TrimSpace(out) != "" {
		t.Errorf("a tag pull created a branch: %s", out)
	}
}

// A tag GitStack has at another object is kept: tags never move.
func TestPullTagsKeepsConflictingTag(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghCommit := commitOnParent(t, gh, base, "github")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/tags/v2", ghCommit)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/tags/v2", base)

	acts, err := PullTags(context.Background(), gs, gh, TagPullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := tagAction(acts, "v2"); a.Action != TagConflict || a.Local != base || a.GitHub != ghCommit {
		t.Fatalf("action = %+v; want conflict (local %s, github %s)", a, base, ghCommit)
	}
	if got := tagObject(t, gs, "v2"); got != base {
		t.Fatalf("GitStack's v2 moved to %s; want kept at %s", got, base)
	}
}

// A pull of every tag creates what GitStack lacks, leaves what both have,
// and reports the tags only GitStack has; a dry run creates nothing.
func TestPullTagsAll(t *testing.T) {
	gs, gh, base := pullRepos(t)
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/tags/shared", base)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/tags/shared", base)
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/tags/new", base)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/tags/mine", base)

	dry, err := PullTags(context.Background(), gs, gh, TagPullOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if a := tagAction(dry, "new"); a.Action != TagCreated {
		t.Fatalf("dry run new = %+v; want created", a)
	}
	if got := tagObject(t, gs, "new"); got != "" {
		t.Fatalf("dry run created tag new at %s", got)
	}

	acts, err := PullTags(context.Background(), gs, gh, TagPullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"shared": TagUpToDate, "new": TagCreated, "mine": TagLocalOnly}
	for tag, action := range want {
		if a := tagAction(acts, tag); a.Action != action {
			t.Errorf("%s = %+v; want %s", tag, a, action)
		}
	}
	if got := tagObject(t, gs, "new"); got != base {
		t.Fatalf("new = %q; want %s", got, base)
	}
}

func TestValidTagName(t *testing.T) {
	for _, bad := range []string{"", "-x", "v*", "a..b", "x:y", "v[1]"} {
		if err := ValidTagName(context.Background(), bad); err == nil {
			t.Errorf("ValidTagName(%q) = nil; want an error", bad)
		}
	}
	for _, good := range []string{"v1.2.3", "release/2026-11"} {
		if err := ValidTagName(context.Background(), good); err != nil {
			t.Errorf("ValidTagName(%q) = %v", good, err)
		}
	}
}

// A branch pull brings no tags, even one on the commits it fetches: tags
// come in through PullTags only, which honors a dry run and records
// conflicts.
func TestBranchPullFollowsNoTags(t *testing.T) {
	gs, gh, base := pullRepos(t)
	tip := commitOnParent(t, gh, base, "release")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/release", tip)
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/tags/v1", tip)
	for _, opts := range []PullOptions{{}, {Branches: []string{"release"}}} {
		if _, err := PullFromGitHub(context.Background(), gs, gh, opts); err != nil {
			t.Fatal(err)
		}
		if got := tagObject(t, gs, "v1"); got != "" {
			t.Fatalf("branch pull %+v created tag v1 at %s", opts, got)
		}
	}
}
