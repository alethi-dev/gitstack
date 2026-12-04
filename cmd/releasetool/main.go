// Command releasetool holds the release workflow's checks and the files it
// writes (.github/workflows/release.yml, docs/operations/releasing.md).
//
//	releasetool hosted -commit SHA [-site https://gitstack.sh]
//	releasetool check -version X.Y.Z
//	releasetool pubkey
//	releasetool keys
//	releasetool fresh -version X.Y.Z
//	releasetool compat -version X.Y.Z -out FILE [-image-digest sha256:...]
//	releasetool compose -version X.Y.Z -out FILE [-in compose.yaml]
//
// hosted refuses a release of a commit the hosted site does not run yet:
// the site's build must name that commit or one after it, or the commit's
// parent when the commit changes only buildinfo.Release. It never deploys.
//
// check refuses a release whose version differs from buildinfo.Release in
// the source being released, is not newer than every release already
// published on the release repo, or whose floors (buildinfo.MinClient and
// MinServer) are above X.(Y-1).0 or below the newest release's. The rules
// are in Check, a pure function, so they are tested without GitHub.
//
// pubkey prints the release signing key's minisign public key, and refuses
// while internal/buildinfo/minisign.pub holds no key.
//
// keys refuses unless the release key list compiled in from release/
// verifies against the root key there and names that signing key, so the
// placeholders stop a release and every release is signed by a key gs
// update trusts.
//
// fresh refuses a version that already has a release, draft or published,
// on the release repo.
//
// compat writes the release's compat.json asset: its version, its floors
// and the image digest.
//
// compose writes the release's compose.yaml asset: the shipped compose.yaml
// with its default image pinned to the release's tag.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

const defaultRepo = "alethi-dev/gitstack-releases"

const usage = `usage:
  releasetool hosted -commit SHA [-site URL]
  releasetool check -version X.Y.Z [-repo owner/name]
  releasetool pubkey
  releasetool keys
  releasetool fresh -version X.Y.Z [-repo owner/name]
  releasetool compat -version X.Y.Z -out FILE [-image-digest sha256:...]
  releasetool compose -version X.Y.Z -out FILE [-in compose.yaml]`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "hosted":
		return runHosted(args[1:], stdout, stderr, execGit, &http.Client{Timeout: 30 * time.Second})
	case "check":
		return runCheck(args[1:], getenv, stdout, stderr)
	case "pubkey":
		return runPubkey(args[1:], stdout, stderr)
	case "keys":
		return runKeys(args[1:], stdout, stderr)
	case "fresh":
		return runFresh(args[1:], getenv, stdout, stderr)
	case "compat":
		return runCompat(args[1:], stdout, stderr)
	case "compose":
		return runCompose(args[1:], stdout, stderr)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func runCheck(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "the version being released, without the v prefix")
	repo := fs.String("repo", defaultRepo, "the repo releases are published to")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	gh := newGitHub(getenv, *repo)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	releases, err := gh.Releases(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "listing releases on %s: %v\n", *repo, err)
		return 1
	}
	var prev *Floors
	if last := newest(releases); last != nil {
		if prev, err = gh.Floors(ctx, *last); err != nil {
			fmt.Fprintf(stderr, "reading the floors of %s: %v\n", last.Tag, err)
			return 1
		}
	}
	published := make([]string, len(releases))
	for i, r := range releases {
		published[i] = r.Tag
	}
	if err := Check(*version, source, published, prev); err != nil {
		fmt.Fprintf(stderr, "refusing to release %s: %v\n", *version, err)
		return 1
	}
	fmt.Fprintf(stdout, "version %s matches the source and is newer than the %d published releases; "+
		"it serves gs %s and later and talks to servers %s and later\n", *version, len(published), source.MinClient, source.MinServer)
	return 0
}

// newGitHub is the release repo's API client, at GITHUB_API_URL when set
// and with GITHUB_TOKEN when set.
func newGitHub(getenv func(string) string, repo string) *GitHub {
	api := getenv("GITHUB_API_URL")
	if api == "" {
		api = "https://api.github.com"
	}
	return &GitHub{API: api, Repo: repo, Token: getenv("GITHUB_TOKEN")}
}
