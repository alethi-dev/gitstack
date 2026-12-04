package server

import (
	"context"
	"strings"

	gsmanifest "github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/views"
)

type UncoveredDiffTarget struct {
	Segment     views.UncoveredCommitSegment
	BaseTreeSHA string
	BaseReview  string
}

// ResolveUncoveredDiffTarget is the diff target of branch's uncovered
// commits (the ones above its manifest's top review); found is false when
// there are none.
func ResolveUncoveredDiffTarget(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, branch string) (UncoveredDiffTarget, bool, error) {
	t, found, err := diffs.UncoveredDiff(ctx, repo, branch)
	if err != nil || !found {
		return UncoveredDiffTarget{}, false, err
	}
	return UncoveredDiffTarget{
		Segment:     uncoveredSegmentView(branch, &t.Segment),
		BaseTreeSHA: t.BaseTreeSHA,
		BaseReview:  t.BaseReview,
	}, true, nil
}

// uncoveredTargetFromStack is ResolveUncoveredDiffTarget from a stack the
// git side already read.
func uncoveredTargetFromStack(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, sv gitserver.StackView) (UncoveredDiffTarget, bool, error) {
	if sv.Manifest == nil || len(sv.Manifest.Reviews) == 0 || sv.Uncovered == nil {
		return UncoveredDiffTarget{}, false, nil
	}
	segment := uncoveredSegmentView(sv.Branch, sv.Uncovered)
	baseTree, err := diffs.CommitTree(ctx, repo, segment.BaseSHA)
	if err != nil {
		return UncoveredDiffTarget{}, false, err
	}
	return UncoveredDiffTarget{
		Segment:     segment,
		BaseTreeSHA: baseTree,
		BaseReview:  sv.Manifest.Reviews[len(sv.Manifest.Reviews)-1].ReviewID,
	}, true, nil
}

// loadUncoveredCommitSegment is the run of commits on branch above m's top
// review (zero for none).
func loadUncoveredCommitSegment(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, branch string, m *gsmanifest.Manifest) (views.UncoveredCommitSegment, error) {
	if branch == "" || m == nil || len(m.Reviews) == 0 {
		return views.UncoveredCommitSegment{}, nil
	}
	baseSHA := strings.TrimSpace(m.Reviews[len(m.Reviews)-1].TipSHA)
	if baseSHA == "" {
		return views.UncoveredCommitSegment{}, nil
	}
	seg, err := diffs.UncoveredSegment(ctx, repo, branch, baseSHA)
	if err != nil {
		return views.UncoveredCommitSegment{}, err
	}
	return uncoveredSegmentView(branch, seg), nil
}

func shortSHAForUI(sha string) string {
	if len(sha) >= 7 {
		return sha[:7]
	}
	return sha
}
