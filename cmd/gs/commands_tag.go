package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/tagop"
)

func tagCommand() *cli.Command {
	return &cli.Command{
		Name:  "tag",
		Usage: "List tags, or make a tag on a landed commit and push it",
		ArgsUsage: "[<name> [<rev>]] | -l [<pattern>...] | -d <name>\n\n" +
			"   gs tag                        list tags\n" +
			"   gs tag -l 'v1.*'              list matching tags\n" +
			"   gs tag <name> [<rev>]         tag <rev> (default HEAD) and push the tag\n" +
			"   gs tag <name> [<rev>] -m msg  annotated tag\n" +
			"   gs tag <name> [<rev>] -s      signed tag, with your git signing setup\n" +
			"   gs tag -d <name>              delete the tag on the server (repo owners), then here\n\n" +
			"   A tag names a landed commit (on the default branch, or a branch with no\n" +
			"   stack) and never moves. To fix a wrong tag, a repo owner deletes it and\n" +
			"   tags again.",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "list", Aliases: []string{"l"}, Usage: "list tags (matching the patterns given)"},
			&cli.BoolFlag{Name: "delete", Aliases: []string{"d"}, Usage: "delete the tag on the server, then here"},
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "make an annotated tag with this message"},
			&cli.BoolFlag{Name: "annotate", Aliases: []string{"a"}, Usage: "make an annotated tag (git opens an editor without -m)"},
			&cli.BoolFlag{Name: "sign", Aliases: []string{"s"}, Usage: "make a signed tag with your git signing setup"},
		},
		Action: tagAction,
	}
}

func tagAction(ctx context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	making := c.String("message") != "" || c.Bool("annotate") || c.Bool("sign")
	switch {
	case c.Bool("list") || (len(args) == 0 && !c.Bool("delete") && !making):
		if c.Bool("delete") || making {
			return errors.New("gs tag -l only lists; it takes no -d, -m, -a or -s")
		}
		return runGitPassthrough(ctx, "tag", append([]string{"-l"}, args...))
	case c.Bool("delete"):
		if len(args) != 1 || making {
			return errors.New("usage: gs tag -d <name>")
		}
		return tagDelete(ctx, c, args[0])
	case len(args) == 0 || len(args) > 2:
		return errors.New("usage: gs tag <name> [<rev>] [-m <message>] [-a] [-s]")
	}
	rev := ""
	if len(args) == 2 {
		rev = args[1]
	}
	return tagCreate(ctx, c, args[0], rev)
}

func tagCreate(ctx context.Context, c *cli.Command, name, rev string) error {
	doc := startJSON(c)
	defer doc.done()
	wd, _ := os.Getwd()
	t, err := tagop.Create(ctx, tagop.CreateOpts{
		Workdir:  wd,
		Name:     name,
		Rev:      rev,
		Message:  c.String("message"),
		Annotate: c.Bool("annotate"),
		Sign:     c.Bool("sign"),
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		// --json keeps stdout for the document, so git's editor gets no
		// terminal to draw on.
		Interactive: term.IsTerminal(int(os.Stdin.Fd())) && !c.Bool("json"),
	})
	if err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	kind := "tag"
	if t.Annotated {
		kind = "annotated tag"
	}
	switch {
	case t.UpToDate:
		fmt.Fprintf(r.Out(), "%s %s is already on the server, at %s\n", kind, t.Name, shortSHA(t.Commit))
	case t.Existing:
		fmt.Fprintf(r.Out(), "pushed %s %s (made earlier in this clone), at %s\n", kind, t.Name, shortSHA(t.Commit))
	default:
		fmt.Fprintf(r.Out(), "pushed %s %s at %s\n", kind, t.Name, shortSHA(t.Commit))
	}
	return emitJSON(doc, t)
}

func tagDelete(ctx context.Context, c *cli.Command, name string) error {
	doc := startJSON(c)
	defer doc.done()
	wd, _ := os.Getwd()
	t, err := tagop.Delete(ctx, wd, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(newRenderer(c, os.Stdout).Out(), "deleted tag %s (was %s)\n", t.Name, shortSHA(t.Object))
	return emitJSON(doc, struct {
		Name    string `json:"name"`
		Object  string `json:"object"`
		Deleted bool   `json:"deleted"`
	}{t.Name, t.Object, true})
}
