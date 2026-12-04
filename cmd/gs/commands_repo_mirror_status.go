package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// repoMirrorStatusAction prints the per-branch GitHub mirror push outcomes
// (GET /repos/{ns}/{name}/mirror/status). This is the terminal-visible health
// read #151 asked for: a branch whose last mirror push failed stays failing
// here until that branch's next successful push (or a pull from GitHub finds
// it in sync), regardless of what other branches did in between.
func repoMirrorStatusAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo mirror-status [<ns>/<name>]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	status, err := fetchMirrorStatus(ctx, cfg.Server, cfg.Token, ns, name)
	if err != nil {
		return err
	}
	printMirrorStatus(newRenderer(c, os.Stdout), ns, name, status)
	return nil
}

type mirrorStatusResponse struct {
	GitHubMirror struct {
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
	} `json:"github_mirror"`
	Refs []mirrorRefStatus `json:"refs"`
	// GitHubChecked is true when each row's GitHubSHA is GitHub's live tip,
	// false when GitHub could not be read.
	GitHubChecked bool `json:"github_checked"`
}

type mirrorRefStatus struct {
	Ref   string `json:"ref"`
	SHA   string `json:"sha"`
	At    string `json:"at"`
	Error string `json:"error"`
	// ForgeSHA is what the forge's branch actually points at (issue #243).
	// Empty for rows whose branch no longer exists on the forge.
	ForgeSHA string `json:"forge_sha"`
	// Protected marks a failure GitHub's branch protection caused, which a
	// resync can't clear; Hint says what to do instead (issue #297).
	Protected bool   `json:"protected"`
	Hint      string `json:"hint"`
	// GitHubSHA is what GitHub's branch points at right now ("" when GitHub
	// lacks the branch); meaningful only when the response's GitHubChecked
	// is true.
	GitHubSHA string `json:"github_sha"`
	// GitHubMoved marks a branch changed on GitHub directly: GitHub's tip is
	// neither GitStack's nor the one gs last pushed or saw there. A resync
	// leaves it alone unless it is named with --force.
	GitHubMoved bool `json:"github_moved"`
	// Managed marks a GitHub-managed branch (.gitstack/policy.toml [mirror]
	// github_managed): GitStack follows GitHub and never pushes it.
	Managed bool `json:"managed"`
	// TagConflict marks a tag GitHub and GitStack have at different
	// objects. GitStack keeps its own, and no resync changes either side;
	// Hint says how to settle it.
	TagConflict bool `json:"tag_conflict"`
	// Tag marks a tag's row (refs/tags/<name>). A server keeps one only
	// while the tag's push fails; ForgeSHA and GitHubSHA are then each
	// side's object, and GitHubMoved says GitHub has another one.
	Tag bool `json:"tag"`
}

