package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The ways out of a history rewrite, for an operator.

func rewriteCommand() *cli.Command {
	yes := &cli.StringFlag{Name: "yes", Usage: "confirm without a prompt: the repo's name"}
	return &cli.Command{
		Name:  "rewrite",
		Usage: "A repo's history rewrites: how each stands, and the ways out of one that went wrong",
		Commands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List a repo's history rewrites, newest first",
				ArgsUsage: "<ns/name>",
				Action:    rewriteListAction,
			},
			{
				Name:      "undo",
				Usage:     "Put a repo back on the history it had before its last rewrite. Refused once anything was pushed or landed after it, or once the old files are deleted",
				ArgsUsage: "<ns/name> <id>",
				Flags:     []cli.Flag{yes},
				Action:    rewriteUndoAction,
			},
			{
				Name:      "skip",
				Usage:     "Give up a step that keeps failing, so the ones after it go on",
				ArgsUsage: "<ns/name> <id> <step>",
				Action:    rewriteSkipAction,
			},
			{
				Name:      "recover",
				Usage:     "Apply a rewrite again after the database was restored to before it; the repo is offline until then",
				ArgsUsage: "<ns/name>",
				Action:    rewriteRecoverAction,
			},
		},
	}
}

func rewriteArgs(c *cli.Command, n int) ([]string, error) {
	args := c.Args().Slice()
	if len(args) != n {
		return nil, fmt.Errorf("usage: gsadmin rewrite %s %s", c.Name, c.ArgsUsage)
	}
	return args, nil
}

func rewriteListAction(ctx context.Context, c *cli.Command) error {
	args, err := rewriteArgs(c, 1)
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	all, err := cl.Rewrites(ctx, args[0])
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, all)
	}
	if len(all) == 0 {
		fmt.Fprintln(w, "no history rewrites")
		return nil
	}
	for i, rw := range all {
		if i > 0 {
			fmt.Fprintln(w)
		}
		renderRewrite(w, rw)
	}
	return nil
}

func rewriteAction(ctx context.Context, c *cli.Command, repo, id, step string) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	rw, err := cl.RewriteAction(ctx, c.Name, repo, id, step)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, rw)
	}
	renderRewrite(w, *rw)
	if rw.State == gitserver.RewriteSwitched || rw.State == gitserver.RewriteUndoing {
		return errors.New("steps are left; the server tries them again every minute")
	}
	return nil
}

func rewriteUndoAction(ctx context.Context, c *cli.Command) error {
	args, err := rewriteArgs(c, 2)
	if err != nil {
		return err
	}
	if err := confirmDestructive(c, args[0], "bring back the history a rewrite removed from"); err != nil {
		return err
	}
	return rewriteAction(ctx, c, args[0], args[1], "")
}

func rewriteSkipAction(ctx context.Context, c *cli.Command) error {
	args, err := rewriteArgs(c, 3)
	if err != nil {
		return err
	}
	return rewriteAction(ctx, c, args[0], args[1], args[2])
}

func rewriteRecoverAction(ctx context.Context, c *cli.Command) error {
	args, err := rewriteArgs(c, 1)
	if err != nil {
		return err
	}
	return rewriteAction(ctx, c, args[0], "", "")
}

func renderRewrite(out io.Writer, rw gitserver.Rewrite) {
	fmt.Fprintf(out, "%s  %s\n", rw.ID, rw.State)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	defer w.Flush()
	line := func(what string, at time.Time, by, note string) {
		if at.IsZero() {
			return
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\n", what, at.UTC().Format("2006-01-02 15:04"), strings.TrimSpace("by "+by+" "+note))
	}
	line("prepared", rw.CreatedAt, rw.CreatedBy, "")
	line("applied", rw.AppliedAt, rw.AppliedBy, rw.Reason)
	line("undone", rw.UndoneAt, rw.UndoneBy, "")
	fmt.Fprintf(w, "  commits\t%d of %d replaced\t\n", rw.Report.Rewritten, rw.Report.Commits)
	if rw.AppliedAt.IsZero() {
		return
	}
	for _, name := range gitserver.RewriteStepOrder {
		st := rw.Steps[name]
		how := "waiting"
		switch {
		case st.SkippedBy != "":
			how = "skipped by " + st.SkippedBy
		case st.Finished():
			how = "done " + st.DoneAt.UTC().Format("2006-01-02 15:04")
		case st.Error != "":
			how = fmt.Sprintf("failed %d times: %s", st.Tries, st.Error)
		}
		fmt.Fprintf(w, "  step %s\t%s\t\n", name, how)
	}
}
