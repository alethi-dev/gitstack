package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// tagFixture is a repo whose main holds a seed commit and one more, with a
// release branch (no stack) and a stacked branch (a manifest ref) each one
// commit ahead of main, all pushed to the bare repo.
type tagFixture struct {
	*testRepo
	main, release, stacked string
}

func newTagFixture(t *testing.T) tagFixture {
	t.Helper()
	tr := newTestRepo(t)
	f := tagFixture{testRepo: tr}
	f.main = tr.commit("m.txt", "m")
	tr.pushBranch("main", "refs/heads/main")
	tr.git("checkout", "-q", "-b", "release/1.x")
	f.release = tr.commit("r.txt", "r")
	tr.pushBranch("release/1.x", "refs/heads/release/1.x")
	tr.git("checkout", "-q", "-b", "feature", "main")
	f.stacked = tr.commit("f.txt", "f")
	tr.pushBranch("feature", "refs/heads/feature")
	tr.updateRef("refs/gitstack/branches/feature/manifest", tr.rawManifestBlobOf(`{"reviews":[]}`))
	return f
}

// rawManifestBlobOf writes body as a blob into the bare repo.
func (r *testRepo) rawManifestBlobOf(body string) string {
	r.t.Helper()
	return gitBareStdin(r.t, r.bare, body, "hash-object", "-w", "--stdin")
}

