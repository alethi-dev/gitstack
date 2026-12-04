package contracttest

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// runHistory checks gitserver.History: the History pages, the commit page
// and the navbar's commit lookup.
func runHistory(t *testing.T, s *seeded) {
	ctx := context.Background()
	h := s.impl.History

	t.Run("ResolveCommit", func(t *testing.T) {
		if got, err := h.ResolveCommit(ctx, s.repo, "feature~1"); err != nil || got != s.c[2] {
			t.Errorf("ResolveCommit(feature~1) = %q, %v; want c2", got, err)
		}
		_, err := h.ResolveCommit(ctx, s.repo, "no-such-branch")
		wantErr(t, "ResolveCommit of an unknown rev", err, gitserver.ErrUnknownRev)
		_, err = h.ResolveCommit(ctx, s.repo, ":/x")
		wantErr(t, "ResolveCommit of a history search", err, gitserver.ErrInvalidRev)
	})

	t.Run("BranchLog", func(t *testing.T) {
		got, err := h.BranchLog(ctx, s.repo, "feature", 2)
		if err != nil || !got.More || !slices.Equal(entrySHAs(got.Commits), []string{s.c[3], s.c[2]}) {
			t.Errorf("BranchLog(feature, 2) = %+v, %v", got, err)
		}
		if len(got.Commits) > 0 && (got.Commits[0].Subject != "new file" || got.Commits[0].AuthorName != "Ada") {
			t.Errorf("BranchLog entry = %+v", got.Commits[0])
		}
		got, err = h.BranchLog(ctx, s.repo, "main", 10)
		if err != nil || got.More || !slices.Equal(entrySHAs(got.Commits), []string{s.c[1], s.c[0]}) {
			t.Errorf("BranchLog(main, 10) = %+v, %v", got, err)
		}
		got, err = h.BranchLog(ctx, s.repo, "no-such-branch", 10)
		if err != nil || len(got.Commits) != 0 {
			t.Errorf("BranchLog of an unknown rev = %+v, %v; want none", got, err)
		}
	})

	t.Run("DescribeCommits", func(t *testing.T) {
		got, err := h.DescribeCommits(ctx, s.repo, []string{s.c[0], s.c[2]}, false)
		if err != nil || !slices.Equal(entrySHAs(got), []string{s.c[0], s.c[2]}) {
			t.Errorf("DescribeCommits in order = %v, %v", entrySHAs(got), err)
		}
		got, err = h.DescribeCommits(ctx, s.repo, []string{s.c[0], s.c[2]}, true)
		if err != nil || !slices.Equal(entrySHAs(got), []string{s.c[2], s.c[0]}) {
			t.Errorf("DescribeCommits newest first = %v, %v", entrySHAs(got), err)
		}
	})

	t.Run("CommitMessages", func(t *testing.T) {
		got, err := h.CommitMessages(ctx, s.repo, []string{s.c[3], s.c[1]})
		if err != nil {
			t.Fatal(err)
		}
		want := []gitserver.CommitMessage{
			{SHA: s.c[3], AuthorName: "Ada", AuthorEmail: "ada@example.com", CommitterTime: commitTime(3), Subject: "new file"},
			{SHA: s.c[1], AuthorName: "Ada", AuthorEmail: "ada@example.com", CommitterTime: commitTime(1), Subject: "add guide", Body: "With a body."},
		}
		if len(got) != len(want) {
			t.Fatalf("CommitMessages = %+v, want %+v", got, want)
		}
		for i := range want {
			if g := got[i]; g.SHA != want[i].SHA || g.AuthorName != want[i].AuthorName || g.AuthorEmail != want[i].AuthorEmail ||
				!g.CommitterTime.Equal(want[i].CommitterTime) || g.Subject != want[i].Subject || g.Body != want[i].Body {
				t.Errorf("CommitMessages[%d] = %+v, want %+v", i, g, want[i])
			}
		}
		if got, err := h.CommitMessages(ctx, s.repo, nil); err != nil || len(got) != 0 {
			t.Errorf("CommitMessages(none) = %+v, %v", got, err)
		}
	})

	t.Run("CommitStats", func(t *testing.T) {
		got, err := h.CommitStats(ctx, s.repo, []string{s.c[1], s.c[3]})
		if err != nil {
			t.Fatal(err)
		}
		// c1 adds docs/guide.md (1 line) and rewrites src/foo.go (+2);
		// c3 adds src/new.go (1 line).
		if got[s.c[1]] != (gitserver.LineStats{Added: 3}) || got[s.c[3]] != (gitserver.LineStats{Added: 1}) {
			t.Errorf("CommitStats = %+v", got)
		}
	})

	t.Run("CountReachable", func(t *testing.T) {
		if n, err := h.CountReachable(ctx, s.repo, "feature"); err != nil || n != 4 {
			t.Errorf("CountReachable(feature) = %d, %v; want 4", n, err)
		}
		if n, err := h.CountReachable(ctx, s.repo, "no-such-branch"); err != nil || n != 0 {
			t.Errorf("CountReachable of an unknown rev = %d, %v; want 0", n, err)
		}
	})

	t.Run("PathCommits", func(t *testing.T) {
		got, err := h.PathCommits(ctx, s.repo, "feature", "README.md", 10)
		if err != nil || !slices.Equal(got, []string{s.c[2], s.c[0]}) {
			t.Errorf("PathCommits(feature, README.md) = %v, %v", got, err)
		}
		got, err = h.PathCommits(ctx, s.repo, "feature", "README.md", 1)
		if err != nil || !slices.Equal(got, []string{s.c[2]}) {
			t.Errorf("PathCommits(max 1) = %v, %v", got, err)
		}
	})

	t.Run("CommitsByPrefix", func(t *testing.T) {
		got, err := h.CommitsByPrefix(ctx, s.repo, s.c[3][:8], 0, 0)
		if err != nil || !slices.Equal(got, []string{s.c[3]}) {
			t.Errorf("CommitsByPrefix(%s) = %v, %v", s.c[3][:8], got, err)
		}
	})

	t.Run("FirstParentNeighbors", func(t *testing.T) {
		got, err := h.FirstParentNeighbors(ctx, s.repo, "feature", s.c[2], 10)
		if err != nil || got != (gitserver.Neighbors{Found: true, Newer: s.c[3], Older: s.c[1]}) {
			t.Errorf("FirstParentNeighbors(c2) = %+v, %v", got, err)
		}
		got, err = h.FirstParentNeighbors(ctx, s.repo, "main", s.c[3], 10)
		if err != nil || got.Found {
			t.Errorf("FirstParentNeighbors of a commit off the walk = %+v, %v", got, err)
		}
	})

	t.Run("LastChange", func(t *testing.T) {
		got, found, err := h.LastChange(ctx, s.repo, s.c[3], "src/foo.go")
		if err != nil || !found || got.SHA != s.c[1] || got.Subject != "add guide" {
			t.Errorf("LastChange(c3, src/foo.go) = %+v %v, %v; want c1", got, found, err)
		}
		got, found, err = h.LastChange(ctx, s.repo, s.c[3], "")
		if err != nil || !found || got.SHA != s.c[3] {
			t.Errorf("LastChange(c3, whole tree) = %+v %v, %v; want c3", got, found, err)
		}
	})

	t.Run("AuthorLog", func(t *testing.T) {
		var buf bytes.Buffer
		res, err := h.AuthorLog(ctx, gitserver.AuthorLogRequest{Repo: s.repo, Branch: "feature"}, &buf)
		if err != nil || res.Tip != s.c[3] || !res.Rewalked {
			t.Fatalf("AuthorLog(feature) = %+v, %v", res, err)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			e, ok := gitserver.ParseAuthorLine(l)
			if !ok || e.Email != "ada@example.com" {
				t.Fatalf("AuthorLog line %q", l)
			}
			got = append(got, e.SHA)
		}
		if !slices.Equal(got, []string{s.c[3], s.c[2], s.c[1], s.c[0]}) {
			t.Errorf("AuthorLog commits = %v", got)
		}

		buf.Reset()
		res, err = h.AuthorLog(ctx, gitserver.AuthorLogRequest{Repo: s.repo, Branch: "feature", Since: s.c[1]}, &buf)
		if err != nil || res.Rewalked || strings.Count(buf.String(), "\n") != 2 {
			t.Errorf("AuthorLog(feature since c1) = %+v %q, %v; want 2 lines", res, buf.String(), err)
		}

		buf.Reset()
		res, err = h.AuthorLog(ctx, gitserver.AuthorLogRequest{Repo: s.repo, Branch: "no-such-branch"}, &buf)
		if err != nil || res.Tip != "" || buf.Len() != 0 {
			t.Errorf("AuthorLog of a missing branch = %+v %q, %v", res, buf.String(), err)
		}
	})
}

func entrySHAs(es []gitserver.LogEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.SHA
	}
	return out
}
