package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/clone"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/rewritehistory"
)

// How often, and how far apart, remove asks a busy server again.
const (
	busyTries = 20
	busyWait  = 6 * time.Second
)

func repoRewriteRemoveCommand() *cli.Command {
	return &cli.Command{
		Name:      "remove",
		Usage:     "Take texts, files or folders out of every commit and patchset, and upload the result; nothing changes on the server until you confirm in a browser",
		ArgsUsage: "[<ns>/<name>] [<dir>]",
		// A path may have a comma in it.
		DisableSliceFlagSeparator: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "text-file", Usage: "file with one text to remove per line; text==>other puts other there instead of ***REMOVED***, and regex: starts a pattern"},
			&cli.StringSliceFlag{Name: "path", Usage: "file or folder to remove, from the repo's root (repeatable)"},
			&cli.BoolFlag{Name: "dry-run", Usage: "show what would be removed, and upload nothing"},
			&cli.BoolFlag{Name: "allow-missing", Usage: "go on when a text or path is nowhere in the history"},
		},
		Action: rewriteRemoveAction,
	}
}

func rewriteRemoveAction(ctx context.Context, c *cli.Command) (err error) {
	what, err := readRemoval(c.String("text-file"), c.StringSlice("path"))
	if err != nil {
		return err
	}
	if c.NArg() > 2 {
		return fmt.Errorf("usage: gs repo rewrite-history remove [<ns>/<name>] [<dir>] --text-file <file> --path <path>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	dir := c.Args().Get(1)
	if dir == "" {
		dir = name + "-rewrite.git"
	}
	// Whoever cannot rewrite the repo, or has to settle another rewrite
	// first, learns it before the clone.
	list, err := rewritehistory.Fetch(ctx, cfg, repo)
	if err != nil {
		return err
	}
	if !c.Bool("dry-run") {
		if err := list.Waiting(repo); err != nil {
			return err
		}
	}

	// The clone has what is to be removed, so it stays only once it is of
	// use: an interrupt, too, ends here and not in the middle.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "copying the history of %s into %s\n", repo, dir)
	if _, err := rewritehistory.Prepare(ctx, cfg.Server, repo, clone.BuildCloneURL(cfg.Server, ns, name), dir, os.Stderr); err != nil {
		out := stopped(ctx, again(err, repo))
		if left, ok := errors.AsType[*rewritehistory.FolderLeftError](err); ok && !errors.Is(out, left) {
			out = errors.Join(out, left)
		}
		return out
	}
	keep := false
	defer func() {
		if !keep {
			err = errors.Join(stopped(ctx, err), rewritehistory.RemoveFolder(dir))
		}
	}()
	fmt.Fprintln(os.Stderr, "taking it out of the copy")
	res, err := rewritehistory.Remove(ctx, dir, what)
	if res != nil {
		printFound(os.Stdout, res)
	}
	if err != nil {
		return err
	}
	if missing := nowhere(res.Found); len(missing) > 0 && (!c.Bool("allow-missing") || len(missing) == len(res.Found)) {
		hint := "an older version may word it differently, and spaces count; fix it"
		if len(missing) < len(res.Found) {
			hint += ", or pass --allow-missing to leave it"
		}
		return &clierr.Error{Code: "nothing_found", Msg: "nowhere in the history: " + strings.Join(missing, ", ") + "; nothing was uploaded", Hint: hint}
	}
	if len(what.Texts) > 0 {
		hits, _, err := rewritehistory.Check(ctx, dir, what.Texts)
		if err != nil {
			return err
		}
		if len(hits) > 0 {
			return &clierr.Error{Code: "text_found", Msg: fmt.Sprintf("the text of line %d is still in %s; nothing was uploaded", hits[0].Line, countOf(len(hits), "place", "places")),
				Hint: "what goes in its place may join with the words around it into the same text; give that line another replacement"}
		}
	}
	if c.Bool("dry-run") {
		fmt.Printf("\n%d of %s would change; nothing was uploaded\n", res.Rewritten, countOf(res.Commits, "commit", "commits"))
		return nil
	}
	fmt.Fprintf(os.Stderr, "\nuploading the new history of %s; the server then checks it\n", repo)
	rw, err := rewritehistory.Submit(ctx, cfg, dir, "")
	// The server checks one upload at a time, and says so before it takes
	// this one.
	for range busyTries {
		if clierr.Code(err) != "rewrite_busy" || ctx.Err() != nil {
			break
		}
		fmt.Fprintln(os.Stderr, "the server is checking another rewrite; waiting")
		select {
		case <-ctx.Done():
		case <-time.After(busyWait):
			rw, err = rewritehistory.Submit(ctx, cfg, dir, "")
		}
	}
	if err != nil {
		if lost := unanswered(err, repo, dir); lost != nil {
			keep = true
			return lost
		}
		return again(err, repo)
	}
	fmt.Print("uploaded; nothing has changed on the server\n\n")
	printRewriteReport(os.Stdout, rw.Report)
	fmt.Println()
	if len(rw.Report.Blocking) > 0 {
		return &clierr.Error{Code: "rewrite_blocked", Msg: "open stacks are built on commits that change", Hint: "land or abandon them, then run this command again"}
	}
	keep = true
	fmt.Printf("%s/%s has the history as it was. Keep it until nothing is missing, then delete the folder: it still has what you removed.\n\n", dir, rewritehistory.BackupFile)
	fmt.Printf("next: read the report and confirm it in a browser:\n%s\n", render.SafeLine(rw.URL))
	return nil
}

func readRemoval(file string, paths []string) (what rewritehistory.Removal, err error) {
	if file == "" && len(paths) == 0 {
		return what, &clierr.Error{Code: "nothing_named", Msg: "say what to remove", Hint: "--text-file <file> with one text per line, --path <path> for a file or folder, or both"}
	}
	if what.Paths, err = rewritehistory.CleanPaths(paths); err != nil || file == "" {
		return what, err
	}
	f, err := os.Open(file)
	if err != nil {
		return what, err
	}
	defer f.Close()
	if what.Texts, err = rewritehistory.ReadTexts(f); err != nil {
		return what, fmt.Errorf("%s: %w", file, err)
	}
	return what, nil
}

// stopped is err, or plain words for it when an interrupt was the cause.
func stopped(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return &clierr.Error{Code: "interrupted", Msg: "stopped; nothing has changed on the server"}
	}
	return err
}

// unanswered is err for an upload that ended with no answer, nil for one
// the server refused. The server may have all of it and go on, so the
// folder stays: it has the history as it was.
func unanswered(err error, repo, dir string) error {
	switch {
	case clierr.Code(err) == "rewrite_answer_lost":
		return &clierr.Error{Code: "rewrite_answer_lost", Msg: "the connection ended before the server answered, and it may still be checking the upload",
			Hint: "gs repo rewrite-history status " + repo + " in a few minutes; if it lists nothing: cd " + dir + " && gs repo rewrite-history submit"}
	case errors.Is(err, context.Canceled):
		return &clierr.Error{Code: "rewrite_interrupted", Msg: "stopped during the upload. The server may have it all and still be checking it, but changes nothing until an owner confirms it",
			Hint: "gs repo rewrite-history status " + repo + " in a few minutes; to drop what it lists: gs repo rewrite-history cancel " + repo + ". " + dir + " has the history as it was; delete it to start over"}
	}
	return nil
}

// again gives a refusal that means starting over this command's way to.
func again(err error, repo string) error {
	e, ok := errors.AsType[*clierr.Error](err)
	if !ok || e.Code != "refs_moved" {
		return err
	}
	return &clierr.Error{Code: e.Code, Msg: e.Msg, Hint: "run this command again; if the repo keeps changing, gs repo archive " + repo + " first, since an archived repo can still be rewritten"}
}

func foundLabel(f rewritehistory.Found) string {
	if f.Path != "" {
		return f.Path
	}
	return fmt.Sprintf("line %d", f.Line)
}

func nowhere(found []rewritehistory.Found) (out []string) {
	for _, f := range found {
		if f.Nowhere() {
			out = append(out, render.SafeLine(foundLabel(f)))
		}
	}
	return out
}

// printFound says where each text and path was. A text goes by its line,
// since the terminal may be shared or recorded.
func printFound(w io.Writer, res *rewritehistory.Result) {
	some := func(items []string, most int) string {
		out := strings.Join(items[:min(len(items), most)], ", ")
		if n := len(items) - most; n > 0 {
			out += fmt.Sprintf(" and %d more", n)
		}
		return out
	}
	for _, f := range res.Found {
		if f.Nowhere() {
			fmt.Fprintf(w, "%s: not found\n", render.SafeLine(foundLabel(f)))
			continue
		}
		where := fmt.Sprintf("in %s", countOf(f.Commits, "commit", "commits"))
		if f.Commits > 0 {
			where += ", the first is " + shortSHA(f.First)
		}
		if f.Tags > 0 {
			where += fmt.Sprintf(", and in the message of %s", countOf(f.Tags, "tag", "tags"))
		}
		fmt.Fprintf(w, "%s: %s\n", render.SafeLine(foundLabel(f)), where)
		if len(f.Files) > 0 {
			fmt.Fprintf(w, "  files    %s\n", render.SafeLine(some(f.Files, 5)))
		}
		if len(f.Reviews) > 0 {
			fmt.Fprintf(w, "  reviews  %s\n", render.SafeLine(some(f.Reviews, 10)))
		}
	}
	if len(res.Names) > 0 {
		fmt.Fprintf(w, "warning: the name of %s has a text, and a rewrite does not rename branches or tags\n", render.SafeLine(some(res.Names, 5)))
	}
}
