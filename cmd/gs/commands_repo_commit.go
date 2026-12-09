package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoedit"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func repoCommitCommand() *cli.Command {
	return &cli.Command{
		Name:      "commit",
		Usage:     "Commit the files you changed in a gs repo get folder, without a clone",
		ArgsUsage: "<ns>/<name> --from <dir> --branch <branch> -m <message>",
		Description: "Sends the files gs repo get downloaded into <dir> (plus each --add) that differ from the commit\n" +
			"it recorded, and each --delete. Other files in <dir> are listed and never sent.\n" +
			"and the server commits them on that commit. A new branch is created; an existing branch must still\n" +
			"be at that commit (else the commit is refused as branch_moved). On a branch with a stack the commit\n" +
			"extends the top review as a new patchset; --review -t opens a new review instead. The folder then\n" +
			"holds the new commit, so the next gs repo commit builds on it.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "from", Usage: "the folder gs repo get filled", Required: true},
			&cli.StringFlag{Name: "branch", Aliases: []string{"b"}, Usage: "branch to commit to (default: the branch of the folder's last commit)"},
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "commit message", Required: true},
			&cli.BoolFlag{Name: "review", Usage: "open a new review with this commit"},
			&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "title of the --review review (default: the message's first line)"},
			&cli.StringSliceFlag{Name: "add", Usage: "repo path of a new file in <dir> to commit (repeatable)"},
			&cli.StringSliceFlag{Name: "delete", Usage: "repo path of a file to delete (repeatable)"},
		},
		Action: repoCommitAction,
	}
}

func repoCommitAction(ctx context.Context, c *cli.Command) error {
	client, cfg, _, err := repoClient(ctx, c, 1, 1)
	if err != nil {
		return err
	}
	if c.String("title") != "" && !c.Bool("review") {
		return errors.New("-t/--title names a new review; add --review")
	}
	res, err := repoedit.Commit(ctx, client, reviewclient.New(cfg), repoedit.CommitOptions{
		Dir:       c.String("from"),
		Branch:    c.String("branch"),
		Message:   c.String("message"),
		NewReview: c.Bool("review"),
		Title:     c.String("title"),
		Deletes:   c.StringSlice("delete"),
		Adds:      c.StringSlice("add"),
	})
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, res); done || err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	where := res.Branch
	if res.CreatedBranch {
		where += " (new branch)"
	}
	fmt.Fprintf(r.Out(), "committed %s on %s: %d files\n", r.ID(render.SafeLine(shortSHA(res.Commit))), render.SafeLine(where), len(res.Files))
	switch rv := res.Review; {
	case res.Warning != "":
		fmt.Fprintf(os.Stderr, "warning: %s\n", render.Safe(res.Warning))
	case rv == nil:
		fmt.Fprintln(r.Out(), "not in a review; add --review -t <title> to open one")
	case rv.Created:
		// The URL alone on its line, as every verb that creates a review
		// prints it, so a tool reading the output can link the review.
		fmt.Fprintf(r.Out(), "opened %s patchset %d\n%s\n", r.ID(render.SafeLine(rv.ReviewID)), rv.Patchset, render.SafeLine(rv.URL))
	default:
		fmt.Fprintf(r.Out(), "%s patchset %d (%s): %s\n", r.ID(render.SafeLine(rv.ReviewID)), rv.Patchset, render.PatchsetKind(rv.Kind), render.SafeLine(rv.URL))
	}
	for _, p := range res.Untracked {
		fmt.Fprintf(os.Stderr, "not sent: %s (gs repo get did not download it; pass --add %s to commit it)\n", p, p)
	}
	for _, p := range res.Missing {
		fmt.Fprintf(os.Stderr, "note: %s is gone from %s but was not deleted; pass --delete %s to delete it\n", p, c.String("from"), p)
	}
	return nil
}
