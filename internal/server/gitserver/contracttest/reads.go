package contracttest

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids are SHA-1
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// runReads checks gitserver.Reads: refs, revs, trees, blobs and the code
// browser's log.
func runReads(t *testing.T, s *seeded) {
	ctx := context.Background()
	r := s.impl.Reads
	missing := newRepoID(t, "acme", "missing")

	t.Run("Refs", func(t *testing.T) {
		refs, err := r.Refs(ctx, s.repo)
		if err != nil {
			t.Fatal(err)
		}
		want := []gitserver.Branch{{Name: "feature", SHA: s.c[3]}, {Name: "main", SHA: s.c[1]}, {Name: "topic", SHA: s.c[4]}}
		if refs.DefaultBranch != "main" || !slices.Equal(refs.Branches, want) {
			t.Errorf("Refs = %+v, want default main and %+v", refs, want)
		}
		_, err = r.Refs(ctx, missing)
		wantErr(t, "Refs of a missing repo", err, gitserver.ErrRepoNotFound)
	})

	t.Run("ResolveRev", func(t *testing.T) {
		got, err := r.ResolveRev(ctx, s.repo, "main")
		if err != nil || got != (gitserver.ResolvedRev{SHA: s.c[1], Branch: true}) {
			t.Errorf("ResolveRev(main) = %+v, %v", got, err)
		}
		got, err = r.ResolveRev(ctx, s.repo, s.c[0])
		if err != nil || got != (gitserver.ResolvedRev{SHA: s.c[0]}) {
			t.Errorf("ResolveRev(c0) = %+v, %v", got, err)
		}
		_, err = r.ResolveRev(ctx, s.repo, "no-such-branch")
		wantErr(t, "ResolveRev of an unknown rev", err, gitserver.ErrUnknownRev)
		_, err = r.ResolveRev(ctx, s.repo, "main^{/x}")
		wantErr(t, "ResolveRev of a history search", err, gitserver.ErrInvalidRev)
		_, err = r.ResolveRev(ctx, missing, "main")
		wantErr(t, "ResolveRev in a missing repo", err, gitserver.ErrRepoNotFound)
	})

	t.Run("ListTrees", func(t *testing.T) {
		got, err := r.ListTrees(ctx, gitserver.ListTreesRequest{
			Repo: s.repo, Commit: s.c[1], Paths: []string{"", "src", "README.md", "src/foo.go", "README.md/x", "nope"}, WithSizes: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []gitserver.TreeListing{
			{Path: "", State: gitserver.TreeListed, Entries: []gitserver.TreeEntry{
				{Name: "docs", Kind: gitserver.EntryTree, Mode: "040000"},
				{Name: "src", Kind: gitserver.EntryTree, Mode: "040000"},
				{Name: "README.md", Kind: gitserver.EntryBlob, Mode: "100644", Size: 10},
			}},
			{Path: "src", State: gitserver.TreeListed, Entries: []gitserver.TreeEntry{
				{Name: "bar", Kind: gitserver.EntryTree, Mode: "040000"},
				{Name: "foo.go", Kind: gitserver.EntryBlob, Mode: "100644", Size: 27},
			}},
			{Path: "README.md", State: gitserver.TreeNotADir},
			{Path: "src/foo.go", State: gitserver.TreeNotADir},
			{Path: "README.md/x", State: gitserver.TreeMissing},
			{Path: "nope", State: gitserver.TreeMissing},
		}
		// Each entry names its object: a file its blob id, which a client
		// compares its own copy against; a folder its tree id.
		blobs := map[string]string{"README.md": "# widgets\n", "foo.go": "package foo\n\nfunc Foo() {}\n"}
		for i := range got {
			for j := range got[i].Entries {
				e := &got[i].Entries[j]
				if body, ok := blobs[e.Name]; ok && e.SHA != blobID(body) {
					t.Errorf("%s/%s sha = %q; want its blob id %s", got[i].Path, e.Name, e.SHA, blobID(body))
				}
				if len(e.SHA) != 40 {
					t.Errorf("%s/%s sha = %q; want an object id", got[i].Path, e.Name, e.SHA)
				}
				e.SHA = ""
			}
		}
		if !equalListings(got, want) {
			t.Errorf("ListTrees =\n %+v\nwant\n %+v", got, want)
		}
		_, err = r.ListTrees(ctx, gitserver.ListTreesRequest{Repo: s.repo, Commit: "0123456789012345678901234567890123456789", Paths: []string{""}})
		wantErr(t, "ListTrees of an unknown commit", err, gitserver.ErrUnknownRev)
	})

	t.Run("StatBlob and OpenBlob", func(t *testing.T) {
		req := gitserver.BlobRequest{Repo: s.repo, Commit: s.c[1], Path: "src/foo.go"}
		info, err := r.StatBlob(ctx, req)
		if err != nil || info.Size != 27 || info.Mode != "100644" || len(info.BlobSHA) != 40 {
			t.Errorf("StatBlob = %+v, %v", info, err)
		}
		oinfo, rc, err := r.OpenBlob(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || string(body) != fixtureFiles[1]["src/foo.go"] || oinfo != info {
			t.Errorf("OpenBlob = %+v %q, %v; want %+v", oinfo, body, err, info)
		}

		capped := req
		capped.MaxBytes = 5
		_, _, err = r.OpenBlob(ctx, capped)
		wantErr(t, "OpenBlob over MaxBytes", err, gitserver.ErrBlobTooLarge)
		dir := req
		dir.Path = "src"
		_, err = r.StatBlob(ctx, dir)
		wantErr(t, "StatBlob of a directory", err, gitserver.ErrNotABlob)
		nope := req
		nope.Path = "src/nope.go"
		_, _, err = r.OpenBlob(ctx, nope)
		wantErr(t, "OpenBlob of a missing path", err, gitserver.ErrPathNotFound)
	})

	t.Run("Commits", func(t *testing.T) {
		got, err := r.Commits(ctx, s.repo, []string{"main", "feature", "no-such-branch"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 || got[0].SHA != s.c[1] || got[1].SHA != s.c[3] || got[2].SHA != "" {
			t.Fatalf("Commits = %+v", got)
		}
		c := got[0]
		if c.Subject != "add guide" || strings.TrimSpace(c.Message) != fixtureMessages[1] || c.AuthorName != "Ada" ||
			c.AuthorEmail != "ada@example.com" || len(c.Parents) != 1 || c.Parents[0] != s.c[0] ||
			!c.AuthorTime.Equal(commitTime(1)) || !c.CommitterTime.Equal(commitTime(1)) {
			t.Errorf("Commits(main) = %+v", c)
		}
	})

	t.Run("Log", func(t *testing.T) {
		got, err := r.Log(ctx, gitserver.LogRequest{Repo: s.repo, From: s.c[3]})
		if err != nil || !slices.Equal(commitSHAs(got), []string{s.c[3], s.c[2], s.c[1], s.c[0]}) {
			t.Errorf("Log(c3) = %v, %v", commitSHAs(got), err)
		}
		got, err = r.Log(ctx, gitserver.LogRequest{Repo: s.repo, From: s.c[3], Path: "src/foo.go"})
		if err != nil || !slices.Equal(commitSHAs(got), []string{s.c[1], s.c[0]}) {
			t.Errorf("Log(c3, src/foo.go) = %v, %v", commitSHAs(got), err)
		}
		got, err = r.Log(ctx, gitserver.LogRequest{Repo: s.repo, From: s.c[3], Limit: 2})
		if err != nil || !slices.Equal(commitSHAs(got), []string{s.c[3], s.c[2]}) {
			t.Errorf("Log(c3, limit 2) = %v, %v", commitSHAs(got), err)
		}
	})

	t.Run("CountCommits", func(t *testing.T) {
		got, err := r.CountCommits(ctx, s.repo, []gitserver.CommitRange{
			{Include: "feature", Exclude: "main"},
			{Include: "main"},
			{Include: "no-such-branch", Exclude: "main"},
		})
		if err != nil || len(got) != 3 || got[0] != 2 || got[1] != 2 || got[2] != -1 {
			t.Errorf("CountCommits = %v, %v; want [2 2 -1]", got, err)
		}
	})
}

func equalListings(a, b []gitserver.TreeListing) bool {
	return slices.EqualFunc(a, b, func(x, y gitserver.TreeListing) bool {
		return x.Path == y.Path && x.State == y.State && slices.Equal(x.Entries, y.Entries)
	})
}

func commitSHAs(cs []gitserver.Commit) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.SHA
	}
	return out
}

// blobID is git's object id for a file holding body.
func blobID(body string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(body), body)))) //nolint:gosec // git's object ids are SHA-1
}
