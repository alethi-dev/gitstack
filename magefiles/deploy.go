//go:build mage

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// deployRepo is where the deploy workflow (.github/workflows/deploy.yml)
// lives.
const deployRepo = "alethi-dev/gitstack"

const deployUsage = `Deploy a main commit to production (rules in cmd/proddeploy).

Usage: mage deploy [sha] [--rollback] [--skip-config-check]
       mage deploy status

  sha                  commit to deploy (default: main's tip, and a newer tip
                       if main moves on before that one's CI passes)
  --rollback           allow a commit that is not newer than production's
  --skip-config-check  deploy without checking that the build starts with
                       production's variables (only for a build from before
                       the check), and over a production that does not trust
                       its proxy (warns instead)
  status               show the commit production runs and the main commits it lacks

Starts the deploy workflow on GitHub and follows the run until it ends.
Every deploy first runs the target build's gitstack-server check-config
with production's variables and refuses one that would not start. It also
asks production's health check, through the site, whether its own request
came through a proxy production trusts (the Cloudflare origin secret
matched, or GITSTACK_TRUSTED_PROXIES lists it): no refuses the deploy, and
the deployed build is asked again once it serves.`

// deployArgs are the workflow inputs `mage deploy` sends.
type deployArgs struct {
	sha             string
	rollback        bool
	skipConfigCheck bool
}

// parseDeployArgs reads `mage deploy [sha] [--rollback]`. help is true for
// a request for the usage text.
func parseDeployArgs(args []string) (a deployArgs, help bool, err error) {
	for _, arg := range args {
		switch {
		case arg == "-h" || arg == "--help" || arg == "help":
			return a, true, nil
		case arg == "--rollback" || arg == "-rollback":
			a.rollback = true
		case arg == "--skip-config-check" || arg == "-skip-config-check":
			a.skipConfigCheck = true
		case strings.HasPrefix(arg, "-"):
			return a, false, errors.Errorf("unknown flag %q", arg)
		case a.sha != "":
			return a, false, errors.Errorf("one commit at a time: got %q and %q", a.sha, arg)
		default:
			a.sha = arg
		}
	}
	return a, false, nil
}

// workflowArgs is the `gh workflow run` command line for a.
func (a deployArgs) workflowArgs() []string {
	return []string{"workflow", "run", "deploy", "-R", deployRepo, "--ref", "main",
		"-f", "sha=" + a.sha, "-f", "rollback=" + strconv.FormatBool(a.rollback),
		"-f", "skip_config_check=" + strconv.FormatBool(a.skipConfigCheck)}
}

type dispatchedRun struct {
	ID        int64     `json:"databaseId"`
	CreatedAt time.Time `json:"createdAt"`
}

// newestSince is the newest run created at or after since, if any.
func newestSince(runs []dispatchedRun, since time.Time) (int64, bool) {
	var best dispatchedRun
	for _, r := range runs {
		if !r.CreatedAt.Before(since) && r.CreatedAt.After(best.CreatedAt) {
			best = r
		}
	}
	return best.ID, best.ID != 0
}

// deployTarget runs the deploy workflow and follows it.
func deployTarget(ctx context.Context) error {
	if args := GetConfig(ctx).Args; len(args) == 1 && args[0] == "status" {
		return deployStatus(ctx)
	}
	a, help, err := parseDeployArgs(GetConfig(ctx).Args)
	if help {
		return &usageError{text: deployUsage}
	}
	if err != nil {
		return &usageError{text: err.Error() + "\n\n" + deployUsage, code: 2}
	}
	return runDeploy(ctx, a)
}

// runDeploy starts the deploy workflow with a and follows the run until
// it ends.
func runDeploy(ctx context.Context, a deployArgs) error {
	// Runs record GitHub's clock; allow for some skew against ours.
	since := time.Now().Add(-30 * time.Second)
	if err := cmd.Run(ctx, cmd.WithCMD("gh", a.workflowArgs()...)); err != nil {
		return errors.Wrap(err, "gh workflow run deploy")
	}
	// The dispatch returns before the run exists; wait for it to show up.
	var id int64
	for i := 0; i < 30 && id == 0; i++ {
		time.Sleep(2 * time.Second)
		out, err := cmd.Output(ctx, cmd.WithCMD("gh", "run", "list", "-R", deployRepo,
			"--workflow", "deploy.yml", "--event", "workflow_dispatch", "--limit", "5",
			"--json", "databaseId,createdAt"))
		if err != nil {
			continue
		}
		var runs []dispatchedRun
		if json.Unmarshal(out, &runs) == nil {
			id, _ = newestSince(runs, since)
		}
	}
	if id == 0 {
		return errors.Errorf("the deploy run did not appear; see https://github.com/%s/actions/workflows/deploy.yml", deployRepo)
	}
	fmt.Printf("following https://github.com/%s/actions/runs/%d\n", deployRepo, id)
	return cmd.Run(ctx, cmd.WithCMD("gh", "run", "watch", strconv.FormatInt(id, 10),
		"-R", deployRepo, "--exit-status"))
}
