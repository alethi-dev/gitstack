// Package reporestore implements `gs repo restore`, a disaster-recovery path
// that re-anchors the server's protected base branch from a healthy clone.
package reporestore

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type Options struct {
	Repo    string
	Workdir string
	Branch  string
	BaseRef string
	Remote  string
	Out     io.Writer
}

func Run(ctx context.Context, cfg *config.Config, opts Options) error {
	if opts.Workdir == "" {
		return fmt.Errorf("workdir required")
	}
	if opts.Repo == "" {
		return fmt.Errorf("repo required")
	}
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	if opts.BaseRef == "" {
		opts.BaseRef = "main"
	}
	branch := opts.Branch
	if branch == "" {
		var err error
		branch, err = currentBranch(ctx, opts.Workdir)
		if err != nil {
			return err
		}
	}
	m, err := manifest.LoadForBranch(opts.Workdir, branch)
	if err != nil {
		return err
	}
	if len(m.Reviews) == 0 {
		return fmt.Errorf("restore needs a local stack manifest with at least one review")
	}
	baseSHA, err := stackBase(ctx, opts.Workdir, opts.BaseRef, m.Reviews[0].TipSHA)
	if err != nil {
		return err
	}
	tempRef := "refs/heads/gitstack-restore/" + fmt.Sprint(time.Now().UnixNano())
	if err := gitPushRef(ctx, opts.Workdir, opts.Remote, baseSHA+":"+tempRef); err != nil {
		return fmt.Errorf("push restore base object: %w", err)
	}
	defer func() {
		_ = gitPushRef(context.Background(), opts.Workdir, opts.Remote, ":"+tempRef)
	}()

	var resp struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	client := reviewclient.New(cfg)
	// review_floor raises the server's review counter past the stack's
	// numbers, so its push is accepted in a repo made again (a manifest
	// may name only review numbers the repo handed out).
	if err := client.Do(ctx, "POST", "/repos/"+opts.Repo+"/restore/main", map[string]any{
		"sha":          baseSHA,
		"review_floor": highestReview(m),
	}, &resp); err != nil {
		return err
	}
	_ = manifest.RemovePendingForce(opts.Workdir, branch)
	res, err := push.Push(ctx, push.Opts{
		Workdir: opts.Workdir,
		Remote:  opts.Remote,
	})
	if err != nil {
		return err
	}
	if opts.Out != nil {
		short := baseSHA
		if len(short) > 12 {
			short = short[:12]
		}
		fmt.Fprintf(opts.Out, "restored main to %s\n", short)
		if len(res.Patchsets) == 0 {
			if res.UpToDate {
				fmt.Fprintf(opts.Out, "branch %s already published\n", res.Branch)
			} else {
				fmt.Fprintf(opts.Out, "published branch %s\n", res.Branch)
			}
		} else {
			fmt.Fprintf(opts.Out, "published %d patchset(s)\n", len(res.Patchsets))
		}
	}
	return nil
}

// highestReview is the highest review number m names (R<n>), 0 for none.
func highestReview(m *manifest.Manifest) int {
	top := 0
	for _, row := range m.Reviews {
		var n int
		if _, err := fmt.Sscanf(row.ReviewID, "R%d", &n); err == nil && n > top {
			top = n
		}
	}
	return top
}

func currentBranch(ctx context.Context, wd string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("not on a branch")
	}
	return strings.TrimSpace(string(out)), nil
}

func stackBase(ctx context.Context, wd, baseRef, firstReviewTip string) (string, error) {
	base, err := revParseCommit(ctx, wd, baseRef)
	if err != nil {
		return "", fmt.Errorf("resolve base %s: %w", baseRef, err)
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "merge-base", firstReviewTip, base).Output()
	if err != nil {
		return "", fmt.Errorf("cannot find merge-base between first review and %s", baseRef)
	}
	baseSHA := strings.TrimSpace(string(out))
	if baseSHA == "" {
		return "", fmt.Errorf("empty restore base")
	}
	return baseSHA, nil
}

func revParseCommit(ctx context.Context, wd, rev string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", rev+"^{commit}").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitPushRef(ctx context.Context, wd, remote, refspec string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "push", "-q", remote, refspec).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git push %s: %w\n%s", refspec, err, out)
	}
	return nil
}
