package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/clone"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/rewritehistory"
)

func repoRewriteHistoryCommand() *cli.Command {
	jsonFlag := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "print the server's answer as JSON"} }
	return &cli.Command{
		Name:  "rewrite-history",
		Usage: "Remove content from a repository you own, its landed history included",
		Commands: []*cli.Command{
			repoRewriteRemoveCommand(),
			{
				Name:      "prepare",
				Usage:     "Clone every branch, tag and patchset into a new folder to rewrite with git filter-repo",
				ArgsUsage: "[<ns>/<name>] [<dir>]",
				Action:    rewritePrepareAction,
			},
			{
				Name:  "check",
				Usage: "Search the rewritten clone for text that should be gone; the text never leaves this machine",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "text-file", Required: true, Usage: "file with one text per line, or the one given to git filter-repo --replace-text"},
				},
				Action: rewriteCheckAction,
			},
			{
				Name:  "submit",
				Usage: "Upload the rewritten clone; the server checks it and changes nothing until you confirm in a browser",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "commit-map", Usage: "file with an old and a new commit id on each line (default: the one git filter-repo wrote)"},
					jsonFlag(),
				},
				Action: rewriteSubmitAction,
			},
			{
				Name:      "status",
				Usage:     "Show the repository's rewrites and the steps that are left",
				ArgsUsage: "[<ns>/<name>]",
				Flags:     []cli.Flag{jsonFlag()},
				Action:    rewriteStatusAction,
			},
			{
				Name:      "retry",
				Usage:     "Run the steps that are left of an applied rewrite now",
				ArgsUsage: "[<ns>/<name>]",
				Action:    rewriteRetryAction,
			},
			{
				Name:      "cancel",
				Usage:     "Discard a rewrite that has not been applied",
				ArgsUsage: "[<ns>/<name>]",
				Action:    rewriteCancelAction,
			},
		},
	}
}

func rewritePrepareAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 2 {
		return fmt.Errorf("usage: gs repo rewrite-history prepare [<ns>/<name>] [<dir>]")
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
	// Someone who cannot rewrite the repo learns it before the clone.
	if _, err := rewritehistory.Fetch(ctx, cfg, repo); err != nil {
		return err
	}
	counts, err := rewritehistory.Prepare(ctx, cfg.Server, repo, clone.BuildCloneURL(cfg.Server, ns, name), dir, os.Stderr)
	if err != nil {
		return err
	}
	if _, _, err := config.PinClone(dir); err != nil {
		fmt.Fprintf(os.Stderr, "gs: %s\n", render.Safe(err.Error()))
	}
	fmt.Printf("cloned %s, %s and %s into %s\n", countOf(counts.Branches, "branch", "branches"), countOf(counts.Tags, "tag", "tags"),
		countOf(counts.Patchsets, "patchset", "patchsets"), dir)
	fmt.Printf("the history as it is now is saved in %s\n", filepath.Join(dir, rewritehistory.BackupFile))
	if _, err := exec.LookPath("git-filter-repo"); err != nil {
		fmt.Println("git filter-repo is not installed: https://github.com/newren/git-filter-repo")
	}
	fmt.Printf("next: cd %s\n      git filter-repo --prune-empty never --replace-text <file>\n      gs repo rewrite-history check --text-file <file>\n      gs repo rewrite-history submit\n", dir)
	return nil
}

func rewriteCheckAction(ctx context.Context, c *cli.Command) error {
	f, err := os.Open(c.String("text-file"))
	if err != nil {
		return err
	}
	defer f.Close()
	texts, err := rewritehistory.ReadTexts(f)
	if err != nil {
		return fmt.Errorf("%s: %w", c.String("text-file"), err)
	}
	hits, read, err := rewritehistory.Check(ctx, ".", texts)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		fmt.Printf("not found in any of %d files, folders and commits\n", read)
		return nil
	}
	for _, h := range hits {
		fmt.Printf("%-7s %s  %s (line %d)\n", h.Kind, shortSHA(h.ID), render.SafeLine(h.Path), h.Line)
	}
	return &clierr.Error{Code: "text_found", Msg: fmt.Sprintf("the text is still in %s", countOf(len(hits), "place", "places")),
		Hint: "run git filter-repo again for what is left, then check again"}
}