func fetchMirrorStatus(ctx context.Context, server, token, ns, name string) (*mirrorStatusResponse, error) {
	// include_missing opts in to synthetic rows for branches the mirror never
	// received; this client knows how to render them (older clients would show
	// them as "ok", which is why the server gates them on the param).
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/mirror/status?include_missing=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, "GET mirror/status")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		return nil, fmt.Errorf("you need write access to %s/%s to read its mirror status", ns, name)
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s/%s not found", ns, name)
	case http.StatusBadRequest:
		return nil, fmt.Errorf("%s/%s has no GitHub mirror configured", ns, name)
	case http.StatusServiceUnavailable:
		return nil, fmt.Errorf("the GitHub App integration is not enabled on this server")
	default:
		return nil, fmt.Errorf("mirror-status failed: server returned %d", res.StatusCode)
	}
	var out mirrorStatusResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func printMirrorStatus(r *render.Renderer, ns, name string, status *mirrorStatusResponse) {
	target := render.SafeLine(status.GitHubMirror.Owner + "/" + status.GitHubMirror.Repo)
	fmt.Fprintf(r.Out(), "%s → github.com/%s\n", ns+"/"+name, target)
	if len(status.Refs) == 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("no mirror pushes recorded yet"))
		return
	}
	checked := status.GitHubChecked
	needsResync := false
	var moved []string
	for _, ref := range status.Refs {
		ref = ref.safe()
		if ref.TagConflict {
			// GitHub made this tag at another object (the inbound side
			// records it); no resync settles it.
			fmt.Fprintf(r.Out(), "%s %s %s\n  %s\n  %s\n", r.Bad("conflict"), "tag "+strings.TrimPrefix(ref.Ref, "refs/tags/"), r.Dim(ref.At), render.Safe(ref.Error), render.Safe(ref.Hint))
			continue
		}
		if ref.Tag {
			needsResync = printTagStatus(r, ref, checked) || needsResync
			continue
		}
		branch := render.SafeLine(strings.TrimPrefix(ref.Ref, "refs/heads/"))
		sha := shortSHA(ref.SHA)
		forge := shortSHA(ref.ForgeSHA)
		github := shortSHA(ref.GitHubSHA)
		switch {
		case ref.Managed:
			at := "not on GitHub"
			if checked && ref.GitHubSHA != "" {
				at = "GitHub has " + github
			} else if !checked {
				at = "GitHub not checked"
			}
			fmt.Fprintf(r.Out(), "%s %s %s\n", r.Dim("managed"), branch, r.Dim(at+"; GitStack follows GitHub"))
		case ref.Error != "":
			// A failing row keeps the last tip confirmed on GitHub, not the
			// tip the failed push attempted.
			confirmed := "nothing confirmed on GitHub yet"
			if sha != "" {
				confirmed = "last confirmed on GitHub: " + sha
			}
			fmt.Fprintf(r.Out(), "%s %s %s\n  %s\n  %s\n", r.Bad("failing"), branch, r.Dim(ref.At), render.Safe(ref.Error), r.Dim(confirmed))
			switch {
			case ref.Protected:
				fmt.Fprintf(r.Out(), "  %s\n", render.Safe(ref.Hint))
			case checked && ref.GitHubMoved:
				moved = append(moved, branch)
				fmt.Fprintf(r.Out(), "  %s\n", "GitHub has "+github+", "+movedWhy(ref))
			default:
				needsResync = true
			}
		case checked && ref.ForgeSHA != "":
			// GitHub's live tip decides. Safe to push only when GitHub lacks
			// the branch or still has the tip gs last pushed (or saw) there
			// (the server's github_moved); any other tip was moved on GitHub
			// directly, e.g. a rollback.
			switch {
			case ref.GitHubSHA == ref.ForgeSHA:
				note := ""
				if ref.SHA != ref.ForgeSHA {
					note = " " + r.Dim("(updated outside GitStack)")
				}
				fmt.Fprintf(r.Out(), "%s %s %s %s%s\n", r.OK("ok     "), branch, r.Dim(forge), r.Dim(ref.At), note)
			case ref.GitHubSHA == "":
				needsResync = true
				fmt.Fprintf(r.Out(), "%s %s %s %s\n", r.Bad("missing"), branch, r.Dim(forge), "not on GitHub")
			case !ref.GitHubMoved:
				needsResync = true
				fmt.Fprintf(r.Out(), "%s %s %s\n", r.Bad("stale  "), branch,
					"GitHub has "+github+", GitStack has "+forge)
			default:
				moved = append(moved, branch)
				fmt.Fprintf(r.Out(), "%s %s %s\n", r.Warn("moved  "), branch,
					"GitHub has "+github+", GitStack has "+forge+"; "+movedWhy(ref))
			}
		case ref.SHA == "" && ref.ForgeSHA != "":
			// The branch exists on the forge but no push was ever recorded:
			// the mirror has never seen it.
			needsResync = true
			fmt.Fprintf(r.Out(), "%s %s %s %s\n", r.Bad("missing"), branch, r.Dim(forge), "never pushed to the mirror")
		case ref.ForgeSHA != "" && ref.ForgeSHA != ref.SHA:
			// The forge's branch moved past what was last pushed: a
			// server-side ref move the mirror never received.
			needsResync = true
			fmt.Fprintf(r.Out(), "%s %s %s\n", r.Bad("stale  "), branch,
				"mirror has "+sha+", forge has "+forge)
		default:
			fmt.Fprintf(r.Out(), "%s %s %s %s\n", r.OK("ok     "), branch, r.Dim(sha), r.Dim(ref.At))
		}
	}
	if needsResync && checked {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("next: gs repo resync-github   (catches GitHub up; leaves branches changed on GitHub alone)"))
	}
	if len(moved) > 0 {
		flags := ""
		for _, b := range moved {
			flags += " --force " + b
		}
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("for branches changed on GitHub, pick a side:"))
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("  keep GitHub's version:   gs repo pull-github"+flags))
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("  keep GitStack's version: gs repo resync-github"+flags))
	}
	if !status.GitHubChecked {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("note: GitHub could not be read just now, so this shows gs's own push records only; run this again before resyncing"))
	}
}

// printTagStatus prints a tag's row and reports whether a resync may fix
// it. A tag never moves, so one GitHub has at another object is settled
// only by deleting it on one side.
func printTagStatus(r *render.Renderer, ref mirrorRefStatus, checked bool) bool {
	name := "tag " + render.SafeLine(strings.TrimPrefix(ref.Ref, "refs/tags/"))
	if ref.Error == "" {
		fmt.Fprintf(r.Out(), "%s %s %s\n", r.OK("ok     "), name, r.Dim(ref.At))
		return false
	}
	fmt.Fprintf(r.Out(), "%s %s %s\n  %s\n", r.Bad("failing"), name, r.Dim(ref.At), render.Safe(ref.Error))
	switch {
	case checked && ref.GitHubMoved && ref.ForgeSHA != "":
		fmt.Fprintf(r.Out(), "  GitHub has %s, GitStack has %s; tags never move, so a repo owner deletes the tag on one side (on GitHub, or here with gs tag -d %s)\n",
			shortSHA(ref.GitHubSHA), shortSHA(ref.ForgeSHA), strings.TrimPrefix(ref.Ref, "refs/tags/"))
		return false
	case checked && ref.ForgeSHA == "" && ref.GitHubSHA != "":
		fmt.Fprintf(r.Out(), "  deleted here, but GitHub has it at %s, which gs never confirmed; delete it on GitHub to finish\n", shortSHA(ref.GitHubSHA))
		return false
	}
	return true
}

// safe is ref with the one-line text the server sent (ref names, tips,
// times) escaped for the terminal; Error and Hint are escaped where they are
// printed, as they may span lines.
func (ref mirrorRefStatus) safe() mirrorRefStatus {
	for _, f := range []*string{&ref.Ref, &ref.SHA, &ref.At, &ref.ForgeSHA, &ref.GitHubSHA} {
		*f = render.SafeLine(*f)
	}
	return ref
}

// movedWhy says why gs leaves a branch whose GitHub tip it doesn't know:
// it confirmed another tip there (so someone changed it on GitHub), or it
// never confirmed one at all.
func movedWhy(ref mirrorRefStatus) string {
	if ref.SHA == "" {
		return "GitHub's state for this branch was never confirmed, so gs leaves it"
	}
	return "changed outside GitStack, so gs leaves it"
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