func gitBareStdin(t *testing.T, bare, stdin string, args ...string) string {
	t.Helper()
	cmd := gitCmd(context.Background(), bare, nil, args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func tagCheck(t *testing.T, f tagFixture, updates ...Update) *refusal {
	t.Helper()
	b, msg := preprocess(updates)
	if msg != "" {
		t.Fatalf("preprocess refused: %s", msg)
	}
	return checkTagBatch(context.Background(), Request{RepoPath: f.bare}, b, "main")
}

func TestTagOnLandedCommitsIsAccepted(t *testing.T) {
	f := newTagFixture(t)
	for name, target := range map[string]string{
		"main tip":     f.main,
		"main history": f.revParse("main~1"),
		"release":      f.release,
	} {
		if ref := tagCheck(t, f, Update{Old: zeroSHA, New: target, Ref: "refs/tags/v1"}); ref != nil {
			t.Errorf("%s: refused %s: %s", name, ref.code, ref.msg)
		}
	}
}

func TestTagOnStackCommitIsRefused(t *testing.T) {
	f := newTagFixture(t)
	ref := tagCheck(t, f, Update{Old: zeroSHA, New: f.stacked, Ref: "refs/tags/v1"})
	if ref == nil || ref.code != "tag_unlanded" {
		t.Fatalf("refusal = %+v; want tag_unlanded", ref)
	}
	if !strings.Contains(ref.msg, "gs tag v1 origin/main") {
		t.Errorf("message does not name the fix: %q", ref.msg)
	}
	// A commit no branch has (pushed with the tag) has not landed either.
	f.git("checkout", "-q", "--detach", "main")
	loose := f.commit("loose.txt", "x")
	f.pushBranch(loose, "refs/gitstack/scratch")
	if ref := tagCheck(t, f, Update{Old: zeroSHA, New: loose, Ref: "refs/tags/v2"}); ref == nil || ref.code != "tag_unlanded" {
		t.Errorf("loose commit: refusal = %+v; want tag_unlanded", ref)
	}
}

// annotatedTag makes an annotated tag of target in the checkout and sends
// its object to the bare repo, as a push of it would, returning its id.
func (f tagFixture) annotatedTag(name, target string) string {
	f.t.Helper()
	f.git("tag", "-a", name, target, "-m", "tag "+name)
	f.git("push", "-q", "origin", "refs/tags/"+name+":refs/scratch/"+name)
	return f.revParse("refs/tags/" + name)
}

func TestAnnotatedTagPeelsToItsCommit(t *testing.T) {
	f := newTagFixture(t)
	if ref := tagCheck(t, f, Update{Old: zeroSHA, New: f.annotatedTag("a1", f.main), Ref: "refs/tags/a1"}); ref != nil {
		t.Errorf("annotated tag of main refused: %+v", ref)
	}
	if ref := tagCheck(t, f, Update{Old: zeroSHA, New: f.annotatedTag("a2", f.stacked), Ref: "refs/tags/a2"}); ref == nil || ref.code != "tag_unlanded" {
		t.Errorf("annotated tag of a stack commit: refusal = %+v; want tag_unlanded", ref)
	}
	tree := f.revParse(f.main + "^{tree}")
	for name, obj := range map[string]string{
		"tree":                 tree,
		"tag of a tree":        f.annotatedTag("t1", tree),
		"tag of tag of a tree": f.annotatedTag("t2", "t1"),
	} {
		if ref := tagCheck(t, f, Update{Old: zeroSHA, New: obj, Ref: "refs/tags/x"}); ref == nil || ref.code != "tag_not_commit" {
			t.Errorf("%s: refusal = %+v; want tag_not_commit", name, ref)
		}
	}
}

func TestTagThatExistsIsRefused(t *testing.T) {
	f := newTagFixture(t)
	f.updateRef("refs/tags/v1", f.main)
	// A forced move, and a create that names the tag as absent.
	for _, u := range []Update{
		{Old: f.main, New: f.release, Ref: "refs/tags/v1"},
		{Old: zeroSHA, New: f.release, Ref: "refs/tags/v1"},
	} {
		ref := tagCheck(t, f, u)
		if ref == nil || ref.code != "tag_exists" || !strings.Contains(ref.msg, "gs tag -d v1") {
			t.Errorf("%+v: refusal = %+v; want tag_exists naming gs tag -d", u, ref)
		}
	}
	// A tag below it in the name tree is not the same tag.
	if ref := tagCheck(t, f, Update{Old: zeroSHA, New: f.main, Ref: "refs/tags/v1x"}); ref != nil {
		t.Errorf("v1x refused: %+v", ref)
	}
	// A delete is the app's to judge.
	if ref := tagCheck(t, f, Update{Old: f.main, New: zeroSHA, Ref: "refs/tags/v1"}); ref != nil {
		t.Errorf("delete refused: %+v", ref)
	}
}

func TestTagPreReceiveIsDone(t *testing.T) {
	f := newTagFixture(t)
	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	pre := func(u Update) Response {
		body, err := json.Marshal(withRepoEnv(Request{RepoPath: f.bare, Updates: []Update{u}}))
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.handlePreReceive(rec, httptest.NewRequest("POST", "/hooks/pre-receive", bytes.NewReader(body)))
		var res Response
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("parse response: %v\n%s", err, rec.Body.String())
		}
		return res
	}
	if res := pre(Update{Old: zeroSHA, New: f.main, Ref: "refs/tags/v1"}); res.ExitCode != 0 {
		t.Errorf("landed tag: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if res := pre(Update{Old: zeroSHA, New: f.stacked, Ref: "refs/tags/v1"}); res.ExitCode == 0 || !strings.Contains(res.Stderr, "tag_unlanded") {
		t.Errorf("stack tag: exit %d, stderr %q; want tag_unlanded", res.ExitCode, res.Stderr)
	}
}

// A tag push's BranchesMoved carries its tags, with "" for a missing side,
// and moves no branch.
func TestPushedBranchesCarriesTags(t *testing.T) {
	ev := pushedBranches(testRepoID, Request{Updates: []Update{
		{Old: zeroSHA, New: "aa", Ref: "refs/tags/v1"},
		{Old: "bb", New: zeroSHA, Ref: "refs/tags/release/0.9"},
	}})
	want := []gitserver.TagMove{{Name: "v1", New: "aa"}, {Name: "release/0.9", Old: "bb"}}
	if !slices.Equal(ev.Tags, want) || len(ev.Moves) != 0 || len(ev.Lanes) != 0 {
		t.Errorf("event = %+v; want tags %+v and nothing else", ev, want)
	}
}