func rewriteSubmitAction(ctx context.Context, c *cli.Command) error {
	st, err := rewritehistory.Load(".")
	if err != nil {
		return err
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	if cfg.Server != st.Server {
		return &clierr.Error{Code: "no_profile_for_remote", Msg: fmt.Sprintf("this clone is of %s on %s, and gs is signed in to %s here", st.Repo, st.Server, cfg.Server),
			Hint: "gs auth use <name> --repo, with the profile that signs in to " + st.Server}
	}
	fmt.Fprintf(os.Stderr, "uploading the rewritten history of %s; the server then checks it\n", st.Repo)
	rw, err := rewritehistory.Submit(ctx, cfg, ".", c.String("commit-map"))
	if err != nil {
		return err
	}
	if c.Bool("json") {
		err = json.NewEncoder(os.Stdout).Encode(rw)
	} else {
		fmt.Print("uploaded; nothing has changed on the server\n\n")
		printRewriteReport(os.Stdout, rw.Report)
		fmt.Println()
	}
	if err != nil {
		return err
	}
	if len(rw.Report.Blocking) > 0 {
		return &clierr.Error{Code: "rewrite_blocked", Msg: "open stacks are built on commits that change", Hint: "land or abandon them, then gs repo rewrite-history prepare a new clone"}
	}
	if !c.Bool("json") {
		fmt.Printf("next: read the report and confirm it in a browser:\n%s\n", render.SafeLine(rw.URL))
	}
	return nil
}

// rewriteTarget is the repo a status, retry or cancel is about: the
// argument, else the clone prepare made, else the current clone's origin.
func rewriteTarget(ctx context.Context, c *cli.Command) (*config.Config, string, error) {
	if c.NArg() > 1 {
		return nil, "", fmt.Errorf("usage: gs repo rewrite-history %s [<ns>/<name>]", c.Name)
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, "", err
	}
	if c.NArg() == 0 {
		st, err := rewritehistory.Load(".")
		if err == nil {
			return cfg, st.Repo, nil
		}
		if !errors.Is(err, rewritehistory.ErrNotPrepared) {
			return nil, "", err
		}
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	return cfg, ns + "/" + name, err
}

func rewriteStatusAction(ctx context.Context, c *cli.Command) error {
	cfg, repo, err := rewriteTarget(ctx, c)
	if err != nil {
		return err
	}
	list, err := rewritehistory.Fetch(ctx, cfg, repo)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(os.Stdout).Encode(list)
	}
	if len(list.Rewrites) == 0 {
		fmt.Printf("%s has no history rewrites\n", repo)
		return nil
	}
	for _, rw := range list.Rewrites {
		printRewrite(os.Stdout, rw)
	}
	if rw := list.Rewrites[0]; rw.State == rewritehistory.Done {
		if _, err := os.Stat(rewritehistory.BackupFile); err == nil {
			fmt.Printf("%s still has the removed content; delete this folder once nothing is missing\n", rewritehistory.BackupFile)
		}
	}
	return nil
}

func rewriteRetryAction(ctx context.Context, c *cli.Command) error {
	cfg, repo, err := rewriteTarget(ctx, c)
	if err != nil {
		return err
	}
	rw, err := findRewrite(ctx, cfg, repo, "has no rewrite with steps left", rewritehistory.Switched, rewritehistory.Undoing)
	if err != nil {
		return err
	}
	if rw, err = rewritehistory.Retry(ctx, cfg, repo, rw.ID); err != nil {
		return err
	}
	printRewrite(os.Stdout, *rw)
	return nil
}

func rewriteCancelAction(ctx context.Context, c *cli.Command) error {
	cfg, repo, err := rewriteTarget(ctx, c)
	if err != nil {
		return err
	}
	rw, err := findRewrite(ctx, cfg, repo, "has no rewrite waiting to be confirmed", rewritehistory.Verified)
	if err != nil {
		return err
	}
	if err := rewritehistory.Cancel(ctx, cfg, repo, rw.ID); err != nil {
		return err
	}
	fmt.Printf("discarded the rewrite of %s; nothing changed on the server\n", repo)
	return nil
}

func findRewrite(ctx context.Context, cfg *config.Config, repo, none string, states ...string) (*rewritehistory.Rewrite, error) {
	list, err := rewritehistory.Fetch(ctx, cfg, repo)
	if err != nil {
		return nil, err
	}
	for i := range list.Rewrites {
		if slices.Contains(states, list.Rewrites[i].State) {
			return &list.Rewrites[i], nil
		}
	}
	return nil, &clierr.Error{Code: "rewrite_not_found", Msg: repo + " " + none, Hint: "gs repo rewrite-history status " + repo}
}

var rewriteStateWords = map[string]string{
	rewritehistory.Verified: "waiting for an owner to confirm it", rewritehistory.Switched: "applied, finishing", rewritehistory.Done: "applied",
	rewritehistory.Cancelled: "discarded", rewritehistory.Undoing: "undone, finishing", rewritehistory.Undone: "undone",
}

func printRewrite(w io.Writer, rw rewritehistory.Rewrite) {
	at, by := rw.CreatedAt, rw.CreatedBy
	if !rw.AppliedAt.IsZero() {
		at, by = rw.AppliedAt, rw.AppliedBy
	}
	if !rw.UndoneAt.IsZero() {
		at, by = rw.UndoneAt, rw.UndoneBy
	}
	state := rewriteStateWords[rw.State]
	if state == "" {
		state = render.SafeLine(rw.State)
	}
	fmt.Fprintf(w, "%s  %s, by %s\n  %d of %d commits\n", at.Local().Format("2006-01-02 15:04"), state, render.SafeLine(by), rw.Report.Rewritten, rw.Report.Commits)
	open := rw.State == rewritehistory.Switched || rw.State == rewritehistory.Undoing
	for _, step := range [][2]string{{"marker", "old history closed off"}, {"app", "pages and checks"}, {"github", "GitHub"}, {"files", "old files released"}} {
		st, ran := rw.Steps[step[0]]
		if !open || !ran && step[0] == "github" && rw.Report.GitHub == nil {
			continue
		}
		state := "waiting"
		switch {
		case st.SkippedBy != "":
			state = "skipped"
		case !st.DoneAt.IsZero():
			state = "done"
		case st.Error != "":
			state = "retrying: " + render.SafeLine(st.Error)
		}
		fmt.Fprintf(w, "  %-24s %s\n", step[1], state)
	}
	if open {
		fmt.Fprintf(w, "  the server keeps retrying; once the cause is fixed: gs repo rewrite-history retry\n")
	}
	if rw.State != rewritehistory.Cancelled {
		fmt.Fprintf(w, "  %s\n", render.SafeLine(rw.URL))
	}
}

func printRewriteReport(w io.Writer, r rewritehistory.Report) {
	row := func(label, format string, args ...any) {
		fmt.Fprintf(w, "  %-20s %s\n", label, render.SafeLine(fmt.Sprintf(format, args...)))
	}
	// list prints up to ten of items, the first beside label.
	list := func(label string, items []string, all int) {
		for i, item := range items[:min(len(items), 10)] {
			if i > 0 {
				label = ""
			}
			row(label, "%s", item)
		}
		if n := min(len(items), 10); n > 0 && all > n {
			row("", "and %d more", all-n)
		}
	}
	row("commits rewritten", "%d of %d, the first is %s", r.Rewritten, r.Commits, shortSHA(r.FirstRewritten))
	var files, refs []string
	for _, f := range r.Files {
		files = append(files, fmt.Sprintf("%s (in %s)", f.Path, countOf(f.Commits, "commit", "commits")))
	}
	list("files that change", files, r.FileCount)
	for _, ref := range r.Refs {
		line := fmt.Sprintf("%s  %s to %s", strings.TrimPrefix(strings.TrimPrefix(ref.Name, "refs/heads/"), "refs/"), shortSHA(ref.Old), shortSHA(ref.New))
		if ref.SameFiles {
			line += ", same files"
		}
		refs = append(refs, line)
	}
	list("branches and tags", refs, len(refs))
	for _, c := range []struct {
		n    int
		what string
	}{{r.Authors, "changed author"}, {r.Dates, "changed date"}, {r.Messages, "changed message"}, {r.Unsigned, "lost signature"}} {
		if c.n > 0 {
			row(c.what, "%s", countOf(c.n, "commit", "commits"))
		}
	}
	if n := len(r.Diffs); n > 0 {
		var ids []string
		for _, d := range r.Diffs {
			if !slices.Contains(ids, d.ReviewID) {
				ids = append(ids, d.ReviewID)
			}
		}
		of := strings.Join(ids[:min(len(ids), 10)], ", ")
		if more := len(ids) - 10; more > 0 {
			of += fmt.Sprintf(" and %d more", more)
		}
		row("reviewed diffs", "%s differently, of %s", countOf(n, "patchset reads", "patchsets read"), of)
	}
	if n := len(r.Lost); n > 0 {
		row("lost diffs", "%s nothing keeps", countOf(n, "patchset", "patchsets"))
	}
	if r.CommentCount > 0 {
		row("comments", "%d on files that change; they stay as they are, so read them first", r.CommentCount)
	}
	list("left behind", r.LeftBehind, len(r.LeftBehind))
	if g := r.GitHub; g != nil {
		if g.Error != "" {
			row("GitHub", "%s could not be read: %s", g.Repo, g.Error)
		} else {
			row("GitHub", "%s: %s and %s will be force-pushed", g.Repo, countOf(len(g.Branches), "branch", "branches"), countOf(len(g.Tags), "tag", "tags"))
		}
		list("  ahead there", g.Ahead, len(g.Ahead))
		list("  unknown there", g.Unknown, len(g.Unknown))
		for _, branch := range slices.Sorted(maps.Keys(g.Rules)) {
			row("  refuses "+branch, "%s", g.Rules[branch])
		}
		var pulls []string
		for _, n := range g.Pulls {
			pulls = append(pulls, fmt.Sprintf("#%d", n))
		}
		if n := len(pulls); n > 0 {
			of := strings.Join(pulls[:min(n, 20)], ", ")
			if n > 20 {
				of += fmt.Sprintf(" and %d more", n-20)
			}
			row("  pull requests", "%s %s the old commits; only GitHub Support can clear them", of, plural(n, "keeps", "keep"))
		}
		if g.PullsUnknown > 0 {
			row("", "%s at commits GitStack does not have; look at those yourself", countOf(g.PullsUnknown, "pull request is", "pull requests are"))
		}
	}
	list("in the way", r.Blocking, len(r.Blocking))
}

func countOf(n int, one, many string) string { return fmt.Sprintf("%d %s", n, plural(n, one, many)) }
