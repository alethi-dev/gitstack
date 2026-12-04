//go:build mage

package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// prodAPIURL is any production API response; every one carries the
// server's build ID in prodVersionHeader (internal/protocol HeaderServer).
const (
	prodAPIURL        = "https://gitstack.sh/api/v1/"
	prodVersionHeader = "X-GS-Server-Version"
)

// prodBuildCommit is the commit prefix in a production build ID: the last
// dot-separated field of the build metadata in "0.12.0+2026.11.01.076b461"
// (the Dockerfile stamps the release, the date and the first seven
// characters of RAILWAY_GIT_COMMIT_SHA), or what follows the last "-" in a
// build from before release stamping, "2026.10.18-076b461".
func prodBuildCommit(version string) (string, error) {
	var sha string
	if i := strings.IndexByte(version, '+'); i >= 0 {
		meta := version[i+1:]
		sha = meta[strings.LastIndexByte(meta, '.')+1:]
	} else if i := strings.LastIndexByte(version, '-'); i >= 0 {
		sha = version[i+1:]
	}
	if len(sha) < 7 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", errors.Errorf("production reports build %q, which names no commit", version)
	}
	return sha, nil
}

// prodVersion asks production for its build ID.
func prodVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, prodAPIURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.Wrap(err, "asking production for its build")
	}
	defer resp.Body.Close()
	v := resp.Header.Get(prodVersionHeader)
	if v == "" {
		return "", errors.Errorf("%s answered %s without a %s header", prodAPIURL, resp.Status, prodVersionHeader)
	}
	return v, nil
}

// prodCommit is the full commit production runs, after fetching main,
// and its build ID.
func prodCommit(ctx context.Context, git func(...string) (string, error)) (sha, version string, err error) {
	version, err = prodVersion(ctx)
	if err != nil {
		return "", "", err
	}
	short, err := prodBuildCommit(version)
	if err != nil {
		return "", "", err
	}
	if _, err := git("fetch", "--quiet", "origin", "main"); err != nil {
		return "", "", errors.Wrap(err, "git fetch origin main")
	}
	sha, err = git("rev-parse", "--verify", "--quiet", short+"^{commit}")
	if err != nil {
		return "", "", errors.Errorf("production runs %s (build %s), which this checkout does not have even after fetching main", short, version)
	}
	return sha, version, nil
}

// deployStatus prints the commit production runs, main's tip, and the main
// commits production does not have yet.
func deployStatus(ctx context.Context) error {
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		out, err := cmd.Output(ctx, cmd.WithDir(root), cmd.WithCMD("git", args...))
		// Trim only the trailing newline: the log's lines start with an indent.
		return strings.TrimRight(string(out), "\n"), err
	}

	prod, version, err := prodCommit(ctx, git)
	if err != nil {
		return err
	}
	tip, err := git("rev-parse", "origin/main")
	if err != nil {
		return errors.Wrap(err, "git rev-parse origin/main")
	}
	subject := func(sha string) string {
		s, _ := git("log", "-1", "--format=%h %s", sha)
		return s
	}
	fmt.Printf("production  %s  (build %s)\n", subject(prod), version)
	fmt.Printf("main        %s\n", subject(tip))

	switch {
	case prod == tip:
		fmt.Println("\nproduction runs main's tip; nothing to deploy.")
	case isAncestor(git, prod, tip):
		count, _ := git("rev-list", "--count", prod+".."+tip)
		n, _ := strconv.Atoi(count)
		log, _ := git("log", "--no-decorate", "--format=  %h %s", prod+".."+tip)
		fmt.Printf("\nmain has %d %s production does not:\n%s\n\nDeploy them with: mage deploy\n", n, plural(n, "commit", "commits"), log)
	default:
		fmt.Println("\nproduction runs a commit that is not in main's history (a rollback, or main moved under it).")
	}
	return nil
}

// isAncestor reports whether a is an ancestor of b.
func isAncestor(git func(...string) (string, error), a, b string) bool {
	_, err := git("merge-base", "--is-ancestor", a, b)
	return err == nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
