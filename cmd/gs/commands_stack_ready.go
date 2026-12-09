package main

import (
	"context"
	"fmt"
	"os"
	"slices"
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
	} else if id, err = topReviewID(wd, "gs stack ready [r<n>]"); err != nil {
		return fmt.Errorf("usage: gs stack ready [r<n>] (no current branch stack; pass a review id)")
	}
	line, err := reviewclient.SetReadyLine(ctx, reviewclient.New(cfg), repo, id, ready)
	if err != nil {
		return err
	}
	if doc != nil {
		return emitJSON(doc, line)
	}
	fmt.Print(readyLineSummary(line, id, ready, renderOptions(c).Verbose))
	return nil
}

// readyLineSummary is what gs stack ready and gs stack draft print: one
// line saying which reviews moved and how many reviewers heard of it
// ("R12 to R14 ready; 2 reviewers notified"), and with verbose, one line
// per review that moved.
func readyLineSummary(line reviewclient.ReadyLine, id string, ready, verbose bool) string {
	var b strings.Builder
	switch {
	case len(line.NewlyReady) > 0:
		people := map[string]bool{}
		for _, n := range line.Notified {
			for _, h := range n.Reviewers {
				people[h] = true
			}
		}
		fmt.Fprintf(&b, "%s ready; %s\n", idRange(line.NewlyReady), countNotified(len(people)))
	case len(line.NoLongerReady) > 0:
		fmt.Fprintf(&b, "%s back to draft\n", idRange(line.NoLongerReady))
	case ready:
		fmt.Fprintf(&b, "%s already ready\n", id)
	default:
		fmt.Fprintf(&b, "%s already a draft\n", id)
	}
	if !verbose {
		return b.String()
	}
	notified := map[string][]string{}
	for _, n := range line.Notified {
		notified[n.ReviewID] = n.Reviewers
	}
	for _, rid := range line.NewlyReady {
		switch who, ok := notified[rid]; {
		case slices.Contains(line.Restored, rid):
			fmt.Fprintf(&b, "  %s  ready again, no one notified again\n", rid)
		case ok && len(who) > 0:
			fmt.Fprintf(&b, "  %s  notified %s\n", rid, strings.Join(who, ", "))
		default:
			fmt.Fprintf(&b, "  %s  no requested reviewers\n", rid)
		}
	}
	for _, rid := range line.NoLongerReady {
		fmt.Fprintf(&b, "  %s  draft\n", rid)
	}
	return b.String()
}

// idRange names ids, a run of reviews bottom first: "R12", or "R12 to R14".
func idRange(ids []string) string {
	if len(ids) == 1 {
		return ids[0]
	}
	return ids[0] + " to " + ids[len(ids)-1]
}

// countNotified says how many reviewers a move notified.
func countNotified(n int) string {
	switch n {
	case 0:
		return "no reviewers notified"
	case 1:
		return "1 reviewer notified"
	}
	return fmt.Sprintf("%d reviewers notified", n)
}
