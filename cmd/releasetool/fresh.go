package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"
)

// Fresh refuses a release whose tag is already on the release repo, as a
// published release or a draft, with or without assets. A version is
// never reused once anything of it is public, and GoReleaser must not add
// to a draft a failed run left behind: delete that draft first.
func Fresh(version string, all []Release) error {
	tag := "v" + version
	for _, r := range all {
		if r.Tag != tag {
			continue
		}
		if !r.Draft {
			return fmt.Errorf("%s is already published; ship the fix as the next patch release", tag)
		}
		return fmt.Errorf("a draft release of %s already exists with %d assets; "+
			"if nothing of %s is public, delete the draft and re-run the failed jobs, else ship the next patch release", tag, len(r.Assets), tag)
	}
	return nil
}

func runFresh(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fresh", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "the version being released, without the v prefix")
	repo := fs.String("repo", defaultRepo, "the repo releases are published to")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !plainVersion.MatchString(*version) {
		fmt.Fprintf(stderr, "fresh: %q is not a plain X.Y.Z version\n", *version)
		return 2
	}
	gh := newGitHub(getenv, *repo)
	if gh.Token == "" {
		// Drafts are listed only to a token that can push to the repo.
		fmt.Fprintln(stderr, "fresh: GITHUB_TOKEN must be a token that can write to the release repo, or drafts stay hidden")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	all, err := gh.AllReleases(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "listing releases on %s: %v\n", *repo, err)
		return 1
	}
	if err := Fresh(*version, all); err != nil {
		fmt.Fprintf(stderr, "refusing to publish %s: %v\n", *version, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s has no release v%s yet, draft or published\n", *repo, *version)
	return 0
}
