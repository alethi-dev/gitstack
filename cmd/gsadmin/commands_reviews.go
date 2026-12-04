package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reviewsCommand groups the operator verbs for review data kept in
// Postgres (docs/design/2026-10-20-review-data-in-postgres.md).
func reviewsCommand() *cli.Command {
	return &cli.Command{
		Name:  "reviews",
		Usage: "Operate on review data kept in Postgres",
		Commands: []*cli.Command{
			skipPushCommand(),
			checkSummariesCommand(),
		},
	}
}

// skipPushCommand force-records a branch whose catch-up keeps failing: for
// each manifest row whose tip is not its review's latest patchset, a
// patchset by the system user (force_push, which resets the review's
// LGTMs), then the branch counts as recorded up to its manifest. It shows
// what it would write and writes only with --yes naming the repo, since
// the patchsets are unclassified and stay in the review's history.
func skipPushCommand() *cli.Command {
	return &cli.Command{
		Name:      "skip-push",
		Usage:     "Record a branch whose catch-up keeps failing, as system force pushes (shows the plan without --yes)",
		ArgsUsage: "<ns>/<name> <branch>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "yes", Usage: "confirm by repeating ns/name; without it the command only shows what it would write"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			branch := c.Args().Get(1)
			if branch == "" {
				return fmt.Errorf("usage: gsadmin reviews skip-push <ns>/<name> <branch>")
			}
			target := ns + "/" + name
			dryRun := c.String("yes") == ""
			if !dryRun {
				if err := confirmDestructive(c, target, "force-record branch "+branch+" of"); err != nil {
					return err
				}
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.SkipPush(ctx, ns, name, branch, dryRun)
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				return printJSON(w, rep)
			}
			renderSkipPush(w, rep, target)
			return nil
		},
	}
}

func renderSkipPush(w io.Writer, rep *adminclient.SkipPushReport, target string) {
	recorded := "nothing"
	if rep.Recorded != "" {
		recorded = shortSHA(rep.Recorded)
	}
	fmt.Fprintf(w, "%s %s: manifest %s; the records reflect %s\n", rep.Repo, rep.Branch, shortSHA(rep.Manifest), recorded)
	if rep.Failures > 0 {
		fmt.Fprintf(w, "catch-up failed %d times in a row; last error: %s\n", rep.Failures, rep.LastError)
	}
	if rep.Unreadable != "" {
		fmt.Fprintf(w, "the manifest cannot be read (%s); it is recorded as a manifest with no reviews, and the next push records from nothing\n", rep.Unreadable)
	}
	verb := "writes"
	if rep.DryRun {
		verb = "would write"
	}
	var write, unreadable []gitserver.SkippedPatchset
	for _, p := range rep.Patchsets {
		if p.Unreadable != "" {
			unreadable = append(unreadable, p)
		} else {
			write = append(write, p)
		}
	}
	switch {
	case len(rep.Patchsets) == 0 && rep.Manifest == rep.Recorded:
		fmt.Fprintln(w, "the records are up to date; nothing to record")
	case len(write) == 0:
		fmt.Fprintf(w, "no patchset to write; %s only the recorded manifest\n", verb)
	default:
		fmt.Fprintf(w, "%s %d patchsets, by the system user:\n", verb, len(write))
		for _, p := range write {
			from := "no patchset"
			if p.FromTip != "" {
				from = shortSHA(p.FromTip)
			}
			note := ""
			switch {
			case p.Created:
				note = " (new record)"
			case store.ResetsLGTMs(p.Kind):
				note = " (resets LGTMs)"
			}
			fmt.Fprintf(w, "  %s patchset %d %s: %s to %s%s\n", p.ReviewID, p.Num, p.Kind, from, shortSHA(p.ToTip), note)
		}
	}
	if len(unreadable) > 0 {
		fmt.Fprintf(w, "no patchset for %d reviews git cannot read; landing them is refused until they are pushed again:\n", len(unreadable))
		for _, p := range unreadable {
			fmt.Fprintf(w, "  %s at %s: %s\n", p.ReviewID, shortSHA(p.ToTip), p.Unreadable)
		}
	}
	switch {
	case rep.DryRun:
		fmt.Fprintf(w, "nothing written: re-run with --yes %s to record\n", target)
	case rep.Written:
		fmt.Fprintln(w, "recorded; the branch's pushes are accepted again")
	}
}

// errSummaryDrift is the non-zero exit for a summary check that found a
// summary out of step with its op log and did not fix it.
var errSummaryDrift = errors.New("review summaries differ from their op logs")

// checkSummariesCommand compares every review's stored summary (its LGTM
// state and open-thread count, docs/design/2026-10-24-storage-performance.md)
// with the fold of its op log, through the server. With --fix it rewrites
// each one that differs from the op log, which is the truth; the server's
// hourly job does the same.
func checkSummariesCommand() *cli.Command {
	return &cli.Command{
		Name:  "check-summaries",
		Usage: "Compare every review summary with its op log (rewrites the ones that differ with --fix)",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "fix", Usage: "rewrite each summary that differs from its op log"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.CheckReviewSummaries(ctx, c.Bool("fix"))
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				if err := printJSON(w, rep); err != nil {
					return err
				}
			} else {
				renderSummaryCheck(w, rep)
			}
			if len(rep.Drift) > 0 && !rep.Fixed {
				return errSummaryDrift
			}
			return nil
		},
	}
}

// renderSummaryCheck prints a check's drift, one review a line, and its
// total.
func renderSummaryCheck(w io.Writer, rep *store.SummaryCheck) {
	for _, d := range rep.Drift {
		repo := d.Name
		if repo == "" {
			repo = d.Repo
		}
		fmt.Fprintf(w, "%s %s: stored %s, op log %s\n", repo, d.ReviewID, summaryLine(d.Got), summaryLine(d.Want))
	}
	switch {
	case len(rep.Drift) == 0:
		fmt.Fprintf(w, "%d reviews in %d repos: every summary matches its op log\n", rep.Reviews, rep.Repos)
	case rep.Fixed:
		fmt.Fprintf(w, "%d reviews in %d repos: rewrote %d summaries from their op logs\n", rep.Reviews, rep.Repos, len(rep.Drift))
	default:
		fmt.Fprintf(w, "%d reviews in %d repos: %d summaries differ from their op logs (re-run with --fix to rewrite them)\n",
			rep.Reviews, rep.Repos, len(rep.Drift))
	}
}

// summaryLine is one side of a drift: its op version, open threads and
// active LGTMs, or "none".
func summaryLine(s *store.SummaryState) string {
	if s == nil {
		return "none"
	}
	active := 0
	for _, l := range s.LGTMs {
		if !l.Withdrawn {
			active++
		}
	}
	return fmt.Sprintf("v%d, %d open threads, %d of %d LGTMs active", s.OpsSeq, s.OpenThreads, active, len(s.LGTMs))
}
