package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// mirrorPollInterval is how often gs submit reads the mirror status while it
// waits out a mirror_pending refusal (waitForMirrorPush).
var mirrorPollInterval = 3 * time.Second

// mirrorStatusRow is one ref of GET /repos/{ns}/{name}/mirror/status (server
// source: handleGitHubMirrorStatus in internal/server/httpapi/github_app.go).
type mirrorStatusRow struct {
	Ref string `json:"ref"`
	// ForgeSHA is the forge's tip for the branch.
	ForgeSHA string `json:"forge_sha"`
	// Pending is "queued" or "pushing" while a push of the branch to
	// PendingSHA is on its way ("" when none).
	Pending    string `json:"pending"`
	PendingSHA string `json:"pending_sha"`
}

// mirrorPending returns the refusal when err is a mirror_pending refusal:
// the push of the branch tip to GitHub is queued or running.
func mirrorPending(err error) *apiResponseError {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.code != "mirror_pending" {
		return nil
	}
	return apiErr
}

// waitForMirrorPush waits out a mirror_pending refusal: it polls the mirror
// status until GitHub has the tip, the branch moves, or the server no
// longer has a push of the tip on its way, and then returns nil so the
// caller lands again and the server decides afresh. It never gives up on
// its own: the server keeps a push pending only while it can still land.
// announce prints the wait line (once per tip). Ctrl-C stops the wait with
// an error naming the next steps.
func waitForMirrorPush(ctx context.Context, c *client, opts Options, refusal *apiResponseError, announce bool) error {
	parent := ctx
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	label, branch := refusal.reviewID, ""
	if agg, err := fetchAggregate(ctx, c, Options{RepoName: opts.RepoName, ReviewID: refusal.reviewID}); err == nil {
		branch = agg.BranchName
		if branch != "" && latestTip(agg) != refusal.forgeSHA {
			label = branch
		}
	}
	if label == "" {
		label = "the branch"
	}
	if announce {
		r := render.New(opts.Stdout, opts.Render)
		fmt.Fprintf(opts.Stdout, "waiting for GitHub to receive %s (%s) %s\n", r.ID(label), shortSHA(refusal.forgeSHA), r.Dim("(Ctrl-C to stop)"))
	}
	for {
		select {
		case <-ctx.Done():
			if parent.Err() != nil {
				return parent.Err()
			}
			return fmt.Errorf("stopped waiting for GitHub; %s has not landed\nnext: gs submit again\n  or: gs repo mirror-status   (shows the push to GitHub)", label)
		case <-time.After(mirrorPollInterval):
		}
		if branch == "" {
			return nil // no branch to read: the next land asks the server
		}
		row, err := mirrorRow(ctx, c, opts.RepoName, branch)
		switch {
		case ctx.Err() != nil:
			continue // Ctrl-C during the read: report the stop above
		case err != nil, row == nil, row.ForgeSHA != refusal.forgeSHA:
			return nil
		case row.Pending != "" && row.PendingSHA == refusal.forgeSHA:
			continue
		}
		return nil // GitHub has the tip, or nothing is on its way
	}
}

// mirrorRow is the mirror status of refs/heads/<branch>, nil when the server
// has no row for it.
func mirrorRow(ctx context.Context, c *client, repo, branch string) (*mirrorStatusRow, error) {
	var out struct {
		Refs []mirrorStatusRow `json:"refs"`
	}
	// include_missing adds rows for branches never pushed to GitHub.
	if err := c.do(ctx, "GET", "/repos/"+repo+"/mirror/status?include_missing=1", nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Refs {
		if out.Refs[i].Ref == "refs/heads/"+branch {
			return &out.Refs[i], nil
		}
	}
	return nil, nil
}
