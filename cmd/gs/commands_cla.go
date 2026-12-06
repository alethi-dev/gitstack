package main

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reporead"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// claCommand reads and agrees to a repo's contributor license agreement:
// the file its policy.star names (signed("CLA.md")). A contributor's lane
// lands only once they agree to it as the base branch has it.
func claCommand() *cli.Command {
	return &cli.Command{
		Name:      "cla",
		Usage:     "Show the repo's contributor license agreement and whether you agreed to it",
		ArgsUsage: "[<ns>/<name>]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "base", Usage: "the branch your stack lands into (default: the current branch's base, else the repo's)"},
			&cli.StringFlag{Name: "review", Usage: "the review whose land the CLA is for, when the repo's policy.star decides it (default: the current stack's top review)"},
		},
		Action: claShowAction,
		Commands: []*cli.Command{{
			Name:      "agree",
			Usage:     "Print the CLA, then agree to it as the base branch has it",
			ArgsUsage: "[<ns>/<name>]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "base", Usage: "the branch your stack lands into (default: the current branch's base, else the repo's)"},
				&cli.StringFlag{Name: "review", Usage: "the review whose land the CLA is for, when the repo's policy.star decides it (default: the current stack's top review)"},
				&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "agree without the prompt (only when you mean to)"},
			},
			Action: claAgreeAction,
		}},
	}
}

// claState is GET /api/v1/repos/{ns}/{name}/cla.
type claState struct {
	Path   string `json:"cla"`
	Base   string `json:"base"`
	Blob   string `json:"blob"`
	URL    string `json:"url"`
	Agreed bool   `json:"agreed"`
	// Review is the review the CLA was read for, which the agreement
	// names too; "" for none.
	Review string `json:"-"`
}

func readCLA(ctx context.Context, c *cli.Command) (*reviewclient.Client, string, string, claState, error) {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, "", "", claState{}, err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, c.Args().First())
	if err != nil {
		return nil, "", "", claState{}, err
	}
	base, review := c.String("base"), c.String("review")
	if c.Args().First() == "" && (base == "" || review == "") {
		wd, _ := os.Getwd()
		if branch, berr := manifest.CurrentBranch(ctx, wd); berr == nil {
			if m, _ := manifest.LoadForBranch(wd, branch); m != nil {
				if base == "" {
					base = m.Base
				}
				if review == "" && len(m.Reviews) > 0 {
					review = m.Reviews[len(m.Reviews)-1].ReviewID
				}
			}
		}
	}
	q := url.Values{}
	if base != "" {
		q.Set("base", base)
	}
	if review != "" {
		q.Set("review", review)
	}
	var st claState
	rc := reviewclient.New(cfg)
	path := "/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/cla"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	err = rc.Do(ctx, "GET", path, nil, &st)
	st.Review = review
	return rc, ns, name, st, err
}

func claShowAction(ctx context.Context, c *cli.Command) error {
	rc, ns, name, st, err := readCLA(ctx, c)
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	if st.Path == "" || st.Blob == "" {
		fmt.Printf("%s asks for no CLA\n", repo)
		return nil
	}
	fmt.Printf("%s on %s: %s%s\n", render.SafeLine(st.Path), render.SafeLine(st.Base), strings.TrimRight(rc.Cfg.Server, "/"), render.SafeLine(st.URL))
	if st.Agreed {
		fmt.Println("you agreed to it")
	} else {
		fmt.Printf("you have not agreed to it; read it, then run: gs cla agree %s\n", repo)
	}
	return nil
}

func claAgreeAction(ctx context.Context, c *cli.Command) error {
	rc, ns, name, st, err := readCLA(ctx, c)
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	if st.Path == "" || st.Blob == "" {
		return fmt.Errorf("%s asks for no CLA", repo)
	}
	if st.Agreed {
		fmt.Printf("you already agreed to %s's %s\n", repo, render.SafeLine(st.Path))
		return nil
	}
	// What the server records is the blob read here: an edit since
	// refuses the agreement (cla_changed) rather than agree to text unseen.
	body, err := reporead.New(rc.Cfg, ns, name).Cat(ctx, st.Base, st.Path)
	if err != nil {
		return err
	}
	// The text is printed for the user to agree to "as printed above", so
	// terminal control sequences (which could hide or rewrite part of it)
	// are shown escaped.
	fmt.Printf("%s on %s (%s%s):\n\n%s\n", render.SafeLine(st.Path), render.SafeLine(st.Base), strings.TrimRight(rc.Cfg.Server, "/"), render.SafeLine(st.URL), render.Safe(strings.TrimRight(string(body), "\n")))
	if !c.Bool("yes") {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return fmt.Errorf("refusing to agree to %s without confirmation; re-run with --yes once you have read it", st.Path)
		}
		fmt.Fprintf(os.Stderr, "\nAgree to %s as printed above? [y/N]: ", render.SafeLine(st.Path))
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return fmt.Errorf("aborted")
		}
	}
	var out claState
	if err := rc.Do(ctx, "POST", "/repos/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/cla/agree",
		map[string]string{"base": st.Base, "blob": st.Blob, "review": st.Review}, &out); err != nil {
		return err
	}
	fmt.Printf("agreed to %s's %s\n", repo, render.SafeLine(st.Path))
	return nil
}
