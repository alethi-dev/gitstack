package contracttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// runDiffs checks gitserver.Diffs: the compare and commit pages and the
// review diff's file list, file diffs and blobs.
func runDiffs(t *testing.T, s *seeded) {
	ctx := context.Background()
	d := s.impl.Diffs
	rng := gitserver.DiffRange{Base: s.c[1], Tip: s.c[3]}

	t.Run("FileList", func(t *testing.T) {
		got, err := d.FileList(ctx, s.repo, rng)
		if err != nil {
			t.Fatal(err)
		}
		want := []gitserver.FileChange{
			{Path: "README.md", Status: "M", Added: 2},
			{Path: "src/new.go", Status: "A", Added: 1},
		}
		if got.Base != s.c[1] || len(got.Files) != len(want) {
			t.Fatalf("FileList = %+v, want base c1 and %+v", got, want)
		}
		for i := range want {
			if got.Files[i] != want[i] {
				t.Errorf("FileList file %d = %+v, want %+v", i, got.Files[i], want[i])
			}
		}
	})

	t.Run("PatchsetDiff", func(t *testing.T) {
		r1, r2 := s.reviews[0], s.reviews[1]
		got, err := d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{Repo: s.repo, ReviewID: r1, Stat: true})
		if err != nil || got.Patchset != 1 || got.Base != s.c[1] || got.Tip != s.c[2] ||
			got.Stat == nil || *got.Stat != (gitserver.DiffStat{Files: 1, Added: 2}) {
			t.Errorf("PatchsetDiff(%s, latest) = %+v %+v, %v; want c1..c2, 1 file +2", r1, got, got.Stat, err)
		}
		// Higher up the stack the diff starts at the review below; with no
		// Stat asked for there is none.
		got, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{Repo: s.repo, ReviewID: r2, Patchset: 1})
		if err != nil || got.Base != s.c[2] || got.Tip != s.c[3] || got.Stat != nil {
			t.Errorf("PatchsetDiff(%s, 1) = %+v, %v; want c2..c3", r2, got, err)
		}
		// A bottom review recorded with no base starts where its tip forked
		// from the base branch; the caller's copy of the review is used.
		got, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{
			Repo: s.repo, ReviewID: r2, Stat: true,
			Review: &gitserver.DiffReview{BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, TipSHA: s.c[3]}}},
		})
		if err != nil || got.Base != s.c[1] || got.Tip != s.c[3] || got.Stat == nil || *got.Stat != (gitserver.DiffStat{Files: 2, Added: 3}) {
			t.Errorf("PatchsetDiff(empty base) = %+v %+v, %v; want c1..c3, 2 files +3", got, got.Stat, err)
		}
		// A bottom review that landed by fast-forward has its tip on the
		// base branch (c1 is main's tip); its diff starts at the recorded
		// landed base. Without one the diff is empty.
		got, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{
			Repo: s.repo, ReviewID: r1, Stat: true,
			Review: &gitserver.DiffReview{BaseBranch: "main", LandedBaseSHA: s.c[0], Patchsets: []store.Patchset{{Num: 1, TipSHA: s.c[1]}}},
		})
		if err != nil || got.Base != s.c[0] || got.Tip != s.c[1] || got.Stat == nil || *got.Stat != (gitserver.DiffStat{Files: 2, Added: 3}) {
			t.Errorf("PatchsetDiff(landed on base) = %+v %+v, %v; want c0..c1, 2 files +3", got, got.Stat, err)
		}
		got, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{
			Repo: s.repo, ReviewID: r1, Stat: true,
			Review: &gitserver.DiffReview{BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, TipSHA: s.c[1]}}},
		})
		if err != nil || got.Base != s.c[1] || got.Stat == nil || *got.Stat != (gitserver.DiffStat{}) {
			t.Errorf("PatchsetDiff(on base, no landed base) = %+v %+v, %v; want base c1, no files", got, got.Stat, err)
		}
		_, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{Repo: s.repo, ReviewID: r1, Patchset: 9})
		wantErr(t, "PatchsetDiff of an unknown patchset", err, gitserver.ErrPatchsetNotFound)
		_, err = d.PatchsetDiff(ctx, gitserver.PatchsetDiffRequest{Repo: s.repo, ReviewID: "R999"})
		wantErr(t, "PatchsetDiff of an unknown review", err, gitserver.ErrReviewNotFound)
	})

	t.Run("FileDiff", func(t *testing.T) {
		var buf bytes.Buffer
		info, err := d.FileDiff(ctx, gitserver.FileDiffRequest{Repo: s.repo, Range: rng, Path: "README.md", MaxBytes: 1 << 20}, &buf)
		if err != nil {
			t.Fatal(err)
		}
		if info.Truncated || info.Change.Path != "README.md" || info.Change.Status != "M" ||
			!strings.Contains(buf.String(), "+stack one\n") || !strings.Contains(buf.String(), " # widgets\n") {
			t.Errorf("FileDiff(README.md) = %+v\n%s", info, buf.String())
		}
		buf.Reset()
		info, err = d.FileDiff(ctx, gitserver.FileDiffRequest{Repo: s.repo, Range: rng, Path: "README.md", MaxBytes: 10}, &buf)
		if err != nil || !info.Truncated || buf.Len() > 10 {
			t.Errorf("FileDiff(README.md, 10 bytes) = %+v, %d bytes, %v; want truncated", info, buf.Len(), err)
		}
		buf.Reset()
		_, err = d.FileDiff(ctx, gitserver.FileDiffRequest{Repo: s.repo, Range: rng, Path: "src/foo.go", MaxBytes: 1 << 20}, &buf)
		wantErr(t, "FileDiff of a file outside the diff", err, gitserver.ErrPathNotFound)
	})

	t.Run("DiffBlob", func(t *testing.T) {
		for _, commit := range []string{s.c[3], s.trees[3]} {
			_, rc, err := d.DiffBlob(ctx, gitserver.BlobRequest{Repo: s.repo, Commit: commit, Path: "src/new.go"})
			if err != nil {
				t.Fatalf("DiffBlob(%s): %v", commit, err)
			}
			body, err := io.ReadAll(rc)
			if cerr := rc.Close(); err == nil {
				err = cerr
			}
			if err != nil || string(body) != "package src\n" {
				t.Errorf("DiffBlob(%s) = %q, %v", commit, body, err)
			}
		}
		_, _, err := d.DiffBlob(ctx, gitserver.BlobRequest{Repo: s.repo, Commit: s.c[1], Path: "src/new.go"})
		wantErr(t, "DiffBlob of a missing path", err, gitserver.ErrPathNotFound)
	})

	t.Run("CommitDiff", func(t *testing.T) {
		got, err := d.CommitDiff(ctx, s.repo, "feature")
		if err != nil || got.Commit.SHA != s.c[3] || got.Base != s.c[2] || got.BaseTree != s.trees[2] {
			t.Errorf("CommitDiff(feature) = %+v, %v", got, err)
		}
		root, err := d.CommitDiff(ctx, s.repo, s.c[0])
		if err != nil || root.Commit.SHA != s.c[0] || root.BaseTree == "" {
			t.Errorf("CommitDiff(root) = %+v, %v; want the empty tree as its base", root, err)
		}
		_, err = d.CommitDiff(ctx, s.repo, "no-such-branch")
		wantErr(t, "CommitDiff of an unknown rev", err, gitserver.ErrUnknownRev)
	})

	t.Run("CommitTree", func(t *testing.T) {
		if got, err := d.CommitTree(ctx, s.repo, s.c[1]); err != nil || got != s.trees[1] {
			t.Errorf("CommitTree(c1) = %q, %v; want %s", got, err, s.trees[1])
		}
	})

	t.Run("MergeBase", func(t *testing.T) {
		if got, found, err := d.MergeBase(ctx, s.repo, s.c[3], s.c[1]); err != nil || !found || got != s.c[1] {
			t.Errorf("MergeBase(c3, c1) = %q %v, %v; want c1", got, found, err)
		}
	})

	t.Run("UncoveredDiff", func(t *testing.T) {
		if _, found, err := d.UncoveredDiff(ctx, s.repo, "feature"); err != nil || found {
			t.Errorf("UncoveredDiff(feature) found = %v, %v; every commit is covered", found, err)
		}
	})

	t.Run("PreviewBranchDelta", func(t *testing.T) {
		got, err := d.PreviewBranchDelta(ctx, gitserver.BranchDeltaRequest{
			Repo: s.repo, Base: "main", Compare: "topic", DefaultBranch: "main",
		})
		if err != nil || got.Commits != 1 || got.Files != 1 || got.Added != 2 || got.Removed != 0 || got.DefaultTitle != "topic" {
			t.Errorf("PreviewBranchDelta(main...topic) = %+v, %v", got, err)
		}
		// A branch that already has a stack is refused, as CreateReview
		// would refuse it.
		_, err = d.PreviewBranchDelta(ctx, gitserver.BranchDeltaRequest{
			Repo: s.repo, Base: "main", Compare: "feature", DefaultBranch: "main",
		})
		var se *gitserver.StackError
		if !errors.As(err, &se) {
			t.Errorf("PreviewBranchDelta(main...feature) err = %v, want a *StackError", err)
		}
	})
}
