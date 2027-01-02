package rewrite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite/rewritetest"
)

// The removed text and what replaces it have one length, so the tests can
// rewrite a fast-export stream in place.
const (
	secret  = "hunter2-secret"
	cleaned = "xxxxxxxxxxxxxx"
)

func run(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=C",
		"GIT_COMMITTER_EMAIL=c@example.com", "GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, errb.String())
	}
	return strings.TrimSpace(string(out))
}

// world is a repo whose third commit adds a secret that the fifth takes
// out again, with a pin, both kinds of tag, one stack from before the
// secret and one from after it.
type world struct {
	t       *testing.T
	repo    string
	commits []string // main's, oldest first
	pin     string
}

const (
	pinRef     = "refs/gitstack/reviews/R1/patchsets/1"
	earlyStack = "refs/gitstack/branches/early/manifest"
	lateStack  = "refs/gitstack/branches/late/manifest"
)

func (w *world) commit(parent, message string, files map[string]string) string {
	var tree strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		tree.WriteString("100644 blob " + run(w.t, w.repo, files[name], "hash-object", "-w", "--stdin") + "\t" + name + "\n")
	}
	args := []string{"commit-tree", run(w.t, w.repo, tree.String(), "mktree"), "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return run(w.t, w.repo, "", args...)
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, repo: filepath.Join(t.TempDir(), "old.git")}
	run(t, "", "", "init", "--quiet", "--bare", "--initial-branch=main", w.repo)
	parent := ""
	for _, c := range []struct {
		message string
		files   map[string]string
	}{
		{"one", map[string]string{"a": "a\n"}},
		{"two", map[string]string{"a": "a\n", "b": "b\n"}},
		{"add " + secret, map[string]string{"a": "a\n", "b": "b\n", "doc": secret + "\n1\n2\n3\n4\n5\n6\n7\n8\n"}},
		{"four", map[string]string{"a": "a2\n", "b": "b\n", "doc": secret + "\n1\n2\n3\n4\n5\n6\n7\n8\n"}},
		{"five", map[string]string{"a": "a2\n", "b": "b\n"}},
	} {
		parent = w.commit(parent, c.message, c.files)
		w.commits = append(w.commits, parent)
	}
	w.pin = w.commit(w.commits[3], "late", map[string]string{"a": "a2\n", "b": "b3\n", "doc": secret + "\n1\n2\n3\n4\n5\n6\n7\n8\n"})
	early := w.commit(w.commits[1], "early", map[string]string{"a": "a\n", "b": "b9\n"})
	manifest := run(t, w.repo, `{"reviews":[]}`, "hash-object", "-w", "--stdin")
	for ref, oid := range map[string]string{
		"refs/heads/main": w.commits[4], "refs/heads/early": early, "refs/heads/late": w.pin,
		"refs/tags/light": w.commits[2], pinRef: w.pin, earlyStack: manifest, lateStack: manifest,
		"refs/gitstack/github-base/main": w.commits[4], "refs/notes/x": w.commits[0],
	} {
		run(t, w.repo, "", "update-ref", ref, oid)
	}
	run(t, w.repo, "", "tag", "-a", "-m", "release "+secret, "v1", w.commits[3])
	return w
}

func (w *world) refs() map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(run(w.t, w.repo, "", "for-each-ref", "--format=%(refname) %(objectname)")) {
		name, oid, _ := strings.Cut(strings.TrimSpace(line), " ")
		out[name] = oid
	}
	return out
}

// upload rewrites the repo the way an owner's tool does: every mapped ref
// is exported, edited and imported into a new repo, which is bundled.
func (w *world) upload(edit func(stream string) string) Input {
	t := w.t
	t.Helper()
	refs := w.refs()
	var names []string
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		if ruleOf(name) == mapped {
			names = append(names, name)
		}
	}
	bundle, commits := rewritetest.Upload(t, w.repo, names, edit)
	return Input{Repo: w.repo, Refs: refs, Head: "main", Scratch: filepath.Join(t.TempDir(), "scratch.git"), Bundle: bundle,
		Commits: commits, Lease: Leased(refs), OpenStacks: []string{earlyStack}}
}

func clean(stream string) string { return strings.ReplaceAll(stream, secret, cleaned) }

