package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// vouchCommand reads and edits a repo's trust list (VOUCHED.td, Vouch's
// format): who may send lane stacks and file issues on a repo whose
// .gitstack/policy.toml has a [vouch] table, and who is denounced. The
// write verbs open a review editing the list, authored by the caller;
// with automerge on (the default) it lands once the repo's approval rules
// are met. docs/design/2026-11-24-vouch.md.
func vouchCommand() *cli.Command {
	repoFlag := &cli.StringFlag{Name: "repo", Usage: "the repository, <ns>/<name> (default: infer from origin)"}
	noAutomerge := &cli.BoolFlag{Name: "no-automerge", Usage: "leave the review for a person to land"}
	userArg := "<user>"
	userHelp := "<user> is a GitStack handle (alice, @alice), written as that account's entry, or platform:name written as given."
	return &cli.Command{
		Name:  "vouch",
		Usage: "Read and edit the repo's trust list (who may send lane stacks and file issues)",
		Description: "A repo whose .gitstack/policy.toml has a [vouch] table takes lane stacks and issues from accounts without write\n" +
			"only when its VOUCHED.td vouches for them, and refuses denounced accounts outright.\n" + userHelp,
		Commands: []*cli.Command{
			{
				Name:        "check",
				Usage:       "Show where someone stands: exit 0 vouched, 1 denounced, 2 unknown",
				ArgsUsage:   userArg,
				Description: userHelp,
				Flags:       []cli.Flag{repoFlag},
				Action:      vouchCheckAction,
			},
			{
				Name:   "list",
				Usage:  "List the trust list's entries",
				Flags:  []cli.Flag{repoFlag},
				Action: vouchListAction,
			},
			{
				Name:        "add",
				Usage:       "Vouch for someone: opens a review adding them to the list",
				ArgsUsage:   userArg,
				Description: userHelp,
				Flags:       []cli.Flag{repoFlag, &cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "details, public in the file"}, noAutomerge},
				Action:      vouchWriteAction("vouch"),
			},
			{
				Name:        "denounce",
				Usage:       "Denounce someone: opens a review denouncing them in the list",
				ArgsUsage:   userArg,
				Description: userHelp,
				Flags:       []cli.Flag{repoFlag, &cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "the reason, public in the file"}, noAutomerge},
				Action:      vouchWriteAction("denounce"),
			},
			{
				Name:        "remove",
				Usage:       "Remove someone's entries: opens a review taking them out of the list",
				ArgsUsage:   userArg,
				Description: userHelp,
				Flags:       []cli.Flag{repoFlag, noAutomerge},
				Action:      vouchWriteAction("remove"),
			},
		},
	}
}

// vouchState is GET /api/v1/repos/{ns}/{name}/vouch.
type vouchState struct {
	Enabled    bool     `json:"enabled"`
	Require    []string `json:"require"`
	File       string   `json:"file"`
	Exists     bool     `json:"exists"`
	RequestURL string   `json:"request_url,omitempty"`
	Platform   string   `json:"platform"`
	Invalid    string   `json:"invalid,omitempty"`
	Entries    []struct {
		Entry   string `json:"entry"`
		Status  string `json:"status"`
		Details string `json:"details,omitempty"`
		Handle  string `json:"handle,omitempty"`
	} `json:"entries"`
	Imports []struct {
		Repo      string `json:"repo"`
		Denounces int    `json:"denounces"`
		Skipped   string `json:"skipped,omitempty"`
	} `json:"imports,omitempty"`
	Reviews []struct {
		Review string `json:"review"`
		URL    string `json:"url"`
		Title  string `json:"title"`
		Author string `json:"author,omitempty"`
	} `json:"reviews"`
	User *struct {
		User    string `json:"user"`
		Handle  string `json:"handle,omitempty"`
		Entry   string `json:"entry"`
		Status  string `json:"status"`
		Source  string `json:"source,omitempty"`
		Writer  bool   `json:"writer,omitempty"`
		Enabled bool   `json:"enabled"`
	} `json:"user,omitempty"`
}

// vouchClient is the API client and the repo a vouch verb acts on.
func vouchClient(ctx context.Context, c *cli.Command) (*reviewclient.Client, string, error) {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, "", err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, c.String("repo"))
	if err != nil {
		return nil, "", err
	}
	return reviewclient.New(cfg), "/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/vouch", nil
}

func vouchUserArg(c *cli.Command) (string, error) {
	if c.Args().Len() != 1 || strings.TrimSpace(c.Args().First()) == "" {
		return "", fmt.Errorf("name one user: a GitStack handle or platform:name")
	}
	return strings.TrimSpace(c.Args().First()), nil
}

// vouchCheckAction prints where someone stands and exits as Vouch's own
// check does: 0 vouched, 1 denounced, 2 unknown.
func vouchCheckAction(ctx context.Context, c *cli.Command) error {
	user, err := vouchUserArg(c)
	if err != nil {
		return err
	}
	rc, path, err := vouchClient(ctx, c)
	if err != nil {
		return err
	}
	return vouchCheck(ctx, rc, path, user, renderOptions(c).JSON)
}

