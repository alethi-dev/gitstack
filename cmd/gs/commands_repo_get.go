package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoedit"
)

// gs repo get and gs repo commit edit a repo with no clone: get downloads a
// few files, any tool edits them, and commit sends them back. The server
// builds the commit on the commit the files came from.

func repoGetCommand() *cli.Command {
	return &cli.Command{
		Name:      "get",
		Usage:     "Download files or folders from a repo into a folder to edit, without a clone",
		ArgsUsage: "<ns>/<name> <rev> <path>... --into <dir>",
		Description: "Writes each file at its repo path under --into (a folder brings everything in it; . is the whole repo)\n" +
			"and records the repo and the commit <rev> resolved to in <dir>/" + repoedit.MetaFile + ". Edit the files,\n" +
			"then send the changes with gs repo commit --from <dir>. Symlinks and submodules are not downloaded.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "into", Usage: "folder to write the files into (created if missing)", Required: true},
		},
		Action: repoGetAction,
	}
}

func repoGetAction(ctx context.Context, c *cli.Command) error {
	client, cfg, args, err := repoClient(ctx, c, 3, -1)
	if err != nil {
		return err
	}
	res, err := repoedit.Get(ctx, client, cfg.Server, args[0], args[1:], c.String("into"))
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, res); done || err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	for _, f := range res.Files {
		fmt.Fprintln(r.Out(), render.SafeLine(f.Path))
	}
	for _, s := range res.Skipped {
		fmt.Fprintf(os.Stderr, "skipped %s (%s)\n", render.SafeLine(s.Path), s.Reason)
	}
	fmt.Fprintf(os.Stderr, "%d files from %s at %s (%s) in %s\n", len(res.Files), res.Repo, res.Rev, render.SafeLine(shortSHA(res.Base)), res.Into)
	return nil
}
