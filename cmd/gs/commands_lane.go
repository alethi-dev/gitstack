package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/checkout"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// serverLane is one lane in GET /repos/{ns}/{name}/lanes.
type serverLane struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Branch string `json:"branch"`
	TipSHA string `json:"tip_sha"`
	Owner  struct {
		ULID   string `json:"ulid"`
		Handle string `json:"handle"`
	} `json:"owner"`
}

// checkoutLane is gs checkout @handle/branch: a maintainer fetches a
// contributor's lane on demand and works it as a local branch of the same
// name. The branch is recorded as that lane (lane.SetBranchLane), so gs push,
// gs sync and the review verbs act on the lane, and its pushes are recorded
// as the maintainer's.
func checkoutLane(ctx context.Context, wd, arg string) error {
	handle, branch, ok := strings.Cut(strings.TrimPrefix(arg, "@"), "/")
	if !ok || handle == "" || branch == "" {
		return fmt.Errorf("usage: gs checkout @<handle>/<branch>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return fmt.Errorf("could not infer repo from origin")
	}
	var out struct {
		Lanes []serverLane `json:"lanes"`
	}
	if err := reviewclient.New(cfg).Do(ctx, "GET", "/repos/"+repo+"/lanes?owner="+url.QueryEscape(handle), nil, &out); err != nil {
		return err
	}
	var found *serverLane
	for i := range out.Lanes {
		if out.Lanes[i].Branch == branch {
			found = &out.Lanes[i]
		}
	}
	if found == nil || found.TipSHA == "" {
		return fmt.Errorf("%s has no lane @%s/%s", repo, handle, branch)
	}
	owner := found.Owner.ULID
	// The id names the lane's refs (refs/lanes/<ulid>/...) in git config
	// and fetch refspecs.
	if !ulid.Valid(owner) {
		return fmt.Errorf("the server sent the owner of @%s/%s as %q, which is not a user id", handle, branch, owner)
	}
	if exists := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil; exists &&
		lane.BranchLane(ctx, wd, branch) != owner {
		return fmt.Errorf("you already have a branch named %s; remove it (gs cleanup --discard-unlanded %s) or check @%s/%s out in another clone", branch, branch, handle, branch)
	}
	if err := lane.SetBranchLane(ctx, wd, "origin", branch, owner); err != nil {
		return fmt.Errorf("record %s as @%s's lane: %w", branch, handle, err)
	}
	t := lane.For(ctx, wd, branch)
	if o, err := exec.CommandContext(ctx, "git", "-C", wd, "fetch", "--no-tags", "origin", t.FetchRefspec("origin")).CombinedOutput(); err != nil {
		return fmt.Errorf("fetch @%s/%s: %w: %s", handle, branch, err, strings.TrimSpace(string(o)))
	}
	if exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() != nil {
		if o, err := exec.CommandContext(ctx, "git", "-C", wd, "branch", "--track", branch, t.Upstream("origin")).CombinedOutput(); err != nil {
			return fmt.Errorf("create %s: %w: %s", branch, err, strings.TrimSpace(string(o)))
		}
	}
	if _, err := checkout.CheckoutWithOptions(ctx, wd, branch, checkout.CheckoutOpts{}); err != nil {
		return err
	}
	if err := syncBranchState(ctx, wd); err != nil {
		return err
	}
	if err := lane.FetchLease(ctx, wd, "origin", t); err != nil {
		fmt.Fprintf(os.Stderr, "gs: could not read the lane's manifest: %s\n", render.Safe(err.Error()))
	}
	fmt.Fprintf(os.Stdout, "checked out @%s/%s as %s; your pushes to it are recorded as yours\n", handle, branch, branch)
	return nil
}

// repoPermission is the caller's role on repo (GET /repos/{ns}/{name}
// permission): admin, write, lane or read; "" when the server does not say.
func repoPermission(ctx context.Context, rc *reviewclient.Client, repo string) (string, error) {
	var out struct {
		Permission string `json:"permission"`
	}
	if err := rc.Do(ctx, "GET", "/repos/"+repo, nil, &out); err != nil {
		return "", err
	}
	return out.Permission, nil
}

// fetchMyULID is the signed-in user's ULID (GET /api/v1/me).
func fetchMyULID(ctx context.Context, rc *reviewclient.Client) (string, error) {
	var out struct {
		ULID string `json:"ulid"`
	}
	if err := rc.Do(ctx, "GET", "/me", nil, &out); err != nil {
		return "", err
	}
	if out.ULID == "" {
		return "", fmt.Errorf("the server did not say who you are")
	}
	if !ulid.Valid(out.ULID) {
		return "", fmt.Errorf("the server sent your user id as %q, which is not a user id", out.ULID)
	}
	return out.ULID, nil
}

// ensureContributorClone makes the clone at wd a contributor's clone when the
// caller can only push into their own lane on repo (permission "lane"): their
// branches' stacks then go to refs/lanes/<their ulid>/*, and fetches bring
// their lane back. It reports whether the clone is a contributor's. A clone
// already marked is left as it is; a caller with write is not marked.
//
// A clone already marked stays a contributor's clone; when its user has
// since been given write, it says how to push owner branches instead, and
// changes nothing.
func ensureContributorClone(ctx context.Context, rc *reviewclient.Client, wd, repo string) (bool, error) {
	perm, err := repoPermission(ctx, rc, repo)
	if lane.Contributor(ctx, wd) != "" {
		if err == nil && (perm == "write" || perm == "admin") {
			fmt.Fprintf(os.Stderr, "gs: you can now write %s; run gs lane leave to push new branches as owner branches\n", repo)
		}
		return true, nil
	}
	if err != nil || perm != "lane" {
		return false, err
	}
	me, err := fetchMyULID(ctx, rc)
	if err != nil {
		return false, err
	}
	if err := lane.SetContributor(ctx, wd, "origin", me); err != nil {
		return false, fmt.Errorf("set up your lane: %w", err)
	}
	// Bring back whatever the lane already holds (a clone made elsewhere).
	_ = exec.CommandContext(ctx, "git", "-C", wd, "fetch", "--no-tags", "origin", lane.LaneFetchRefspec("origin", me)).Run()
	return true, nil
}

// submitLane is gs submit for a lane contributor: push the current branch's
// stack to their lane and name its reviews and where a maintainer lands
// them. A contributor never lands (only a writer starts a lane's land).
func submitLane(ctx context.Context, c *cli.Command, rc *reviewclient.Client, wd, repo string) error {
	if err := claimManifestSlot(ctx, wd); err != nil {
		return err
	}
	res, err := push.Push(ctx, push.Opts{Workdir: wd})
	if err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	printPushResult(r, res, false)
	m, _ := manifest.LoadForBranch(wd, res.Branch)
	if m == nil || len(m.Reviews) == 0 {
		fmt.Fprintf(r.Out(), "pushed %s to your lane; carve it into reviews with gs review create -t \"...\"\n", res.Branch)
		return nil
	}
	top := m.Reviews[len(m.Reviews)-1].ReviewID
	// A lane's submit asks for review rather than landing, so it raises the
	// ready line itself, as a land request does on the server: the whole
	// lane stack is then ready, and maintainers see it.
	if _, err := reviewclient.SetReadyLine(ctx, rc, repo, top, true); err != nil {
		fmt.Fprintf(r.Out(), "%s could not mark %s ready for review: %v\n  next: gs stack ready %s\n", r.Bad("warning:"), top, err, top)
	}
	base := strings.TrimRight(rc.Cfg.Server, "/")
	fmt.Fprintf(r.Out(), "sent %s for review from your lane; a maintainer lands it:\n", res.Branch)
	for _, row := range m.Reviews {
		fmt.Fprintf(r.Out(), "  %s/%s/reviews/%s\n", base, repo, row.ReviewID)
	}
	if path, agreed, err := claStanding(ctx, rc, repo, m.Base, top); err == nil && path != "" && !agreed {
		fmt.Fprintf(r.Out(), "%s asks you to agree to its %s before your stack lands; agree on the review page, or read it and agree with gs cla agree:\n  %s/%s/reviews/%s\n",
			repo, path, base, repo, top)
	}
	return nil
}

// claStanding reads repo's CLA on base for the land of review (GET
// .../cla): the file the landing policy names ("" for none) and whether
// the signed-in user agreed to it.
func claStanding(ctx context.Context, rc *reviewclient.Client, repo, base, review string) (string, bool, error) {
	var out struct {
		Path   string `json:"cla"`
		Blob   string `json:"blob"`
		Agreed bool   `json:"agreed"`
	}
	q := url.Values{}
	if base != "" {
		q.Set("base", base)
	}
	if review != "" {
		q.Set("review", review)
	}
	path := "/repos/" + repo + "/cla"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if err := rc.Do(ctx, "GET", path, nil, &out); err != nil {
		return "", false, err
	}
	if out.Blob == "" {
		return "", false, nil
	}
	return out.Path, out.Agreed, nil
}

// laneCommand works with this clone's contributor lane.
func laneCommand() *cli.Command {
	return &cli.Command{
		Name:  "lane",
		Usage: "Work with this clone's contributor lane",
		Commands: []*cli.Command{{
			Name:  "leave",
			Usage: "Push new branches as owner branches again, once you can write the repo; stacks already in your lane stay there",
			Action: func(ctx context.Context, c *cli.Command) error {
				wd, _ := os.Getwd()
				if lane.Contributor(ctx, wd) == "" {
					return fmt.Errorf("this clone pushes owner branches already")
				}
				pinned, err := lane.Leave(ctx, wd, "origin")
				if err != nil {
					return err
				}
				for _, b := range pinned {
					fmt.Printf("%s stays in your lane\n", b)
				}
				fmt.Println("new branches push as owner branches")
				return nil
			},
		}},
	}
}