// vouchCheck is gs vouch check against the API at path.
func vouchCheck(ctx context.Context, rc *reviewclient.Client, path, user string, asJSON bool) error {
	var st vouchState
	if err := rc.Do(ctx, "GET", path+"?user="+url.QueryEscape(user), nil, &st); err != nil {
		return vouchErr(err)
	}
	if st.User == nil {
		return fmt.Errorf("the server did not answer for %s", user)
	}
	u := *st.User
	if asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(u); err != nil {
			return err
		}
	} else {
		line := render.SafeLine(u.User) + " is " + render.SafeLine(u.Status)
		if u.Source != "" {
			line += " (denounced in " + render.SafeLine(u.Source) + ")"
		}
		if u.Writer {
			line += "; they have write, so the gate never asks them"
		}
		if !st.Enabled {
			line += "; the repo's policy has no [vouch] table, so nothing is gated"
		}
		fmt.Println(line)
	}
	switch u.Status {
	case "vouched":
		return nil
	case "denounced":
		return exitStatus(1)
	}
	return exitStatus(2)
}

func vouchListAction(ctx context.Context, c *cli.Command) error {
	rc, path, err := vouchClient(ctx, c)
	if err != nil {
		return err
	}
	var st vouchState
	if err := rc.Do(ctx, "GET", path, nil, &st); err != nil {
		return vouchErr(err)
	}
	if renderOptions(c).JSON {
		return json.NewEncoder(os.Stdout).Encode(st)
	}
	switch {
	case !st.Enabled:
		fmt.Printf("vouch is off: the policy has no [vouch] table (%s)\n", render.SafeLine(st.File))
	case len(st.Require) == 0:
		fmt.Printf("%s: denounced accounts are refused\n", render.SafeLine(st.File))
	default:
		fmt.Printf("%s: a vouch is needed for %s\n", render.SafeLine(st.File), render.SafeLine(strings.Join(st.Require, " and ")))
	}
	if st.Invalid != "" {
		fmt.Println("warning: " + render.SafeLine(st.Invalid))
	}
	if st.RequestURL != "" {
		fmt.Println("ask at " + render.SafeLine(st.RequestURL))
	}
	for _, e := range st.Entries {
		line := fmt.Sprintf("  %-9s %s", render.SafeLine(e.Status), render.SafeLine(e.Entry))
		if e.Handle != "" {
			line += "  @" + render.SafeLine(e.Handle)
		}
		if e.Details != "" {
			line += "  " + render.SafeLine(e.Details)
		}
		fmt.Println(line)
	}
	for _, imp := range st.Imports {
		if imp.Skipped != "" {
			fmt.Printf("denounces from %s skipped: %s\n", render.SafeLine(imp.Repo), render.SafeLine(imp.Skipped))
		} else {
			fmt.Printf("denounces from %s: %d\n", render.SafeLine(imp.Repo), imp.Denounces)
		}
	}
	for _, rv := range st.Reviews {
		fmt.Printf("open: %s %s (@%s) %s\n", render.SafeLine(rv.Review), render.SafeLine(rv.Title), render.SafeLine(rv.Author), render.SafeLine(rv.URL))
	}
	return nil
}

// vouchWriteAction opens (or adds to) the caller's vouch review.
func vouchWriteAction(action string) cli.ActionFunc {
	return func(ctx context.Context, c *cli.Command) error {
		user, err := vouchUserArg(c)
		if err != nil {
			return err
		}
		rc, path, err := vouchClient(ctx, c)
		if err != nil {
			return err
		}
		return vouchWrite(ctx, rc, path, action, user, c.String("message"), !c.Bool("no-automerge"), renderOptions(c).JSON)
	}
}

// vouchWrite is gs vouch add, denounce and remove against the API at path.
func vouchWrite(ctx context.Context, rc *reviewclient.Client, path, action, user, reason string, automerge, asJSON bool) error {
	body := map[string]any{"user": user, "action": action, "automerge": automerge}
	if action != "remove" {
		body["reason"] = reason
	}
	var out struct {
		Review    string `json:"review"`
		URL       string `json:"url"`
		Entry     string `json:"entry"`
		Created   bool   `json:"created"`
		Automerge bool   `json:"automerge"`
	}
	if err := rc.Do(ctx, "POST", path, body, &out); err != nil {
		return vouchErr(err)
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"review": out.Review, "url": out.URL, "entry": out.Entry})
	}
	verb := map[string]string{"vouch": "vouching for", "denounce": "denouncing", "remove": "removing"}[action]
	how := "opened"
	if !out.Created {
		how = "added to"
	}
	fmt.Printf("%s %s, %s %s\n", how, render.SafeLine(out.Review), verb, render.SafeLine(out.Entry))
	if out.Automerge {
		fmt.Println("automerge is on: it lands once the repo's approval rules are met")
	}
	fmt.Println(render.SafeLine(out.URL))
	return nil
}

// vouchErr words a refusal from the vouch API as its message and code
// ("@gus is already vouched (already_vouched)"), keeping the code for
// --json.
func vouchErr(err error) error {
	var apiErr *reviewclient.APIError
	if errors.As(err, &apiErr) && apiErr.Message != "" {
		return &vouchAPIError{apiErr}
	}
	return err
}

type vouchAPIError struct{ *reviewclient.APIError }

func (e *vouchAPIError) Error() string { return e.Message + " (" + e.Code + ")" }
func (e *vouchAPIError) Unwrap() error { return e.APIError }

// exitStatus ends gs with that status and no message: the command already
// printed what it found (gs vouch check's 1 and 2).
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
