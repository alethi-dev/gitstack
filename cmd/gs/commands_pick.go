package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/pickop"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

func pickCommand() *cli.Command {
	return &cli.Command{
		Name:      "pick",
		Usage:     "Apply commits from elsewhere as new commits at HEAD, recorded as gs commit records them (top of stack extends the top review; at a lower review's tip they are inserted into it)",
		ArgsUsage: "<rev>... | --continue | --abort",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "x", Usage: "append \"(cherry picked from commit <sha>)\" to each message"},
			&cli.BoolFlag{Name: "continue", Usage: "resume a pick paused on a conflict or a refusing hook"},
			&cli.BoolFlag{Name: "abort", Usage: "discard a paused pick and put the branch back as it was"},
			noVerifyFlag(),
		},
		Action: pickAction,
	}
}

// pickJSON is the --json document of gs pick: what was picked, what was
// skipped as already present, and the review the picks joined.
type pickJSON struct {
	Picked   []gsstate.PickedCommit `json:"picked"`
	Skipped  []string               `json:"skipped,omitempty"`
	ReviewID string                 `json:"review_id,omitempty"`
	Emptied  []string               `json:"emptied,omitempty"`
}

func pickAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if c.Bool("continue") && c.Bool("abort") {
		return fmt.Errorf("--continue and --abort are mutually exclusive")
	}
	doc := startJSON(c)
	defer doc.done()
	if c.Bool("abort") {
		if err := pickop.Abort(ctx, wd, os.Stdout); err != nil {
			return err
		}
		return emitJSON(doc, map[string]bool{"aborted": true})
	}
	var res *pickop.Result
	var err error
	if c.Bool("continue") {
		res, err = pickop.Continue(ctx, wd, os.Stdout)
	} else {
		if err := ensureClean(ctx, wd); err != nil {
			return err
		}
		if err := claimManifestSlot(ctx, wd); err != nil {
			return err
		}
		res, err = pickop.Start(ctx, pickop.Opts{
			Workdir:      wd,
			Revs:         c.Args().Slice(),
			RecordOrigin: c.Bool("x"),
			NoVerify:     c.Bool("no-verify"),
			Stdout:       os.Stdout,
		})
	}
	if err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	if note := extendedReviewNote(res.Last); note != "" {
		fmt.Fprintln(r.Out(), note)
	}
	for _, id := range res.Emptied {
		fmt.Fprintf(r.Out(), "%s now changes nothing: the reviews below it hold all of its changes\nnext: gs push, then gs review abandon %s\n", id, id)
	}
	out := pickJSON{Picked: res.Picked, Skipped: res.Skipped, Emptied: res.Emptied}
	if out.Picked == nil {
		out.Picked = []gsstate.PickedCommit{}
	}
	if res.Last != nil {
		out.ReviewID = res.Last.ReviewID
	}
	return emitJSON(doc, out)
}

// refusePausedPick stops gs commit/amend --continue and --abort from
// settling a paused gs pick: they would finish or drop one step and lose
// the commits the pick has left to apply.
func refusePausedPick(wd string) error {
	if st, err := gsstate.Read(wd); err == nil && st != nil && st.Pick != nil {
		return repostate.CodedRecoveryErr("pick_in_progress", "a gs pick is paused, with commits left to apply",
			"gs pick --continue   (or 'gs pick --abort' to discard)")
	}
	return nil
}
