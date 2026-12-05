package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/checkout"
	"github.com/alethi-dev/gitstack/internal/gs/pendingfixes"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// gs issue start: begin work on an issue. It makes a branch named from the
// issue at the tip of the default branch, as gs worktree add starts one,
// and records the issue so the branch's first review carries --fixes for
// it (internal/gs/pendingfixes).

func issueStartCommand() *cli.Command {
	return &cli.Command{
		Name:      "start",
		Usage:     "Start a branch for an issue; its first review fixes the issue",
		ArgsUsage: "<ref>",
		Description: "Makes a branch named from the issue (I3 \"Refund webhook sends the wrong amount\" starts\n" +
			"i3-refund-webhook-sends-the-wrong-amount) at the tip of the default branch and switches to it. The\n" +
			"branch's first gs review create (or gs commit --review) carries --fixes I3, so the issue\n" +
			"closes when the stack lands. On a branch that exists already it switches to it.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "branch", Aliases: []string{"b"}, Usage: "name the branch yourself"},
		},
		Action: issueStartAction,
	}
}

func issueStartAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--git-dir").Run() != nil {
		return errors.New("gs issue start works in a clone of the repo; run it from one")
	}
	if err := repostate.BisectRefusal(wd); err != nil {
		return err
	}
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	var d issueDetail
	if err := rc.Do(ctx, "GET", base+path, nil, &d); err != nil {
		return err
	}
	iss := d.Issue
	if iss.State == "closed" {
		fmt.Fprintf(os.Stderr, "note: %s is closed\n", render.SafeLine(iss.Ref))
	}
	branch := c.String("branch")
	if branch == "" {
		branch = issueBranchName(iss.Ref, iss.Title)
	}
	if !manifest.ValidBranchName(branch) {
		return fmt.Errorf("gs issue start: %q is not a branch name; pass --branch", branch)
	}
	if err := requireServer(ctx); err != nil {
		return err
	}
	exists := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
	if exists {
		if err := checkout.Switch(ctx, wd, branch, checkout.SwitchOpts{}); err != nil {
			return err
		}
	} else {
		trunkBranch := trunk.DefaultBranch(ctx, wd, "origin")
		if err := trunk.Fetch(ctx, wd, "origin", trunkBranch); err != nil {
			return fmt.Errorf("gs issue start: fetch %s: %w", trunkBranch, err)
		}
		if err := checkout.Switch(ctx, wd, branch, checkout.SwitchOpts{Create: true, StartPoint: "origin/" + trunkBranch}); err != nil {
			return err
		}
	}
	if err := syncBranchState(ctx, wd); err != nil {
		return err
	}
	m, _ := manifest.LoadForBranch(wd, branch)
	carved := m != nil && len(m.Reviews) > 0
	if !carved {
		if err := pendingfixes.Add(wd, branch, iss.Ref); err != nil {
			return err
		}
	}
	out := map[string]any{"branch": branch, "ref": iss.Ref, "created": !exists, "pending_fixes": !carved}
	if ok, err := printReadJSON(c, out); ok || err != nil {
		return err
	}
	verb := "started"
	if exists {
		verb = "switched to"
	}
	fmt.Printf("%s %s for %s %s\n", verb, branch, render.SafeLine(iss.Ref), render.SafeLine(iss.Title))
	if carved {
		fmt.Printf("next: gs stack fixes add %s   (the stack has reviews already)\n", render.SafeLine(shellQuoteRef(iss.Ref)))
		return nil
	}
	fmt.Printf("next: commit the fix, then gs review create -t \"...\"   (it carries --fixes %s)\n", render.SafeLine(iss.Ref))
	return nil
}

// issueBranchMaxLen caps a branch name made from an issue's title.
const issueBranchMaxLen = 48

// issueBranchName is a branch for issue ref titled title: the reference in
// lower case ("i3", "eng-12", "12" for GitHub's #12) and the title's words,
// as far as they fit: "i3-refund-webhook-sends-the-original".
func issueBranchName(ref, title string) string {
	slug := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)))
		})
	}
	name := strings.Join(slug(ref), "-")
	for _, w := range slug(title) {
		if len(name)+1+len(w) > issueBranchMaxLen {
			break
		}
		name += "-" + w
	}
	return name
}

// withStartedIssues is fixes plus the issues gs issue start recorded for
// branch, saying so when it adds any: a branch's first review fixes the
// issue it was started for.
func withStartedIssues(wd, branch string, fixes []string) []string {
	out, added := pendingfixes.With(wd, branch, fixes)
	if added {
		fmt.Fprintf(os.Stderr, "fixes %s (gs issue start)\n", strings.Join(out[len(fixes):], ", "))
	}
	return out
}

// forgetStartedIssues drops branch's recorded issues once a review carried
// them.
func forgetStartedIssues(wd, branch string) {
	if err := pendingfixes.Clear(wd, branch); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not clear the issues recorded for %s: %s\n", branch, render.Safe(err.Error()))
	}
}
