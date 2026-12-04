package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/protocol"
)

// buildCommit is the commit prefix a server build ID names: the last
// dot-separated field of the build metadata in "0.12.0+2026.11.01.a1b2c3d",
// or what follows the last "-" in a build from before release stamping,
// "2026.10.18-05db118" (the same rule as cmd/proddeploy and mage deploy).
func buildCommit(build string) (string, error) {
	var sha string
	if i := strings.IndexByte(build, '+'); i >= 0 {
		meta := build[i+1:]
		sha = meta[strings.LastIndexByte(meta, '.')+1:]
	} else if i := strings.LastIndexByte(build, '-'); i >= 0 {
		sha = build[i+1:]
	}
	if len(sha) < 7 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", fmt.Errorf("it reports build %q, which names no commit", build)
	}
	return sha, nil
}

// Git runs git in the release checkout.
type Git func(ctx context.Context, args ...string) (string, error)

// Hosted checks that hosted, which reports build, runs commit (the one
// being released) or a commit after it, or runs commit's parent when
// commit changes nothing but the version (versionOnly). A release goes out
// only once gitstack.sh runs its code, so the tag names a commit of main
// whose code production already runs; the check never deploys
// (docs/design/2026-11-01-releases.md, "Release order and the hosted
// check"). bumped reports that hosted runs the parent.
func Hosted(ctx context.Context, git Git, site, build, commit string) (bumped bool, err error) {
	short, err := buildCommit(build)
	if err != nil {
		return false, fmt.Errorf("%s: %w", site, err)
	}
	prod, err := git(ctx, "rev-parse", "--verify", "--quiet", short+"^{commit}")
	if err != nil {
		return false, fmt.Errorf("%s runs %s (build %s), which this checkout does not have", site, short, build)
	}
	if prod == commit {
		return false, nil
	}
	if _, err := git(ctx, "merge-base", "--is-ancestor", commit, prod); err == nil {
		return false, nil
	}
	if _, err := git(ctx, "merge-base", "--is-ancestor", prod, commit); err == nil {
		if versionOnly(ctx, git, prod, commit) {
			return true, nil
		}
		return false, fmt.Errorf("%s runs %s (build %s), which is behind %s: run `mage deploy`, then dispatch the release again",
			site, short, build, commit[:min(len(commit), 12)])
	}
	return false, fmt.Errorf("%s runs %s (build %s), which is neither %s nor after it: deploy main with `mage deploy`, then dispatch the release again",
		site, short, build, commit[:min(len(commit), 12)])
}

// releaseFile holds buildinfo.Release, the one thing a release commit may
// change over what hosted runs.
const releaseFile = "internal/buildinfo/release.go"

// releaseLine is the line of releaseFile that sets Release.
var releaseLine = regexp.MustCompile(`^\s*Release\s*=\s*"[0-9]+\.[0-9]+\.[0-9]+"$`)

// versionOnly reports whether commit is a single commit whose one parent
// is prod and whose only change is the Release line of releaseFile: the
// release review's bump, with nothing else, not even a floor. Any git
// failure reads as no.
func versionOnly(ctx context.Context, git Git, prod, commit string) bool {
	parents, err := git(ctx, "rev-list", "--parents", "-n", "1", commit)
	if err != nil || parents != commit+" "+prod {
		return false
	}
	// One line out and one in, in one file.
	stat, err := git(ctx, "diff-tree", "-r", "--no-renames", "--numstat", prod, commit)
	if err != nil || stat != "1\t1\t"+releaseFile {
		return false
	}
	before, err := git(ctx, "cat-file", "blob", prod+":"+releaseFile)
	if err != nil {
		return false
	}
	after, err := git(ctx, "cat-file", "blob", commit+":"+releaseFile)
	if err != nil {
		return false
	}
	b, a := strings.Split(before, "\n"), strings.Split(after, "\n")
	if len(b) != len(a) {
		return false
	}
	changed := 0
	for i := range b {
		if b[i] == a[i] {
			continue
		}
		if !releaseLine.MatchString(b[i]) || !releaseLine.MatchString(a[i]) {
			return false
		}
		changed++
	}
	return changed == 1
}

// serverBuild asks site for the build it runs, from the header every API
// response carries.
func serverBuild(ctx context.Context, client *http.Client, site string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(site, "/")+"/api/v1/health", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "gitstack-releasetool")
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("asking %s for its build: %w", site, err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	build := res.Header.Get(protocol.HeaderServer)
	if build == "" {
		return "", fmt.Errorf("%s answered %s without a %s header", site, res.Status, protocol.HeaderServer)
	}
	return build, nil
}

// execGit runs git in the current directory, the release checkout.
func execGit(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func runHosted(args []string, stdout, stderr io.Writer, git Git, client *http.Client) int {
	fs := flag.NewFlagSet("hosted", flag.ContinueOnError)
	fs.SetOutput(stderr)
	commit := fs.String("commit", "", "the full commit being released")
	site := fs.String("site", "https://gitstack.sh", "the hosted site that must run the commit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(*commit) != 40 || strings.Trim(*commit, "0123456789abcdef") != "" {
		fmt.Fprintf(stderr, "hosted: -commit %q is not a full commit id\n", *commit)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	build, err := serverBuild(ctx, client, *site)
	bumped := false
	if err == nil {
		bumped, err = Hosted(ctx, git, *site, build, *commit)
	}
	if err != nil {
		fmt.Fprintf(stderr, "refusing to release: %v\n", err)
		return 1
	}
	if bumped {
		fmt.Fprintf(stdout, "%s runs build %s, the parent of %s, which changes only %s's Release\n", *site, build, *commit, releaseFile)
		return 0
	}
	fmt.Fprintf(stdout, "%s runs build %s, which includes %s\n", *site, build, *commit)
	return 0
}
