package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

// gs repo rename, archive and unarchive (docs/design/2026-12-01-repo-rename.md):
// each is one PATCH /api/v1/repos/{ns}/{name}, refused to anyone but the
// repo's owners, its org's owners and admins, and site admins.

const (
	repoRenameUsage    = "usage: gs repo rename <new-name> [<ns>/<name>] [--force]"
	repoArchiveUsage   = "usage: gs repo archive [<ns>/<name>] [--force]"
	repoUnarchiveUsage = "usage: gs repo unarchive [<ns>/<name>]"
)

// repoRenameAction renames a repo within its namespace. The repo argument
// defaults to the one the current clone's origin names; run in such a
// clone, it also points origin at the new name.
func repoRenameAction(ctx context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) == 0 || len(args) > 2 {
		return errors.New(repoRenameUsage)
	}
	newName, repoArg := strings.TrimSpace(args[0]), ""
	if len(args) == 2 {
		repoArg = args[1]
	}
	if strings.Contains(newName, "/") {
		return fmt.Errorf("a repo is renamed within its namespace: give the new name alone (%s)", repoRenameUsage)
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, repoArg)
	if err != nil {
		return err
	}
	repo, renamed := ns+"/"+name, ns+"/"+newName
	if err := confirmRepoChange(c, fmt.Sprintf("Rename %s to %s? The old name redirects to it until someone creates a repo with that name.", repo, renamed),
		"rename "+repo); err != nil {
		return err
	}
	if err := sendRepoChange(ctx, cfg.Server, cfg.Token, ns, name, map[string]any{"name": newName}); err != nil {
		return err
	}
	fmt.Printf("%s is now %s\n", repo, renamed)
	wd, _ := os.Getwd()
	if repoutil.InferRepoFromOrigin(wd) != repo {
		fmt.Println(render.SafeLine("next: in each clone of it, gs remote set-url origin <its new clone URL>"))
		return nil
	}
	url, err := movedRemoteURL(wd, "origin", newName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not point origin at %s: %s\n", renamed, render.Safe(err.Error()))
		return nil
	}
	if err := exec.CommandContext(ctx, "git", "-C", wd, "remote", "set-url", "origin", url).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "could not point origin at %s: %s\n", renamed, render.Safe(err.Error()))
		return nil
	}
	fmt.Println(render.SafeLine("origin now points at " + url))
	return nil
}

// movedRemoteURL is remote's URL in the clone at dir with the repo name,
// its last path segment, replaced by newName (".git" kept).
func movedRemoteURL(dir, remote, newName string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", remote).Output()
	if err != nil {
		return "", err
	}
	url := strings.TrimSpace(string(out))
	suffix := ""
	if strings.HasSuffix(url, ".git") {
		url, suffix = strings.TrimSuffix(url, ".git"), ".git"
	}
	i := strings.LastIndexAny(url, "/:")
	if i < 0 {
		return "", fmt.Errorf("%s's URL names no repo", remote)
	}
	return url[:i+1] + newName + suffix, nil
}

// repoArchiveAction archives a repo: it becomes read-only until an owner
// unarchives it.
func repoArchiveAction(ctx context.Context, c *cli.Command) error {
	return setRepoArchived(ctx, c, true)
}

// repoUnarchiveAction unarchives a repo. It needs no confirmation: it only
// gives back what archive took.
func repoUnarchiveAction(ctx context.Context, c *cli.Command) error {
	return setRepoArchived(ctx, c, false)
}

func setRepoArchived(ctx context.Context, c *cli.Command, archived bool) error {
	usage := repoUnarchiveUsage
	if archived {
		usage = repoArchiveUsage
	}
	if c.NArg() > 1 {
		return errors.New(usage)
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, c.Args().First())
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	current, err := fetchRepoArchived(ctx, cfg.Server, cfg.Token, ns, name)
	if err != nil {
		return err
	}
	if current == archived {
		if archived {
			fmt.Printf("%s is already archived\n", repo)
		} else {
			fmt.Printf("%s is not archived\n", repo)
		}
		return nil
	}
	if archived {
		if err := confirmRepoChange(c, fmt.Sprintf("Archive %s? It becomes read-only: no pushes, reviews, comments, issues or CI until an owner unarchives it. Clones and fetches keep working.", repo),
			"archive "+repo); err != nil {
			return err
		}
	}
	if err := sendRepoChange(ctx, cfg.Server, cfg.Token, ns, name, map[string]any{"archived": archived}); err != nil {
		return err
	}
	if archived {
		fmt.Printf("%s is archived. It is read-only until an owner runs gs repo unarchive %s\n", repo, repo)
	} else {
		fmt.Printf("%s is no longer archived\n", repo)
	}
	return nil
}

// confirmRepoChange asks question unless --force is set; a session with no
// terminal and no --force refuses rather than wait forever.
func confirmRepoChange(c *cli.Command, question, what string) error {
	if c.Bool("force") {
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("refusing to %s without confirmation; re-run with --force", what)
	}
	fmt.Fprintf(os.Stderr, "%s [y/N]: ", question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("aborted")
	}
}

// fetchRepoArchived reads whether the repo is archived.
func fetchRepoArchived(ctx context.Context, server, token, ns, name string) (bool, error) {
	res, err := repoVisibilityRequest(ctx, server, token, ns, name, http.MethodGet, nil)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, repoChangeErr(res, ns, name)
	}
	var out struct {
		Archived bool `json:"archived"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.Archived, nil
}

// sendRepoChange PATCHes one change to the repo.
func sendRepoChange(ctx context.Context, server, token, ns, name string, change map[string]any) error {
	body, err := json.Marshal(change)
	if err != nil {
		return err
	}
	res, err := repoVisibilityRequest(ctx, server, token, ns, name, http.MethodPatch, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return repoChangeErr(res, ns, name)
	}
	return nil
}

// repoChangeErr maps a refused rename or archive to a readable error, with
// the server's next step when it names one.
func repoChangeErr(res *http.Response, ns, name string) error {
	var e struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&e)
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("not signed in - run `gs login` first")
	case res.StatusCode == http.StatusForbidden:
		return fmt.Errorf("only an owner of %s/%s can rename, archive or unarchive it", ns, name)
	case res.StatusCode == http.StatusNotFound:
		return fmt.Errorf("repository %s/%s not found", ns, name)
	case e.Error.Message != "":
		msg := e.Error.Message
		if hint, _ := e.Error.Details["hint"].(string); hint != "" && !strings.Contains(msg, hint) {
			msg += "\n  next: " + hint
		}
		return errors.New(render.SafeLine(msg))
	}
	return fmt.Errorf("the change failed: server returned %d", res.StatusCode)
}
