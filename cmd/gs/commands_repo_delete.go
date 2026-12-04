package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/repocreate"
)

// repoDeleteAction deletes a repository the caller owns (or any repo, for a
// site admin) via DELETE /api/v1/repos/{ns}/{name}. The server removes the
// registry entry and the bare repo; it does NOT touch a GitHub mirror.
//
// A bare "<name>" argument defaults to the caller's own namespace, mirroring
// `gs repo create`. The delete is confirmed interactively unless --force is set.
func repoDeleteAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs repo delete <ns>/<name> | <name>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	handle, err := fetchMyHandle(ctx, cfg)
	if err != nil {
		return err
	}
	ns, name, err := repocreate.ParseRepoArg(c.Args().First(), handle)
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	if err := confirmRepoDelete(c, repo); err != nil {
		return err
	}
	if err := sendRepoDelete(ctx, cfg.Server, cfg.Token, ns, name); err != nil {
		return err
	}
	fmt.Printf("Deleted %s\n", repo)
	return nil
}

// confirmRepoDelete gates the destructive call. --force skips the prompt; a
// non-interactive session without --force refuses rather than block forever.
func confirmRepoDelete(c *cli.Command, repo string) error {
	if c.Bool("force") {
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("refusing to delete %s without confirmation; re-run with --force", repo)
	}
	fmt.Fprintf(os.Stderr, "Delete %s and all of its reviews? This cannot be undone. [y/N]: ", repo)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("aborted")
	}
}

// sendRepoDelete issues the authenticated DELETE and maps the status to a
// human-readable error. Bearer auth is CSRF-exempt server-side, so no token
// dance is needed here.
func sendRepoDelete(ctx context.Context, server, token, ns, name string) error {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return gshttp.WrapConnErr(err, server, "DELETE repo")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		return fmt.Errorf("you can only delete repositories you own (or as an admin)")
	case http.StatusNotFound:
		return fmt.Errorf("repository %s/%s not found", ns, name)
	default:
		return fmt.Errorf("delete failed: server returned %d", res.StatusCode)
	}
}