func wantRefusal(t *testing.T, in Input, code string) {
	t.Helper()
	_, err := Verify(context.Background(), in)
	var r *gitserver.RewriteRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("got %v, want a %s refusal", err, code)
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	in := w.upload(clean)
	res, err := Verify(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Report
	if r.Commits != 7 || r.Rewritten != 4 || r.FirstRewritten != w.commits[2] || r.Messages != 1 || r.Authors != 0 || r.Dates != 0 {
		t.Errorf("the report's counts: %+v", r)
	}
	late := in.Refs["refs/heads/late"] // the newest commit with it
	if !slices.Equal(r.Files, []gitserver.RewrittenFile{{Path: "doc", Commits: 3, Old: late, New: res.Commits[late]}}) || r.FileCount != 1 {
		t.Errorf("the report's files: %+v", r.Files)
	}
	if len(r.Blocking) != 0 || !slices.Equal(r.LeftBehind, []string{"refs/notes/x"}) {
		t.Errorf("blocking %v, left behind %v", r.Blocking, r.LeftBehind)
	}
	moved := map[string]bool{}
	for _, m := range r.Refs {
		moved[m.Name] = m.SameFiles
	}
	if want := map[string]bool{"refs/heads/main": true, "refs/heads/late": false, "refs/tags/light": false, "refs/tags/v1": false}; !maps.Equal(moved, want) {
		t.Errorf("moved refs %v, want %v", moved, want)
	}

	// The scratch repo has the refs to serve, and none of the content.
	if res.Refs["refs/heads/early"] != in.Refs["refs/heads/early"] || res.Refs[earlyStack] != in.Refs[earlyStack] ||
		res.Refs[pinRef] != res.Commits[w.pin] {
		t.Errorf("new refs: %v", res.Refs)
	}
	for _, gone := range []string{lateStack, "refs/gitstack/github-base/main", "refs/notes/x"} {
		if _, ok := res.Refs[gone]; ok {
			t.Errorf("the new repo has %s", gone)
		}
	}
	if got := run(t, in.Scratch, "", "for-each-ref", "--format=%(refname) %(objectname)"); len(strings.Split(got, "\n")) != len(res.Refs) {
		t.Errorf("the scratch repo's refs:\n%s", got)
	}
	all := run(t, in.Scratch, "", "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	for _, oid := range strings.Fields(all) {
		if res.Removed[oid] {
			t.Errorf("removed object %s is in the new repo", oid)
		}
		if strings.Contains(run(t, in.Scratch, "", "cat-file", "-p", oid), secret) {
			t.Errorf("object %s holds the removed text", oid)
		}
	}
	blob := run(t, w.repo, "", "rev-parse", w.commits[2]+":doc")
	if !slices.Equal(res.RemovedBlobs, []string{blob}) || res.RemovedPaths[blob] != "doc" || !res.Removed[w.commits[2]] || !res.Removed[in.Refs["refs/tags/v1"]] || res.Removed[w.commits[1]] {
		t.Errorf("removed files %v at %v (want %s at doc), objects %v", res.RemovedBlobs, res.RemovedPaths, blob, res.Removed)
	}

	// Only a diff that shows the removed text reads differently: the one
	// that adds it and the one that deletes it, not one that edits another
	// file above it.
	changed, err := res.ChangedDiffs(ctx, []Range{
		{w.commits[0], w.commits[1]}, {w.commits[1], w.commits[2]}, {w.commits[2], w.commits[3]},
		{w.commits[3], w.commits[4]}, {w.commits[3], w.pin}, {w.commits[1], w.commits[4]},
	})
	if want := []bool{false, true, false, true, false, false}; err != nil || !slices.Equal(changed, want) {
		t.Errorf("changed diffs %v, %v; want %v", changed, err, want)
	}
}

func TestVerifyRefuses(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	good := w.upload(clean)
	// with is the good upload with one thing wrong.
	with := func(t *testing.T, change func(in *Input)) Input {
		in := good
		in.Commits, in.Lease, in.Refs = maps.Clone(good.Commits), maps.Clone(good.Lease), maps.Clone(good.Refs)
		in.Scratch = filepath.Join(t.TempDir(), "scratch.git")
		change(&in)
		return in
	}
	garbage := filepath.Join(t.TempDir(), "garbage")
	if err := os.WriteFile(garbage, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, code string
		change     func(in *Input)
	}{
		{"a ref moved", gitserver.RewriteRefsMoved, func(in *Input) { in.Refs["refs/heads/main"] = w.commits[0] }},
		{"a branch is new", gitserver.RewriteRefsMoved, func(in *Input) { in.Refs["refs/heads/new"] = w.commits[0] }},
		{"a branch is gone", gitserver.RewriteRefsMoved, func(in *Input) { delete(in.Refs, "refs/heads/early") }},
		{"a commit was dropped", gitserver.RewriteCommitDropped, func(in *Input) { in.Commits[w.commits[4]] = strings.Repeat("0", 40) }},
		{"a commit is not in the map", gitserver.RewriteCommitUnmapped, func(in *Input) { delete(in.Commits, w.commits[0]) }},
		{"a new commit is not in the bundle", gitserver.RewriteCommitMissing, func(in *Input) { in.Commits[w.commits[4]] = w.commits[4] }},
		{"two commits changed places", gitserver.RewriteHistoryChanged, func(in *Input) {
			in.Commits[w.commits[2]], in.Commits[w.commits[3]] = in.Commits[w.commits[3]], in.Commits[w.commits[2]]
		}},
		{"a commit was joined to its parent", gitserver.RewriteHistoryChanged, func(in *Input) { in.Commits[w.commits[3]] = in.Commits[w.commits[2]] }},
		{"not a bundle", gitserver.RewriteBundleInvalid, func(in *Input) { in.Bundle = garbage }},
	} {
		t.Run(c.name, func(t *testing.T) { wantRefusal(t, with(t, c.change), c.code) })
	}
	t.Run("nothing changed", func(t *testing.T) {
		wantRefusal(t, w.upload(func(s string) string { return s }), gitserver.RewriteNothingToChange)
	})
	t.Run("a bundle that needs other commits", func(t *testing.T) {
		in := with(t, func(*Input) {})
		in.Bundle = filepath.Join(t.TempDir(), "thin.bundle")
		run(t, w.repo, "", "bundle", "create", "--quiet", in.Bundle, "main", "^"+w.commits[1])
		wantRefusal(t, in, gitserver.RewriteBundleInvalid)
	})
	t.Run("an object git's checks refuse", func(t *testing.T) {
		// A submodule URL that git would read as an option.
		const module = "[submodule \"x\"]\n\tpath = x\n\turl = -u./x\n"
		wantRefusal(t, w.upload(func(s string) string {
			doc := secret + "\n1\n2\n3\n4\n5\n6\n7\n8\n"
			s = strings.ReplaceAll(s, fmt.Sprintf("data %d\n%s", len(doc), doc), fmt.Sprintf("data %d\n%s", len(module), module))
			return strings.ReplaceAll(clean(s), " doc\n", " .gitmodules\n")
		}), gitserver.RewriteBundleInvalid)
	})
}

// An open stack on commits that change is reported, and its manifest does
// not go to the new repo.
func TestVerifyReportsOpenStacks(t *testing.T) {
	t.Parallel()
	in := newWorld(t).upload(clean)
	in.OpenStacks = []string{earlyStack, lateStack}
	res, err := Verify(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Report.Blocking, []string{"refs/heads/late"}) || res.Refs[lateStack] != "" || res.Refs[earlyStack] == "" {
		t.Fatalf("blocking %v, refs %v", res.Report.Blocking, res.Refs)
	}
}

func TestParseCommitMap(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	got, err := ParseCommitMap(strings.NewReader("old                                      new\n" + a + " " + b + "\n"))
	if err != nil || !maps.Equal(got, map[string]string{a: b}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{a + "\n", a + " --exec=x\n", a + " " + b + "\n" + a + " " + a + "\n"} {
		var r *gitserver.RewriteRefusal
		if _, err := ParseCommitMap(strings.NewReader(bad)); !errors.As(err, &r) || r.Code != gitserver.RewriteMapInvalid {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// What git filter-repo itself makes of the repo is accepted, where it is
// installed.
func TestVerifyFilterRepo(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git-filter-repo"); err != nil {
		t.Skip("git-filter-repo is not installed")
	}
	w := newWorld(t)
	refs := w.refs()
	dir := t.TempDir()
	clone := filepath.Join(dir, "clone.git")
	// The refs an owner's clone has: the ones a rewrite maps.
	run(t, "", "", "init", "--quiet", "--bare", "--initial-branch=main", clone)
	run(t, clone, "", "fetch", "--quiet", w.repo, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*",
		"+refs/gitstack/reviews/*:refs/gitstack/reviews/*")
	replace := filepath.Join(dir, "replace.txt")
	if err := os.WriteFile(replace, []byte(secret+"==>removed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, clone, "", "filter-repo", "--force", "--quiet", "--prune-empty", "never", "--replace-text", replace, "--replace-message", replace)
	f, err := os.Open(filepath.Join(clone, "filter-repo", "commit-map"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	commits, err := ParseCommitMap(f)
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "new.bundle")
	run(t, clone, "", "bundle", "create", "--quiet", bundle, "--all")
	res, err := Verify(context.Background(), Input{Repo: w.repo, Refs: refs, Head: "main", Scratch: filepath.Join(dir, "scratch.git"),
		Bundle: bundle, Commits: commits, Lease: Leased(refs), OpenStacks: []string{earlyStack}})
	if err != nil {
		t.Fatal(err)
	}
	late := refs["refs/heads/late"]
	if res.Report.Rewritten != 4 || !slices.Equal(res.Report.Files, []gitserver.RewrittenFile{{Path: "doc", Commits: 3, Old: late, New: res.Commits[late]}}) {
		t.Fatalf("report %+v", res.Report)
	}
}

// A rewrite that removes a repo's only empty file does not keep every other
// empty file out from then on.
func TestVerifyEmptyFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	tip := w.commit(w.commits[4], "an empty file", map[string]string{"a": "a2\n", "b": "b\n", "gone": ""})
	run(t, w.repo, "", "update-ref", "refs/heads/main", tip)
	res, err := Verify(context.Background(), w.upload(func(stream string) string {
		return regexp.MustCompile(`(?m)^M \d+ \S+ (gone|doc)\n`).ReplaceAllString(stream, "")
	}))
	if err != nil {
		t.Fatal(err)
	}
	empty, doc := run(t, w.repo, "", "rev-parse", tip+":gone"), run(t, w.repo, "", "rev-parse", w.commits[2]+":doc")
	if !res.Removed[empty] || !slices.Equal(res.RemovedBlobs, []string{doc}) {
		t.Errorf("kept out: %v, want only %s", res.RemovedBlobs, doc)
	}
}
