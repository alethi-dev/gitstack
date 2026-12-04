package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

const repoVisibilityUsage = "usage: gs repo visibility <public|private> [<ns>/<name>] [--force]"

// repoVisibilityAction makes a repo public or private through
// PATCH /api/v1/repos/{ns}/{name}. Only the repo's owners and site admins may
// change it. The repo argument is optional and defaults to the one the
// current clone's origin names. A repo that already has the visibility is
// left alone; otherwise the change is confirmed interactively unless --force
// is set.
func repoVisibilityAction(ctx context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) == 0 || len(args) > 2 || (args[0] != "public" && args[0] != "private") {
		return errors.New(repoVisibilityUsage)
	}
	want, repoArg := args[0], ""
	if len(args) == 2 {
		repoArg = args[1]
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, repoArg)
	if err != nil {
		return err
	}
	repo := ns + "/" + name
	current, err := fetchRepoVisibility(ctx, cfg.Server, cfg.Token, ns, name)
	if err != nil {
		return err
	}
	if current == want {
		fmt.Printf("%s is already %s\n", repo, want)
		return nil
	}
	lanes := 0
	if want == "private" {
		if lanes, err = countRepoLanes(ctx, cfg, repo); err != nil {
			return err
		}
	}
	if err := confirmRepoVisibility(c, repo, want, lanes); err != nil {
		return err
	}
	if err := sendRepoVisibility(ctx, cfg.Server, cfg.Token, ns, name, want); err != nil {
		return err
	}
	fmt.Printf("%s is now %s\n", repo, want)
	if lanes > 0 {
		fmt.Printf("dropped %s\n", laneCount(lanes))
	}
	return nil
}

// confirmRepoVisibility gates the change. --force skips the prompt; a
// non-interactive session without --force refuses rather than block forever.
func confirmRepoVisibility(c *cli.Command, repo, want string, lanes int) error {
	if c.Bool("force") {
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("refusing to make %s %s without confirmation; re-run with --force", repo, want)
	}
	consequence := "Anyone will be able to read it."
	if want == "private" {
		consequence = "Only people with access will be able to read it."
		if lanes > 0 {
			consequence += " It drops " + laneCount(lanes) + " and abandons their open reviews."
		}
	}
	fmt.Fprintf(os.Stderr, "Make %s %s? %s [y/N]: ", repo, want, consequence)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("aborted")
	}
}

// fetchRepoVisibility reads the repo's current visibility from
// GET /api/v1/repos/{ns}/{name}, which answers anyone who can read the
// repo. Only its admins may change it; the PATCH refuses anyone else.
func fetchRepoVisibility(ctx context.Context, server, token, ns, name string) (string, error) {
	res, err := repoVisibilityRequest(ctx, server, token, ns, name, http.MethodGet, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", repoVisibilityErr(res, ns, name)
	}
	var out struct {
		Visibility string `json:"visibility"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Visibility, nil
}

// sendRepoVisibility issues the PATCH that sets the visibility.
func sendRepoVisibility(ctx context.Context, server, token, ns, name, visibility string) error {
	// Going private drops the repo's lanes, which the confirmation named.
	req := map[string]any{"visibility": visibility}
	if visibility == "private" {
		req["drop_lanes"] = true
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	res, err := repoVisibilityRequest(ctx, server, token, ns, name, http.MethodPatch, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return repoVisibilityErr(res, ns, name)
	}
	return nil
}

func repoVisibilityRequest(ctx context.Context, server, token, ns, name, method string, body []byte) (*http.Response, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, method+" repo")
	}
	return res, nil
}

// repoVisibilityErr maps a refused visibility read or change to a readable
// error. A plan refusal (making a repo private past the member limit) carries
// its own message.
func repoVisibilityErr(res *http.Response, ns, name string) error {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&e)
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		return fmt.Errorf("only an owner of %s/%s can change its visibility", ns, name)
	case http.StatusNotFound:
		return fmt.Errorf("repository %s/%s not found", ns, name)
	}
	if e.Error.Message != "" && (res.StatusCode == http.StatusPaymentRequired || res.StatusCode == http.StatusBadRequest) {
		return errors.New(e.Error.Message)
	}
	return fmt.Errorf("visibility change failed: server returned %d", res.StatusCode)
}

// countRepoLanes counts repo's contributor lanes (GET .../lanes).
func countRepoLanes(ctx context.Context, cfg *config.Config, repo string) (int, error) {
	var out struct {
		Lanes []json.RawMessage `json:"lanes"`
	}
	if err := reviewclient.New(cfg).Do(ctx, "GET", "/repos/"+repo+"/lanes", nil, &out); err != nil {
		return 0, err
	}
	return len(out.Lanes), nil
}

func laneCount(n int) string {
	if n == 1 {
		return "1 contributor lane"
	}
	return fmt.Sprintf("%d contributor lanes", n)
}
