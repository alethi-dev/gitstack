package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// gs stack fixes: the issues a stack fixes, after it is carved. --fixes on
// gs review create and gs commit --review names them at a carve; these
// verbs add and remove them later. Either way the references go in the
// manifest's branch-scoped fixes and reach the server with a push, which
// resolves each reference a push adds (an unknown prefix refuses the push,
// issue_prefix_unknown) and drops the link of each one a push takes out.

func stackFixesCommand() *cli.Command {
	repo := &cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"}
	return &cli.Command{
		Name:   "fixes",
		Usage:  "List the issues the current branch's stack fixes (closed when the whole stack lands); add and remove them",
		Flags:  []cli.Flag{repo},
		Action: stackFixesListAction,
		Commands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "Name issues the stack fixes, as references (I12, #12), and push; the server refuses a prefix no tracker of the repo uses",
				ArgsUsage: "<ref>...",
				Flags:     []cli.Flag{repo},
				Action:    func(ctx context.Context, c *cli.Command) error { return stackFixesEdit(ctx, c, true) },
			},
			{
				Name:      "remove",
				Usage:     "Stop naming issues the stack fixes and push; their links go, and the land will not close them",
				ArgsUsage: "<ref>...",
				Flags:     []cli.Flag{repo},
				Action:    func(ctx context.Context, c *cli.Command) error { return stackFixesEdit(ctx, c, false) },
			},
		},
	}
}

// stackFixesJSON is gs stack fixes' --json document.
type stackFixesJSON struct {
	Fixes []string  `json:"fixes"`
	Push  *pushJSON `json:"push,omitempty"`
}

// stackFixesListAction implements bare `gs stack fixes`: the server's
// links, spelled with each tracker's prefix as it is now, or the manifest's
// fixes as typed from a server too old to send them.
func stackFixesListAction(ctx context.Context, c *cli.Command) error {
	doc := startJSON(c)
	defer doc.done()
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return err
	}
	bm, err := fetchServerStack(ctx, reviewclient.New(cfg), repo, branch)
	if err != nil {
		return err
	}
	fixes := []string{}
	switch {
	case bm != nil && bm.Issues != nil:
		fixes = bm.Issues
	case bm != nil && bm.Manifest != nil:
		fixes = append(fixes, bm.Manifest.Fixes...)
	}
	if doc != nil {
		return emitJSON(doc, stackFixesJSON{Fixes: fixes})
	}
	if len(fixes) == 0 {
		fmt.Printf("%s fixes no issue\n", branch)
		if bm != nil && bm.IssueRequired {
			fmt.Println("the landing policy needs one\nnext: gs stack fixes add <ref>")
		}
		return nil
	}
	fmt.Printf("fixes %s (closes when the whole stack lands)\n", strings.Join(fixes, ", "))
	return nil
}

// stackFixesEdit implements gs stack fixes add (add) and remove: it edits
// the manifest's fixes and pushes. A push the server refuses puts the
// fixes back as they were, so the next push does not carry the refusal.
func stackFixesEdit(ctx context.Context, c *cli.Command, add bool) error {
	verb := "remove"
	if add {
		verb = "add"
	}
	doc := startJSON(c)
	defer doc.done()
	refs := c.Args().Slice()
	if len(refs) == 0 {
		return fmt.Errorf("usage: gs stack fixes %s <ref>...", verb)
	}
	for i, ref := range refs {
		refs[i] = manifest.NormalizeRef(ref)
		if !manifest.ValidRef(refs[i]) {
			return fmt.Errorf("gs stack fixes %s: wants an issue reference such as I12 or #12, got %q", verb, ref)
		}
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return err
	}
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || m == nil || len(m.Reviews) == 0 {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs stack fixes %s: %s has no stack yet", verb, branch),
			"gs review create -t \"<title>\" --fixes <ref>   (names the issue as it carves)",
		)
	}
	if !manifestPushable(ctx, wd, branch) {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs stack fixes %s: the branch has commits above the top review, which a push would refuse", verb),
			"gs review create -t \"<title>\"   (carve them, then run this again)",
		)
	}
	// The uncommitted files stay local: the push sends commits and the
	// manifest, and this edit is about the manifest.
	if err := ensureCleanForPush(ctx, wd, cfg, repo, false, true); err != nil {
		return err
	}
	before := slices.Clone(m.Fixes)
	if add {
		m.AddFixes(refs)
	} else {
		for _, ref := range refs {
			if !slices.Contains(m.Fixes, ref) {
				named := "no issue"
				if len(m.Fixes) > 0 {
					named = strings.Join(m.Fixes, ", ")
				}
				return fmt.Errorf("gs stack fixes remove: the stack does not name %s (its fixes, as typed: %s)", ref, named)
			}
		}
		m.Fixes = slices.DeleteFunc(m.Fixes, func(ref string) bool { return slices.Contains(refs, ref) })
	}
	if slices.Equal(before, m.Fixes) {
		return stackFixesDone(doc, m.Fixes, nil)
	}
	if err := manifest.Save(wd, m); err != nil {
		return err
	}
	res, err := push.Push(ctx, push.Opts{Workdir: wd})
	if err != nil {
		if back, lerr := manifest.LoadForBranch(wd, branch); lerr == nil && back != nil {
			back.Fixes = before
			if serr := manifest.Save(wd, back); serr != nil {
				fmt.Fprintf(os.Stderr, "warning: could not put the stack's fixes back: %v\n", serr)
			}
		}
		msg := fmt.Sprintf("gs stack fixes %s: the push was refused, so the stack's fixes are as they were", verb)
		var rec *repostate.Recovery
		if errors.As(err, &rec) && strings.HasPrefix(rec.Code, "issue_") {
			// The refusal's own next step takes the reference out of the
			// fixes, which this put back already.
			return repostate.CodedRecoveryErr(rec.Code, msg+": "+rec.Msg, "gs stack fixes add <ref>   (with one of the prefixes the refusal lists)")
		}
		return fmt.Errorf("%s: %w", msg, err)
	}
	if doc == nil {
		printPushResult(newRenderer(c, os.Stdout), res, false)
	}
	return stackFixesDone(doc, m.Fixes, res)
}

// stackFixesDone reports the stack's fixes after an edit.
func stackFixesDone(doc *jsonDoc, fixes []string, res *push.Result) error {
	if doc != nil {
		return emitJSON(doc, stackFixesJSON{Fixes: append([]string{}, fixes...), Push: pushResultJSON(res)})
	}
	if len(fixes) == 0 {
		fmt.Println("fixes no issue")
		return nil
	}
	fmt.Printf("fixes %s (closes when the whole stack lands)\n", strings.Join(fixes, ", "))
	return nil
}
