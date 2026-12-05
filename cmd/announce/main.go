// Command announce posts GitStack's changelog to the community Discord's
// #announcements channel through a webhook: a header line, then a card per
// entry that carries the whole entry, its images included, so people can
// read it in Discord:
//
//	announce release -version X.Y.Z [-dry-run] [-webhook-env NAME]
//	announce deploy -from SHA [-to SHA] [-dir .] [-dry-run] [-webhook-env NAME]
//
// release posts the entries whose gs_version is X.Y.Z (surface cli or
// both), from the changelog compiled into this build, so run it at the
// released commit. A release with no entries posts the header alone,
// linked to its GitHub release. The release workflow's announce job runs it once the
// release is public (.github/workflows/release.yml).
//
// deploy posts the entries with surface web that the deploy put on the
// site: those whose file is in changelog/ at -to but not at -from,
// compared by slug and read from git, so both commits must be in the
// clone. Nothing new posts nothing, so a rollback posts nothing. The
// deploy workflow runs it after a successful deploy, with -from the commit
// production ran before (.github/workflows/deploy.yml, cmd/proddeploy).
//
// The webhook URL comes from the environment variable -webhook-env names,
// DISCORD_RELEASE_WEBHOOK_URL by default; point it at another channel's
// webhook to preview there. Without the variable the command fails, even
// when there is nothing to post, so a missing secret shows on the first
// run. The cards are packed into as few messages as Discord's limits
// allow, posted in order. -dry-run prints the messages it would post, as
// a JSON array, and needs no webhook.
//
// It is its own command rather than a releasetool subcommand because the
// deploy workflow runs it too, and a deploy is not part of a release.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
)

const usage = `usage:
  announce release -version X.Y.Z [-dry-run] [-webhook-env NAME]
  announce deploy -from SHA [-to SHA] [-dir DIR] [-dry-run] [-webhook-env NAME]`

// defaultWebhookEnv holds the #announcements webhook in CI, a secret of
// the release and "gitstack / production" environments.
const defaultWebhookEnv = "DISCORD_RELEASE_WEBHOOK_URL"

var versionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// options are the flags both subcommands take.
type options struct {
	dryRun      bool
	webhookEnv  string
	site        string
	releaseRepo string
}

func (o *options) register(fs *flag.FlagSet) {
	fs.BoolVar(&o.dryRun, "dry-run", false, "print the JSON payload instead of posting it")
	fs.StringVar(&o.webhookEnv, "webhook-env", defaultWebhookEnv, "the environment variable that holds the webhook URL")
	fs.StringVar(&o.site, "site", "https://gitstack.sh", "the site the message links to")
	fs.StringVar(&o.releaseRepo, "release-repo", "alethi-dev/gitstack-releases", "the GitHub repo releases are published to")
}

func (o options) siteURLs() Site {
	return Site{Origin: strings.TrimRight(o.site, "/"), ReleaseRepo: o.releaseRepo}
}

// newWebhookPoster is how a message is posted; tests replace it.
var newWebhookPoster = func(url string) poster {
	return Webhook{URL: url, Client: &http.Client{Timeout: 30 * time.Second}, Sleep: sleep}
}

type poster interface {
	Post(ctx context.Context, p Payload) error
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "release":
		return runRelease(args[1:], getenv, stdout, stderr)
	case "deploy":
		return runDeploy(args[1:], getenv, stdout, stderr)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func runRelease(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	o.register(fs)
	version := fs.String("version", "", "the gs release, without the v prefix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !versionRe.MatchString(*version) {
		fmt.Fprintf(stderr, "-version must be plain semver like 0.2.0, got %q\n", *version)
		return 2
	}
	url, code, ok := webhookURL(o, getenv, stderr)
	if !ok {
		return code
	}
	entries := ReleaseEntries(changelog.All(), *version)
	fmt.Fprintf(stderr, "gs %s: %s\n", *version, count(len(entries), "changelog entry", "changelog entries"))
	return deliver(o, url, ReleaseMessages(o.siteURLs(), *version, entries), stdout, stderr)
}

func runDeploy(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	o.register(fs)
	from := fs.String("from", "", "the commit production ran before the deploy; empty posts nothing")
	to := fs.String("to", "HEAD", "the commit the deploy put on production")
	dir := fs.String("dir", ".", "the git clone to read both commits from")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	url, code, ok := webhookURL(o, getenv, stderr)
	if !ok {
		return code
	}
	if *from == "" {
		fmt.Fprintln(stdout, "the commit production ran before is unknown, so there is nothing to compare; not posting")
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	entries, err := deployEntries(ctx, gitRepo{dir: *dir}, *from, *to)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	msgs := DeployMessages(o.siteURLs(), entries)
	if len(msgs) == 0 {
		fmt.Fprintf(stdout, "no new web changelog entries between %s and %s; not posting\n", *from, *to)
		return 0
	}
	fmt.Fprintf(stderr, "%s between %s and %s\n", count(len(entries), "new web changelog entry", "new web changelog entries"), *from, *to)
	return deliver(o, url, msgs, stdout, stderr)
}

// webhookURL reads the webhook URL, or fails when it is missing and this
// is not a dry run.
func webhookURL(o options, getenv func(string) string, stderr io.Writer) (string, int, bool) {
	if o.dryRun {
		return "", 0, true
	}
	url := strings.TrimSpace(getenv(o.webhookEnv))
	if url == "" {
		fmt.Fprintf(stderr, "::error::%s is not set, so nothing can be posted to Discord. "+
			"Store the #announcements webhook URL as the %s secret of this workflow's environment, or pass -dry-run.\n", o.webhookEnv, o.webhookEnv)
		return "", 1, false
	}
	return url, 0, true
}

// deliver prints msgs on a dry run and otherwise posts them one after
// another, stopping at the first that fails.
func deliver(o options, url string, msgs []Payload, stdout, stderr io.Writer) int {
	fmt.Fprintf(stderr, "%s\n", count(len(msgs), "message", "messages"))
	if o.dryRun {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(msgs); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	w := newWebhookPoster(url)
	for i, p := range msgs {
		if err := w.Post(ctx, p); err != nil {
			fmt.Fprintf(stderr, "::error::posting message %d of %d to Discord (%s): %v\n", i+1, len(msgs), describeMessage(p), err)
			switch {
			case i == 1:
				fmt.Fprintln(stderr, "::error::message 1 was posted; post the rest by hand, not with this job again, or it shows twice")
			case i > 1:
				fmt.Fprintf(stderr, "::error::messages 1 to %d were posted; post the rest by hand, not with this job again, or they show twice\n", i)
			}
			return 1
		}
		fmt.Fprintf(stdout, "posted message %d of %d to Discord (%s)\n", i+1, len(msgs), describeMessage(p))
	}
	return 0
}

// describeMessage names a message's cards for the log.
func describeMessage(p Payload) string {
	var titles []string
	for _, e := range p.Embeds {
		if e.Title != "" {
			titles = append(titles, fmt.Sprintf("%q", e.Title))
		}
	}
	if len(titles) == 0 {
		return "header only"
	}
	return strings.Join(titles, ", ")
}

// count is n with the noun that fits it.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
