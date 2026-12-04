package contracttest

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// runCommitFiles checks Stacks.CommitFiles: a commit built from file edits
// on the base the caller names, recorded the way a push of it would be.
func runCommitFiles(t *testing.T, newImpl Factory) {
	ctx := context.Background()
	s := newSeeded(t, newImpl)
	st := s.impl.Stacks
	req := func(branch, base string, edits ...gitserver.FileEdit) gitserver.CommitFilesRequest {
		return gitserver.CommitFilesRequest{
			Repo: s.repo, Branch: branch, Base: base, Edits: edits, Message: "edit\n\nbody",
			Author: gitserver.CommitAuthor{Name: "Ada", Email: "ada@example.com"}, ActorULID: pusherULID, DefaultBranch: "main",
		}
	}
	write := func(path, body string) gitserver.FileEdit {
		return gitserver.FileEdit{Path: path, Content: []byte(body)}
	}
	read := func(commit, path string) string {
		t.Helper()
		_, rc, err := s.impl.Reads.OpenBlob(ctx, gitserver.BlobRequest{Repo: s.repo, Commit: commit, Path: path})
		if err != nil {
			t.Fatalf("OpenBlob %s:%s: %v", commit, path, err)
		}
		defer rc.Close()
		body, _ := io.ReadAll(rc)
		return string(body)
	}
	refusedAs := func(what string, err error, status int, code string) {
		t.Helper()
		var se *gitserver.StackError
		if !errors.As(err, &se) || se.Status != status || se.Code != code {
			t.Errorf("%s: err = %v; want %d %s", what, err, status, code)
		}
	}

	t.Run("new branch with a review", func(t *testing.T) {
		r := req("api", s.c[1], write("src/foo.go", "package foo\n\nfunc Foo() int { return 1 }\n"), gitserver.FileEdit{Path: "docs/guide.md", Delete: true})
		r.NewReview, r.Title = true, "foo returns 1"
		res, err := st.CommitFiles(ctx, r)
		if err != nil {
			t.Fatalf("CommitFiles: %v", err)
		}
		if !res.CreatedBranch || res.Base != s.c[1] || res.Review == nil || !res.Review.Created || res.Review.Patchset != 1 || res.Review.Kind != "initial" {
			t.Fatalf("result = %+v (review %+v)", res, res.Review)
		}
		if got := read(res.Commit, "src/foo.go"); got != "package foo\n\nfunc Foo() int { return 1 }\n" {
			t.Errorf("src/foo.go = %q", got)
		}
		if listings, err := s.impl.Reads.ListTrees(ctx, gitserver.ListTreesRequest{Repo: s.repo, Commit: res.Commit, Paths: []string{"docs"}}); err != nil || listings[0].State != gitserver.TreeMissing {
			t.Errorf("docs after deleting its only file = %+v, %v", listings, err)
		}
		commits, err := s.impl.Reads.Commits(ctx, s.repo, []string{"api"})
		if err != nil || commits[0].SHA != res.Commit || len(commits[0].Parents) != 1 || commits[0].Parents[0] != s.c[1] ||
			commits[0].AuthorName != "Ada" || strings.TrimRight(commits[0].Message, "\n") != "edit\n\nbody" {
			t.Errorf("api's commit = %+v, %v", commits, err)
		}
		// Published as a push: a review change and one branch move.
		var moved, changed bool
		for _, ev := range s.cb.Events() {
			switch e := ev.(type) {
			case gitserver.BranchesMoved:
				if e.Cause == gitserver.CausePush && len(e.Moves) == 1 && e.Moves[0].Branch == "api" && e.Moves[0].New == res.Commit {
					moved = true
				}
			case gitserver.ReviewsChanged:
				if e.Cause == gitserver.CausePush && e.Branch == "api" && len(e.Patchsets) == 1 {
					changed = true
				}
			}
		}
		if !moved || !changed {
			t.Errorf("events = %#v; want the push's BranchesMoved and ReviewsChanged", s.cb.Events())
		}
	})

	t.Run("extends the top of a stack", func(t *testing.T) {
		res, err := st.CommitFiles(ctx, req("feature", s.c[3], write("src/new.go", "package src\n\nvar X = 1\n")))
		if err != nil {
			t.Fatalf("CommitFiles: %v", err)
		}
		if res.Review == nil || res.Review.ReviewID != s.reviews[1] || res.Review.Patchset != 2 || res.Review.Kind != "fast_forward" || res.Review.Created {
			t.Fatalf("review = %+v; want %s patchset 2, fast_forward", res.Review, s.reviews[1])
		}
		_, err = st.CommitFiles(ctx, req("feature", s.c[3], write("x.txt", "x\n")))
		refusedAs("a base the branch moved past", err, 409, "branch_moved")
		_, err = st.CommitFiles(ctx, req("feature", s.c[2], write("x.txt", "x\n")))
		refusedAs("a base below the top review", err, 409, "mid_stack")
	})

	t.Run("plain branch", func(t *testing.T) {
		res, err := st.CommitFiles(ctx, req("topic", s.c[4], write("topic.txt", "one\n")))
		if err != nil || res.Review != nil || res.CreatedBranch {
			t.Fatalf("CommitFiles = %+v, %v; want topic moved with no review", res, err)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		_, err := st.CommitFiles(ctx, req("main", s.c[1], write("x.txt", "x\n")))
		refusedAs("the default branch", err, 409, "base_branch")
		_, err = st.CommitFiles(ctx, req("b", s.c[1], write("README.md", "# widgets\n")))
		refusedAs("no change", err, 422, "no_change")
		_, err = st.CommitFiles(ctx, req("b", s.c[1], write("../x", "x\n")))
		refusedAs("a path outside the repo", err, 400, "invalid_path")
		s.cb.SetRefusePush(true)
		defer s.cb.SetRefusePush(false)
		_, err = st.CommitFiles(ctx, req("b", s.c[1], write("x.txt", "x\n")))
		refusedAs("a push the app refuses", err, 403, "contract_refused")
		refs, err := s.impl.Reads.Refs(ctx, s.repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range refs.Branches {
			if b.Name == "b" {
				t.Errorf("a refused commit created its branch: %+v", refs)
			}
		}
	})
}
