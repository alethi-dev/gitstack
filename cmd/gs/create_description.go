package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// descriptionFlags are the stack-description flags of the verbs that carve
// a review (gs review create, gs commit --review).
func descriptionFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "description", Usage: "stack description (Markdown), set only when the stack has none yet"},
		&cli.StringFlag{Name: "description-file", Usage: "read the stack description from a file (- for stdin)"},
	}
}

// readDescriptionFlags returns the text --description or --description-file
// gives, trimmed; "" when neither is passed. It runs before anything is
// carved, so a missing file refuses the command with nothing changed.
func readDescriptionFlags(c *cli.Command) (string, error) {
	text, file := c.String("description"), c.String("description-file")
	if c.IsSet("description") && c.IsSet("description-file") {
		return "", errors.New("--description and --description-file are mutually exclusive")
	}
	if file != "" {
		var body []byte
		var err error
		if file == "-" {
			body, err = io.ReadAll(os.Stdin)
		} else {
			body, err = os.ReadFile(file)
		}
		if err != nil {
			return "", fmt.Errorf("--description-file: %w", err)
		}
		text = string(body)
	}
	text = strings.TrimSpace(text)
	if text == "" && (c.IsSet("description") || c.IsSet("description-file")) {
		return "", errors.New("the stack description is empty")
	}
	return text, nil
}

// Outcomes of applyCreateDescription, reported in --json as "description".
const (
	descriptionSet    = "set"
	descriptionKept   = "kept"
	descriptionFailed = "failed"
)

// applyCreateDescription sets the stack description for branch after a
// carve, unless the stack already has one: a description belongs to the
// whole stack, and a later review's create must not replace what the first
// one wrote (gs stack describe does that on purpose). It runs once the
// review exists on the server, which also means the branch does, so it
// does not wait for the push a mid-stack carve defers.
//
// The review was created whatever happens here, so a failure is a warning
// with the command that retries it, never a failed create.
func applyCreateDescription(ctx context.Context, cfg *config.Config, repo, branch, text string) string {
	client := reviewclient.New(cfg)
	bm, err := reviewclient.FetchBranch(ctx, client, repo, branch)
	if err == nil && bm != nil && strings.TrimSpace(bm.Description) != "" {
		fmt.Println("kept the stack's existing description (gs stack describe replaces it)")
		return descriptionKept
	}
	if err == nil {
		err = reviewclient.SetBranchDescription(ctx, client, repo, branch, text)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the review was created, but setting the stack description failed: %s\n  next: gs stack describe -m \"...\"\n", render.Safe(err.Error()))
		return descriptionFailed
	}
	fmt.Printf("set stack description for %s\n", branch)
	return descriptionSet
}
