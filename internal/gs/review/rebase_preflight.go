package review

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// publishUnpushedStackEdit runs before a server-side rebase. The server
// rebases the stack its own manifest describes, and the manifest refresh
// afterwards (syncManifestFromServer) keeps only never-pushed rows at the top
// of the stack. A split or fold this clone has not pushed (--no-push, or a
// push that failed) would be dropped, and a split's new review left open with
// no commits. So push the edit first, and the server rebases the stack the
// user actually has. When the server's stack also moved since the last push,
// the edit cannot be pushed as it is: refuse and name it, before the server
// changes anything.
func publishUnpushedStackEdit(ctx context.Context, c *client, wd, repo, branch string, w io.Writer) error {
	local, err := manifest.LoadForBranch(wd, branch)
	if err != nil || local == nil || len(local.Reviews) == 0 {
		return nil // no stack here (or another branch's): nothing of ours to drop
	}
	if repostate.ManifestMirrored(ctx, wd, local) || c == nil || c.cfg == nil {
		return nil // the server has seen this exact manifest
	}
	bm, err := reviewclient.FetchBranch(ctx, reviewclient.New(c.cfg), repo, branch)
	if err != nil || bm == nil || bm.Manifest == nil {
		return nil // let the rebase itself report the server's answer
	}
	var reviews func(context.Context) ([]reviewclient.ReviewSummary, error)
	if lister := c.branchReviews(repo); lister != nil {
		reviews = func(ctx context.Context) ([]reviewclient.ReviewSummary, error) { return lister(ctx, branch) }
	}
	edit := repostate.UnpushedStackEdit(ctx, wd, branch, local, bm, reviews)
	if edit.Change == "" {
		return nil
	}
	if !edit.ServerUnchanged {
		return repostate.RecoveryErr(
			fmt.Sprintf("your stack has a change the server has not seen (%s), and the server's stack changed since your last push; rebasing now would drop it", edit.Change),
			"gs sync   (it says how to keep or drop the change)",
		)
	}
	res, err := push.Push(ctx, push.Opts{Workdir: wd})
	if err != nil {
		msg := err.Error()
		var rec *repostate.Recovery
		if errors.As(err, &rec) {
			msg = rec.Msg
		}
		return repostate.RecoveryErr(
			fmt.Sprintf("your stack has a change the server has not seen (%s), and pushing it before the rebase failed: %s", edit.Change, msg),
			"gs sync",
		)
	}
	fmt.Fprintf(w, "pushed your stack change (%s) first, so the server rebases the stack you have\n", edit.Change)
	for _, ps := range res.Patchsets {
		fmt.Fprintf(w, "%s patchset %d (%s)\n", render.SafeLine(ps.ReviewID), ps.Num, render.PatchsetKind(ps.Kind))
	}
	return nil
}
