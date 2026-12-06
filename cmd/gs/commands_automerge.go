package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/automerge"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// automergeOnNote is what a stack with automerge on does next.
const automergeOnNote = "the stack lands once every review is approved and CI is green"

// stackAutomergeAction implements `gs stack automerge [on|off]`. Bare, it
// reports the flag. The flag is per branch on the server, so it covers the
// whole stack whichever review it is set through.
func stackAutomergeAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return err
	}
	client := reviewclient.New(cfg)
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs stack automerge [on|off]")
	}
	switch c.Args().First() {
	case "":
		return printAutomerge(ctx, client, wd, repo, branch)
	case "on":
		return automergeOn(ctx, client, wd, repo, branch)
	case "off":
		if err := automergeOff(ctx, client, wd, repo, branch); err != nil {
			return err
		}
		fmt.Printf("automerge off for %s\n", branch)
		return nil
	default:
		return fmt.Errorf("usage: gs stack automerge [on|off]")
	}
}

// fetchServerStack returns the server's view of branch, or nil when the
// server has no such branch yet.
func fetchServerStack(ctx context.Context, client *reviewclient.Client, repo, branch string) (*reviewclient.BranchManifest, error) {
	bm, err := reviewclient.FetchBranch(ctx, client, repo, branch)
	if reviewclient.IsErrorCode(err, "branch_not_found") {
		return nil, nil
	}
	return bm, err
}

func printAutomerge(ctx context.Context, client *reviewclient.Client, wd, repo, branch string) error {
	bm, err := fetchServerStack(ctx, client, repo, branch)
	if err != nil {
		return err
	}
	switch {
	case bm != nil && bm.Automerge != nil && *bm.Automerge:
		fmt.Printf("automerge on for %s: %s\n", branch, automergeOnNote)
	case automerge.Pending(ctx, wd, branch):
		fmt.Printf("automerge turns on for %s at the next push of its stack\n", branch)
	case bm != nil && bm.Automerge == nil:
		fmt.Printf("automerge state for %s is unknown: the server did not report it\n", branch)
	default:
		fmt.Printf("automerge off for %s\n", branch)
	}
	return nil
}

// automergeOn turns automerge on now when the server already has the whole
// stack, and otherwise leaves it pending for the next push: switched on
// early, the server could land the reviews it has before the rest arrive.
func automergeOn(ctx context.Context, client *reviewclient.Client, wd, repo, branch string) error {
	if err := maybeHydrateManifest(ctx, wd); err != nil {
		return err
	}
	local, err := manifest.LoadForBranch(wd, branch)
	if err != nil {
		local = nil
	}
	bm, err := fetchServerStack(ctx, client, repo, branch)
	if err != nil {
		return err
	}
	var server *manifest.Manifest
	if bm != nil {
		server = bm.Manifest
	}
	if id := pushedStackReview(local, server); id != "" {
		if err := reviewclient.SetAutomerge(ctx, client, repo, id, true); err != nil {
			return err
		}
		if err := automerge.ClearPending(ctx, wd, branch); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s\n", render.Safe(err.Error()))
		}
		fmt.Printf("automerge on for %s: %s\n", branch, automergeOnNote)
		return nil
	}
	if err := automerge.SetPending(ctx, wd, branch); err != nil {
		return err
	}
	fmt.Printf("automerge turns on for %s at the next push of its stack\n", branch)
	return nil
}

// pushedStackReview returns a review id to set automerge through when the
// server's stack is the local one, or "" when the server has no stack yet or
// the local stack has changes it has not seen.
func pushedStackReview(local, server *manifest.Manifest) string {
	if server == nil || len(server.Reviews) == 0 {
		return ""
	}
	if local == nil || len(local.Reviews) == 0 {
		return server.Reviews[0].ReviewID
	}
	if local.BranchTip != server.BranchTip || len(local.Reviews) != len(server.Reviews) {
		return ""
	}
	for i := range local.Reviews {
		if local.Reviews[i] != server.Reviews[i] {
			return ""
		}
	}
	return server.Reviews[0].ReviewID
}

// automergeOff drops a pending request and turns the server flag off. Off
// never waits for a push: an early off cannot land anything.
func automergeOff(ctx context.Context, client *reviewclient.Client, wd, repo, branch string) error {
	if err := automerge.ClearPending(ctx, wd, branch); err != nil {
		return err
	}
	id := ""
	if bm, err := fetchServerStack(ctx, client, repo, branch); err != nil {
		return err
	} else if bm != nil && bm.Manifest != nil && len(bm.Manifest.Reviews) > 0 {
		id = bm.Manifest.Reviews[0].ReviewID
	}
	if id == "" {
		// Carved but not pushed: the reviews exist on the server already.
		if local, err := manifest.LoadForBranch(wd, branch); err == nil && len(local.Reviews) > 0 {
			id = local.Reviews[0].ReviewID
		}
	}
	if id == "" {
		return nil // no stack on the server, so nothing is on there
	}
	return reviewclient.SetAutomerge(ctx, client, repo, id, false)
}

// applyPendingAutomerge turns automerge on after a successful push when it
// is pending for the current branch. The push already succeeded, so a
// failure here is a warning, and the request stays pending for the next push.
func applyPendingAutomerge(ctx context.Context, client *reviewclient.Client, wd, repo string) {
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil || !automerge.Pending(ctx, wd, branch) {
		return
	}
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || len(m.Reviews) == 0 {
		return // no stack pushed yet; keep waiting
	}
	if err := reviewclient.SetAutomerge(ctx, client, repo, m.Reviews[0].ReviewID, true); err != nil {
		if reviewclient.IsErrorCode(err, "automerge_disabled") {
			_ = automerge.ClearPending(ctx, wd, branch)
			fmt.Fprintf(os.Stderr, "warning: automerge was not turned on: this server does not support it\n")
			return
		}
		fmt.Fprintf(os.Stderr, "warning: the push succeeded, but turning on automerge failed: %s\n", render.Safe(err.Error()))
		fmt.Fprintf(os.Stderr, "  automerge is retried on the next push; or run: gs stack automerge on\n")
		return
	}
	if err := automerge.ClearPending(ctx, wd, branch); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s\n", render.Safe(err.Error()))
	}
	fmt.Printf("automerge on: %s\n", automergeOnNote)
}

// requestCreateAutomerge applies a create's --automerge flag once the review
// is carved. On waits for the push (see automergeOn); --automerge=false
// turns it off at once.
func requestCreateAutomerge(ctx context.Context, c *cli.Command, client *reviewclient.Client, wd, repo string) {
	if !c.IsSet("automerge") {
		return
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err == nil {
		if c.Bool("automerge") {
			err = automerge.SetPending(ctx, wd, branch)
		} else {
			err = automergeOff(ctx, client, wd, repo, branch)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the review was created, but setting automerge failed: %s\n", render.Safe(err.Error()))
		fmt.Fprintf(os.Stderr, "  next: gs stack automerge %s\n", onOff(c.Bool("automerge")))
	}
}

// noteAutomergeWaiting says so when a carve's automerge request is still
// waiting because the carve did not push.
func noteAutomergeWaiting(ctx context.Context, wd string) {
	if branch, err := manifest.CurrentBranch(ctx, wd); err == nil && automerge.Pending(ctx, wd, branch) {
		fmt.Println("automerge turns on when the stack is pushed")
	}
}

// automergeFlagArg renders the create's --automerge flag for a recovery hint.
func automergeFlagArg(c *cli.Command) string {
	switch {
	case !c.IsSet("automerge"):
		return ""
	case c.Bool("automerge"):
		return " --automerge"
	default:
		return " --automerge=false"
	}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
