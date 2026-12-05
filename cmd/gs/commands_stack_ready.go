package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/reviewid"
)

// The ready line (docs/design/2026-12-05-policy-star-checks.md): the
// reviews at or below it are ready, and only ready reviews ask their
// requested reviewers to look, show on other people's dashboards and run
// their checks. New reviews start above it, as drafts.

func stackReadyCommand() *cli.Command {
	return &cli.Command{
		Name:      "ready",
		Usage:     "Mark a review and every review below it ready for review (default: the top of the current stack)",
		ArgsUsage: "[r<n>]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			if c.NArg() > 1 {
				return fmt.Errorf("usage: gs stack ready [r<n>]")
			}
			return stackReadyLineAction(ctx, c, true)
		},
	}
}

func stackDraftCommand() *cli.Command {
	return &cli.Command{
		Name:      "draft",
		Usage:     "Make a review and every review above it drafts again, leaving the reviews below it ready",
		ArgsUsage: "<r<n>>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			if c.NArg() != 1 {
				return fmt.Errorf("usage: gs stack draft <r<n>>")
			}
			return stackReadyLineAction(ctx, c, false)
		},
	}
}

// stackReadyLineAction moves the ready line of the named review's stack:
// up to it (ready), or to just below it (draft).
func stackReadyLineAction(ctx context.Context, c *cli.Command, ready bool) error {
	doc := startJSON(c)
	defer doc.done()
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	var id string
	if c.NArg() > 0 {
		if id, err = reviewid.ParseID(c.Args().First()); err != nil {
			return err
		}
	} else if id, err = topReviewID(wd); err != nil {
		return fmt.Errorf("usage: gs stack ready [r<n>] (no current branch stack; pass a review id)")
	}
	line, err := reviewclient.SetReadyLine(ctx, reviewclient.New(cfg), repo, id, ready)
	if err != nil {
		return err
	}
	if doc != nil {
		return emitJSON(doc, line)
	}
	fmt.Println(readyLineSummary(line, id, ready))
	return nil
}

// readyLineSummary is the line gs stack ready and gs stack draft print.
func readyLineSummary(line reviewclient.ReadyLine, id string, ready bool) string {
	var where string
	if line.ReadyThrough == "" {
		where = "nothing in the stack is ready"
	} else {
		where = "ready through " + line.ReadyThrough
	}
	switch {
	case len(line.NewlyReady) > 0:
		return fmt.Sprintf("%s: %s now ready for review", where, strings.Join(line.NewlyReady, ", "))
	case len(line.NoLongerReady) > 0:
		return fmt.Sprintf("%s: %s back to draft", where, strings.Join(line.NoLongerReady, ", "))
	case ready:
		return fmt.Sprintf("%s: %s was already ready", where, id)
	default:
		return fmt.Sprintf("%s: %s was already a draft", where, id)
	}
}
