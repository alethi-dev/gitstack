package server

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// CommitDiffRefs resolves the diff base for a commit: its first parent (and that
// parent's tree), or the empty tree for a root commit. resolvedSHA is the full
// commit SHA. Shared by the commit detail page and the per-file diff API so both
// diff the same parent→commit range. Returns ErrUnknownRev for an unknown SHA.
func CommitDiffRefs(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, sha string) (base, baseTree, resolvedSHA string, err error) {
	cd, err := diffs.CommitDiff(ctx, repo, sha)
	if err != nil {
		return "", "", "", err
	}
	return cd.Base, cd.BaseTree, cd.Commit.SHA, nil
}

// LoadCommitDetail builds the commit detail page data for sha: the full commit
// message plus the commit's diff (vs its first parent) wired into the shared
// diff-viewer widget. found is false (with a nil error) when sha does not
// resolve, so the caller can 404. diffViewerSrc/bootstrapSrc come from the
// Server's asset resolver.
func LoadCommitDetail(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, sha, csrf, diffViewerSrc, bootstrapSrc string) (views.CommitDetailData, bool, error) {
	ns, name := repo.Namespace, repo.Name
	cd, err := diffs.CommitDiff(ctx, repo, sha)
	if errors.Is(err, ErrUnknownRev) {
		return views.CommitDetailData{}, false, nil
	}
	if err != nil {
		return views.CommitDetailData{}, false, err
	}
	commit, full, base := cd.Commit, cd.Commit.SHA, cd.Base

	// computeFileList resolves the diff range itself, so it needs only the
	// base; the base tree is forwarded to ComputeFileDiff by the per-file
	// diff API.
	rows, err := computeFileList(ctx, diffs, repo, base, full, "", nil)
	if err != nil {
		return views.CommitDetailData{}, false, err
	}
	lineSummary := allReviewLineSummary(rows)

	subject, body := splitCommitMessage(commit.Message)
	parentSHA, parentShort := "", ""
	if len(commit.Parents) > 0 {
		parentSHA = commit.Parents[0]
		parentShort = parentSHA[:min(len(parentSHA), 7)]
	}
	when := commit.CommitterTime

	data := views.CommitDetailData{
		Namespace:      ns,
		Name:           name,
		Repo:           ns + "/" + name,
		CSRF:           csrf,
		SHA:            full,
		ShortSHA:       full[:min(len(full), 7)],
		Subject:        subject,
		Body:           body,
		Author:         commit.AuthorName,
		WhenAbs:        when.UTC().Format("2006-01-02 15:04 MST"),
		WhenRel:        relativeTimeShort(when),
		ParentSHA:      parentSHA,
		ParentShortSHA: parentShort,
		FileCount:      len(rows),
		AddedLines:     lineSummary.Added,
		RemovedLines:   lineSummary.Removed,
		HistoryURL:     "/" + ns + "/" + name + "/history/commits",
		DiffViewerSrc:  diffViewerSrc,
		BootstrapSrc:   bootstrapSrc,
		DiffViewerProps: views.DiffViewerProps{
			ReviewID:         "commit",
			PatchsetNum:      0,
			Repo:             ns + "/" + name,
			TipSha:           full,
			Base:             "parent",
			Files:            diffViewerFiles(rows),
			Comments:         []aggregate.Comment{},
			CommentsDisabled: true,
			DiffUrl:          commitDiffURL(ns, name, full),
		},
	}
	return data, true, nil
}

// commitDiffURL is the per-file diff API the diff-viewer widget lazy-loads hunks
// from for a single commit. The full commit id and the render version pin
// each file's diff, so the browser caches it for good.
func commitDiffURL(ns, name, sha string) string {
	return fmt.Sprintf(
		"/api/v1/repos/%s/%s/commit/%s/diff?%s",
		url.PathEscape(ns),
		url.PathEscape(name),
		url.PathEscape(sha),
		url.Values{"rv": {DiffRenderVersion()}}.Encode(),
	)
}

// splitCommitMessage splits a commit message into its subject (first line) and
// the remaining body (trimmed). Body is empty when there is no message beyond
// the subject.
func splitCommitMessage(msg string) (subject, body string) {
	msg = strings.ReplaceAll(msg, "\r\n", "\n")
	subject, rest, _ := strings.Cut(strings.TrimRight(msg, "\n"), "\n")
	return strings.TrimSpace(subject), strings.TrimSpace(rest)
}
