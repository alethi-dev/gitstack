package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/rangeparse"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/review"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/reviewfor"
	"github.com/alethi-dev/gitstack/internal/gs/reviewslist"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/syncop"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/reviewid"
)

func reviewCommand() *cli.Command {
	return &cli.Command{
		Name:  "review",
		Usage: "Manage reviews",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List reviews (default: yours, as author or reviewer)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
					&cli.BoolFlag{Name: "all", Usage: "include merged and abandoned reviews (default lists open only)"},
					&cli.BoolFlag{Name: "mine", Usage: "reviews you authored"},
					&cli.BoolFlag{Name: "reviewing", Usage: "reviews you're a reviewer on"},
					&cli.StringFlag{Name: "branch"},
					&cli.StringFlag{Name: "author", Usage: "author ULID"},
					&cli.StringFlag{Name: "status", Usage: "open|merged|abandoned"},
				},
				Action: reviewsAction,
			},
			{
				Name:      "create",
				Usage:     "Carve a new review out of a range of commits (pushes automatically; --no-push to defer)",
				ArgsUsage: "[range]",
				Flags: append([]cli.Flag{
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "review title"},
					&cli.IntFlag{Name: "last", Usage: "use last N uncovered commits"},
					&cli.StringSliceFlag{Name: "fixes", Usage: "issue this stack fixes, as a reference (I12, #12; a bare number is #12; repeatable); the issue closes when every review on the branch is landed or abandoned"},
					&cli.StringFlag{Name: "base", Usage: "branch the stack lands into (default: the repo's default branch); only for a branch's first review"},
					&cli.BoolFlag{Name: "automerge", Usage: "land the whole stack once every review is approved and CI is green (turns on when the stack is pushed; --automerge=false turns it off)"},
					&cli.BoolFlag{Name: "no-push", Usage: "create the review locally without pushing; push when ready"},
					allowDirtyFlag(),
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				}, descriptionFlags()...),
				MutuallyExclusiveFlags: strategyFlagGroup(),
				Action:                 reviewCreateAction,
			},
			{
				Name:      "show",
				Usage:     "Show review details",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewShowAction,
			},
			{
				Name:      "for",
				Usage:     "Find the review that landed a commit",
				ArgsUsage: "<commit>",
				Description: "Prints the review a commit on the base branch landed through: its id, title,\n" +
					"status and URL. <commit> is a SHA (full or abbreviated) from git log, git blame\n" +
					"or the GitHub mirror, or any revision your clone resolves. Works for every merge\n" +
					"kind, including a commit in the middle of a rebase land. Exits non-zero when the\n" +
					"commit did not land through a review. --json prints the answer as JSON.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewForAction,
			},
			{
				Name:      "diff",
				Usage:     "Show a review patch",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "patchset", Usage: "patchset number"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewDiffAction,
			},
			{
				Name:      "split",
				Usage:     "Split a review at a commit",
				ArgsUsage: "<review-id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "at", Usage: "endpoint to split at (c<n>, sha, HEAD~k)"},
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "title for the new upper review (default: its top commit's subject)"},
					&cli.BoolFlag{Name: "no-push", Usage: "split in the local manifest only; publish it later with gs push"},
					allowDirtyFlag(),
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewSplitAction,
			},
			{
				Name:      "retitle",
				Aliases:   []string{"edit"},
				Usage:     "Change a review's title",
				ArgsUsage: "<review-id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "new review title"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewRetitleAction,
			},
			{
				Name:      "fold",
				Usage:     "Fold two adjacent reviews into one",
				ArgsUsage: "<lower-review-id> <upper-review-id>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "no-push", Usage: "fold in the local manifest only; publish it later with gs push"},
					allowDirtyFlag(),
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewMergeAction,
			},
			{
				Name:      "reorder",
				Usage:     "Reorder reviews in the stack",
				ArgsUsage: "<review-id> <review-id> ...",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewReorderAction,
			},
			{
				Name:      "abandon",
				Usage:     "Abandon a review",
				ArgsUsage: "<review-id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "reason", Usage: "reason for abandoning"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewAbandonAction,
			},
			{
				Name:      "rebase",
				Usage:     "Rebase a review (or the whole stack) onto a branch",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "stack", Usage: "rebase all reviews in the stack"},
					&cli.StringFlag{Name: "onto", Usage: "target branch or full commit id; with --stack a branch also becomes the branch the stack lands into"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewRebaseAction,
			},
			{
				Name:      "ci",
				Usage:     "Run a review's checks, or approve them on a contributor's lane",
				ArgsUsage: "[<review-id>]",
				Description: "Asks the repo's builders for the checks policy.star wants on the review's\n" +
					"stack that were not asked for yet, as Run checks on the review page does, and\n" +
					"prints each check it asked for. Each check runs on the exact commit it tests;\n" +
					"once they pass, gs submit <review-id> lands the stack through it. A draft's\n" +
					"checks start when it is ready. Asking again asks for nothing new.\n\n" +
					"On a contributor's lane, or a pull request from a fork, gs review ci is a\n" +
					"maintainer's approval: the checks run on the review's latest tip and nothing\n" +
					"lands. A new patchset needs a new approval. When the change touches files CI\n" +
					"runs (workflows, pipelines, tool versions), gs lists them and refuses: read\n" +
					"them with gs review diff, then run it again with --allow-ci-changes.\n\n" +
					"--cancel stops the checks running on the review; on a lane it also withdraws\n" +
					"the approval.",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "allow-ci-changes", Usage: "approve a contributor's lane that changes the CI it runs"},
					&cli.StringFlag{Name: "tip", Usage: "with --allow-ci-changes, the tip gs warned you about, when gs could not save it"},
					&cli.BoolFlag{Name: "cancel", Usage: "cancel the checks running on the review (on a lane, withdraws the approval)"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewCIAction,
			},
			{
				Name:      "comments",
				Usage:     "Show comments on a review",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "patchset", Usage: "patchset number (0 means latest)"},
					&cli.BoolFlag{Name: "unresolved", Usage: "show unresolved threads"},
					&cli.StringFlag{Name: "filter", Usage: "filter expression"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewCommentsAction,
			},
			{
				Name:      "comment",
				Usage:     "Open a new comment thread on a review",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "comment body"},
					&cli.StringFlag{Name: "file", Usage: "anchor to a file (relative to repo root)"},
					&cli.StringFlag{Name: "line", Usage: "anchor to a line (N) or range (N:M); requires --file"},
					&cli.StringFlag{Name: "commit", Usage: "commit the line numbers count in, from this clone (default: the patchset's tip; with --side old, the base its diff is drawn against)"},
					&cli.StringFlag{Name: "side", Usage: "side of the diff --line counts on: new (default) or old, to comment on a removed line"},
					&cli.IntFlag{Name: "patchset", Usage: "patchset the line numbers count in (default: latest)"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewCommentAction,
			},
			{
				Name:      "approve",
				Usage:     "Approve a review",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "patchset", Usage: "patchset number"},
					&cli.BoolFlag{Name: "stack", Usage: "approve every review of the stack you can approve, each at its latest patchset"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewLGTMAction,
			},
			{
				Name:      "unapprove",
				Usage:     "Withdraw approval from a review",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "patchset", Usage: "patchset number"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewNoLGTMAction,
			},
			{
				Name:      "request-changes",
				Usage:     "Request changes on the GitHub pull request a review mirrors",
				ArgsUsage: "[<review-id>]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "what needs to change"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewRequestChangesAction,
			},
			{
				Name:      "reply",
				Usage:     "Reply to a review thread",
				ArgsUsage: "<review-id> <thread>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "message body"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewReplyAction,
			},
			{
				Name:      "resolve",
				Usage:     "Resolve a review thread",
				ArgsUsage: "<review-id> <thread>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewResolveAction,
			},
			{
				Name:      "reviewers",
				Usage:     "List or change the reviewers of a review's stack, or of one review (the repo's .gitstack/policy.star can require their LGTM to land with reviewers())",
				ArgsUsage: "<review-id>",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "add", Usage: "reviewer to add: a handle, or a group (owners, or a group() named in policy.star) (repeatable)"},
					&cli.StringSliceFlag{Name: "remove", Usage: "reviewer handle or group to remove (repeatable)"},
					&cli.BoolFlag{Name: "only", Usage: "change only this review, not the rest of its stack"},
					&cli.BoolFlag{Name: "reset", Usage: "drop this review's own additions and removals, so it requests its stack's reviewers again"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: reviewReviewersAction,
			},
		},
	}
}

func reviewsAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo := c.String("repo")
	if repo == "" {
		repo = repoutil.InferRepoFromOrigin(wd)
	}
	if repo == "" {
		return fmt.Errorf("repo name required (--repo or run inside a clone with origin set)")
	}
	_ = syncop.EnsureHydrated(ctx, cfg, repo, wd, os.Stderr)
	opts := reviewslist.Options{
		Repo:       repo,
		All:        c.Bool("all"),
		Mine:       c.Bool("mine"),
		Reviewing:  c.Bool("reviewing"),
		Branch:     c.String("branch"),
		Author:     c.String("author"),
		StatusFlag: c.String("status"),
	}
	// Only --mine/--reviewing need the caller's ULID; the default lists every
	// open review. Best-effort: if /me 401s or errors, the flag degrades to
	// listing everything rather than failing.
	if opts.Mine || opts.Reviewing {
		if me, err := fetchMyULID(ctx, reviewclient.New(cfg)); err == nil {
			opts.Me = me
		}
	}
	return reviewslist.Run(ctx, cfg, opts, newRenderer(c, os.Stdout))
}

// prepareStackBase settles the base of a carve on branch, whose manifest is
// m (nil when absent), before anything is created. flagBase is --base ("" if
// not passed). It returns the pending base the carve consumes, or "" when the
// carve follows the stack's base or trunk; the caller uses it to explain a
// refusal.
//
// A stack's base belongs to the whole stack, so --base only starts one: on a
// branch that already has reviews it must name the base the stack has
// (moving it is gs review rebase --stack --onto). On a branch with no
// reviews the base is --base, else the pending base gs worktree add --base
// recorded. It must be fetchable from origin, and the branch must not be
// built on trunk past the point the base forked (stackbase.CheckBuiltOn). A
// --base is recorded as the pending base, which the carve (and its c<n>
// numbering) measures against; --base <trunk> drops a pending base instead.
func prepareStackBase(ctx context.Context, wd, branch, flagBase string, m *manifest.Manifest) (string, error) {
	if m != nil && m.Branch != branch {
		m = nil // another branch's manifest: this branch has no stack here
	}
	carved := m != nil && len(m.Reviews) > 0
	if flagBase != "" {
		if !manifest.ValidBranchName(flagBase) {
			return "", fmt.Errorf("--base: invalid branch name %q", flagBase)
		}
		if flagBase == branch {
			return "", fmt.Errorf("--base: a stack cannot land into its own branch %q", flagBase)
		}
	}
	if carved {
		if cur := stackbase.ForManifest(ctx, wd, "origin", branch, m); flagBase != "" && cur != flagBase {
			return "", repostate.RecoveryErr(
				fmt.Sprintf("%s already has reviews that land into %s; --base only applies to a branch's first review", branch, cur),
				fmt.Sprintf("gs review rebase --stack --onto %s   (moves the whole stack)", flagBase))
		}
		return "", nil
	}
	trunkBranch := trunk.DefaultBranch(ctx, wd, "origin")
	base, pending := flagBase, ""
	if base == "" {
		base = stackbase.Pending(wd, branch)
		pending = base
	}
	if base == "" {
		return "", nil
	}
	if base == trunkBranch {
		if err := stackbase.ClearPending(wd, branch); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not clear the pending stack base for %s: %s\n", branch, render.Safe(err.Error()))
		}
		return "", nil
	}
	refused := func(err error) error {
		if pending == "" {
			return fmt.Errorf("--base %s: %w", base, err)
		}
		return fmt.Errorf("the stack base %s recorded by gs worktree add --base: %w\nnext: pass --base <branch> to choose another (--base %s for %s)", base, err, trunkBranch, trunkBranch)
	}
	if err := trunk.Fetch(ctx, wd, "origin", base); err != nil {
		return "", refused(fmt.Errorf("cannot fetch it from origin; push the branch first (%v)", err))
	}
	if err := stackbase.CheckBuiltOn(ctx, wd, "HEAD", base, trunkBranch); err != nil {
		return "", refused(err)
	}
	if pending != "" {
		fmt.Fprintf(os.Stderr, "stack base %s (recorded by gs worktree add --base; pass --base %s to land into %s instead)\n", base, trunkBranch, trunkBranch)
		return pending, nil
	}
	return "", stackbase.SetPending(wd, branch, base)
}

// pendingBaseErr adds the base's origin to a carve the server refused while
// consuming a pending base, so the refusal never reads as a trunk problem.
func pendingBaseErr(err error, pending string) error {
	if err == nil || pending == "" {
		return err
	}
	return fmt.Errorf("%w\nthe stack base %s was recorded by gs worktree add --base; pass --base <branch> to choose another", err, pending)
}

// resolveCreateRange resolves the positional range argument for gs review create.
func resolveCreateRange(ctx context.Context, wd string, c *cli.Command) (string, error) {
	expr := c.Args().First()
	return rangeparse.Resolve(ctx, wd, expr, int(c.Int("last")))
}

// translateCreateRangeErr rewrites the bare "uncovered region is empty" sentinel
// into an explanation + recovery: every commit is already in a review, so the
// fix is to make a new commit (or carve the next one with `--review`). All other
// errors pass through unchanged.
func translateCreateRangeErr(err error) error {
	if errors.Is(err, rangeparse.ErrNoUncoveredCommits) {
		return repostate.CodedRecoveryErr("no_uncovered_commits",
			"no commits to review - every commit on this branch is already covered by a review",
			"make a new commit first ('gs commit'), or 'gs commit --review -t \"...\"' to carve the next commit into its own review",
		)
	}
	return err
}

func reviewCreateAction(ctx context.Context, c *cli.Command) error {
	doc := startJSON(c)
	defer doc.done()
	mergeKind, err := strategyFromFlags(c)
	if err != nil {
		return err
	}
	description, err := readDescriptionFlags(c)
	if err != nil {
		return err
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	if err := claimManifestSlot(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	// A checkout that never synced this branch holds no manifest: without
	// the server's stack the carve would cover the whole branch and its push
	// would leave out the open reviews already on it (the server refuses
	// that). Pull the stack down first so the range starts at its top. When
	// the server cannot show the stack, stop before carving or pushing.
	if err := syncop.EnsureHydrated(ctx, cfg, repoName, wd, os.Stderr); err != nil {
		return err
	}
	pendingBase := ""
	if branch, err := manifest.CurrentBranch(ctx, wd); err == nil {
		m, err := manifest.LoadForBranch(wd, branch)
		if err != nil && !errors.Is(err, manifest.ErrNotFound) {
			return err
		}
		if pendingBase, err = prepareStackBase(ctx, wd, branch, c.String("base"), m); err != nil {
			return err
		}
	} else if c.String("base") != "" {
		return err
	}
	rng, err := resolveCreateRange(ctx, wd, c)
	if err != nil {
		return translateCreateRangeErr(err)
	}
	title := c.String("title")
	if title == "" {
		title, err = reviewCreateTitle(ctx, wd, rng)
		if err != nil {
			return err
		}
	}
	autoPush := !c.Bool("no-push")
	_, tip, _ := strings.Cut(rng, "..")
	branch, berr := manifest.CurrentBranch(ctx, wd)
	if autoPush && berr == nil {
		// The server validates the slice SHAs, so the commits must be on it
		// before the create. Only push when they actually aren't — repeated
		// creates on an already-pushed branch skip this. A push is only
		// valid when the manifest is in a pushable state (no mid-carve
		// manifest whose top review sits below the branch tip).
		if needsPrePush(ctx, wd, branch, tip) && manifestPushable(ctx, wd, branch) {
			if _, err := autoPushForCreate(ctx, c, wd, cfg, repoName); err != nil {
				return fmt.Errorf("auto-push before review create: %w", err)
			}
		}
	}
	fixes := c.StringSlice("fixes")
	if berr == nil {
		fixes = withStartedIssues(wd, branch, fixes)
	}
	var created review.CreateResult
	if err := review.Run(ctx, cfg, review.Options{
		RepoName:     repoName,
		Workdir:      wd,
		Create:       true,
		Range:        rng,
		Title:        title,
		MergeKind:    mergeKind,
		Fixes:        fixes,
		SkipPushHint: autoPush,
		Created:      &created,
	}); err != nil {
		return pendingBaseErr(err, pendingBase)
	}
	if berr == nil {
		forgetStartedIssues(wd, branch)
	}
	out := &createdReviewJSON{ReviewID: created.ReviewID, URL: created.URL, Position: created.Position}
	// The review is on the server now, and so is its branch, so the
	// description can be written whether or not this create pushes.
	if description != "" && berr == nil {
		out.Description = applyCreateDescription(ctx, cfg, repoName, branch, description)
	}
	requestCreateAutomerge(ctx, c, reviewclient.New(cfg), wd, repoName)
	if !autoPush {
		noteAutomergeWaiting(ctx, wd)
		out.PushDeferred = true
		return emitJSON(doc, out)
	}
	// Push the updated manifest so the server allocates patchsets — the
	// second push the old flow demanded by hand. The server only accepts a
	// manifest whose top review tip IS the branch tip, so mid-stack carves
	// defer: the create that reaches the branch tip pushes the whole stack.
	if berr == nil {
		if bt, err := branchTipSHA(ctx, wd, branch); err == nil && bt != tip {
			fmt.Printf("push deferred: commits above %s are still uncovered\nnext: gs review create   (the create that reaches the branch tip pushes the stack)\n", tip[:min(12, len(tip))])
			noteAutomergeWaiting(ctx, wd)
			out.PushDeferred = true
			return emitJSON(doc, out)
		}
	}
	res, err := autoPushForCreate(ctx, c, wd, cfg, repoName)
	if err != nil {
		return postCarvePushErr(title, out, err)
	}
	out.Push = pushResultJSON(res)
	return emitJSON(doc, out)
}

// autoPushForCreate runs the same gate-then-push sequence as `gs push` on
// behalf of `gs review create`, and returns what the push reported.
func autoPushForCreate(ctx context.Context, c *cli.Command, wd string, cfg *config.Config, repo string) (*push.Result, error) {
	if err := ensureCleanForPush(ctx, wd, cfg, repo, false, c.Bool("allow-dirty")); err != nil {
		return nil, err
	}
	res, err := push.Push(ctx, push.Opts{Workdir: wd})
	if err != nil {
		return nil, err
	}
	printPushResult(newRenderer(c, os.Stdout), res, false)
	applyPendingAutomerge(ctx, reviewclient.New(cfg), wd, repo)
	return res, nil
}

// manifestPushable reports whether a `gs push` would be accepted right now
// as far as the local manifest is concerned: either there is no manifest
// with reviews, or its branch_tip matches the actual branch tip. The server
// hook rejects anything else, so the auto-push must not attempt it.
func manifestPushable(ctx context.Context, wd, branch string) bool {
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || m == nil || len(m.Reviews) == 0 {
		return true
	}
	bt, err := branchTipSHA(ctx, wd, branch)
	return err == nil && bt == m.BranchTip
}

func branchTipSHA(ctx context.Context, wd, branch string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd,
		"rev-parse", "--verify", "refs/heads/"+branch).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// needsPrePush reports whether tip is missing from branch's origin tracking
// ref — i.e. the server can't have the commits yet. The tracking ref is
// updated by every gs push, so a contained tip means the commits are already
// up and the pre-create push can be skipped.
func needsPrePush(ctx context.Context, wd, branch, tip string) bool {
	if tip == "" {
		return true
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd,
		"rev-parse", "--verify", "--quiet", trunk.StackTracking(ctx, wd, "origin", branch)).Output()
	if err != nil {
		return true
	}
	remote := strings.TrimSpace(string(out))
	if remote == tip {
		return false
	}
	return exec.CommandContext(ctx, "git", "-C", wd,
		"merge-base", "--is-ancestor", tip, remote).Run() != nil
}

// originHasBranch reports whether the origin tracking ref for branch exists —
// i.e. some push or fetch has seen the branch on the server. Absence is the
// server's branch_not_found precondition: a review carve cannot succeed until
// the branch is pushed. Narrower than needsPrePush, which also fires when the
// branch exists but the tip commits are merely newer than the tracking ref.
func originHasBranch(ctx context.Context, wd, branch string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd,
		"rev-parse", "--verify", "--quiet", trunk.StackTracking(ctx, wd, "origin", branch)).Run() == nil
}

func reviewCreateTitle(ctx context.Context, wd, rng string) (string, error) {
	base, tip, ok := strings.Cut(rng, "..")
	if !ok || base == "" || tip == "" {
		return "", fmt.Errorf("review title required (-t)")
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-list", "--count", "--end-of-options", base+".."+tip).Output()
	if err != nil {
		return "", fmt.Errorf("count review commits: %w", err)
	}
	count := strings.TrimSpace(string(out))
	if count == "1" {
		return commitSubject(ctx, wd, tip)
	}
	return valueOrEditor(ctx, wd, "", "title", "-t")
}

func reviewSplitAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs review split <review-id> --at <endpoint>")
	}
	id, err := reviewid.ParseID(c.Args().First())
	if err != nil {
		return err
	}
	var at string
	if atExpr := c.String("at"); atExpr != "" {
		at, err = rangeparse.ResolveEndpoint(ctx, wd, atExpr)
		if err != nil {
			return err
		}
	}
	// Guard against the misleading "cannot split at the tip": the server
	// measures --at against the review's *pushed* tip, so an unpushed local
	// extension above it makes the server reject a split point that isn't the
	// tip. Catch that locally and explain the real cause.
	if err := ensureReviewSplittable(ctx, wd, id, at); err != nil {
		return err
	}
	// Title for the new upper review. Default to the subject of that review's
	// top commit (the review being split keeps its tip there) so the new review
	// isn't carved with an empty title — the only post-split way to set one was
	// abandon-and-recreate. --title overrides.
	title := c.String("title")
	if title == "" {
		if tip := reviewTipFromManifest(wd, id); tip != "" {
			if subj, serr := commitSubject(ctx, wd, tip); serr == nil {
				title = subj
			}
		}
	}
	if err := ensureStackEditPushable(ctx, c, wd, cfg, repoName); err != nil {
		return err
	}
	if err := review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Split:    true,
		ReviewID: id,
		At:       at,
		NewTitle: title,
	}); err != nil {
		return err
	}
	return pushStackEdit(ctx, c, wd, cfg, repoName, "split "+id)
}

// ensureStackEditPushable runs the push gate before a split or fold changes
// anything, so a clone that has drifted from the server is sent to gs sync
// before the server records a review the follow-up push could not publish.
func ensureStackEditPushable(ctx context.Context, c *cli.Command, wd string, cfg *config.Config, repo string) error {
	if c.Bool("no-push") {
		return nil
	}
	return ensureCleanForPush(ctx, wd, cfg, repo, false, c.Bool("allow-dirty"))
}

// pushStackEdit publishes the manifest a split or fold just rewrote, the way
// reorder and create do. The server records the reviews at once, but the
// commits only move between them when the manifest is pushed; left local,
// the edit is one file the next sync must carry and the server's stack page
// does not show it. --no-push keeps the old flow.
func pushStackEdit(ctx context.Context, c *cli.Command, wd string, cfg *config.Config, repo, what string) error {
	if c.Bool("no-push") {
		fmt.Println("next: gs push")
		return nil
	}
	if branch, err := manifest.CurrentBranch(ctx, wd); err == nil && !manifestPushable(ctx, wd, branch) {
		// The server only takes a manifest whose top review tip is the
		// branch tip; commits above the stack must be carved first.
		fmt.Println("push deferred: the branch has commits above the top review\nnext: gs review create   (the create that reaches the branch tip pushes the stack)")
		return nil
	}
	if _, err := autoPushForCreate(ctx, c, wd, cfg, repo); err != nil {
		next := "gs push"
		msg := err.Error()
		var rec *repostate.Recovery
		if errors.As(err, &rec) {
			msg = rec.Msg
			if rec.Next != "" {
				next = rec.Next
			}
		}
		return repostate.RecoveryErr(fmt.Sprintf("%s succeeded, but pushing the stack failed: %s", what, msg), next)
	}
	return nil
}

// ensureReviewSplittable refuses a split when the target review carries local
// commits that haven't been pushed. The split server validates --at against the
// review's *pushed* tip, so with an unpushed local extension sitting above it
// the server reports a misleading "cannot split at the tip" for a point that is
// not the tip. This fully-local check gives the real cause instead. It is
// best-effort: whenever anything is indeterminate it returns nil and lets the
// server decide.
func ensureReviewSplittable(ctx context.Context, wd, reviewID, atSHA string) error {
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return nil
	}
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || m == nil {
		return nil
	}
	tip := ""
	for _, row := range m.Reviews {
		if row.ReviewID == reviewID {
			tip = row.TipSHA
		}
	}
	if tip == "" {
		return nil // review not in the local stack; let the server speak
	}
	// Splitting genuinely at the local tip is correctly "at the tip"; only the
	// misleading case — a split point below the local tip — is worth pre-empting.
	if atSHA == "" || atSHA == tip {
		return nil
	}
	remoteRef := trunk.StackTracking(ctx, wd, "origin", branch)
	if !gitRefExists(ctx, wd, remoteRef) {
		return nil // branch never pushed; the server's own errors apply
	}
	if isAncestor(ctx, wd, tip, remoteRef) {
		return nil // the review's tip is already pushed — server's view matches local
	}
	short := tip
	if len(short) >= 12 {
		short = short[:12]
	}
	return repostate.RecoveryErr(
		fmt.Sprintf("%s has unpushed local commits above its pushed tip (local tip %s)", reviewID, short),
		"gs push   (then re-run gs review split), or split relative to the pushed tip",
	)
}

// gitRefExists reports whether ref resolves to a commit in wd.
func gitRefExists(ctx context.Context, wd, ref string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd,
		"rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() == nil
}

// reviewTipFromManifest returns the manifest tip SHA recorded for reviewID on
// the current branch, or "" when there is no manifest or no such review row.
func reviewTipFromManifest(wd, reviewID string) string {
	m, err := manifest.Load(wd)
	if err != nil || m == nil {
		return ""
	}
	for _, row := range m.Reviews {
		if row.ReviewID == reviewID {
			return row.TipSHA
		}
	}
	return ""
}

func reviewRetitleAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs review retitle <review-id> -t \"<title>\"")
	}
	id, err := reviewid.ParseID(c.Args().First())
	if err != nil {
		return err
	}
	title, err := valueOrEditor(ctx, wd, c.String("title"), "title", "-t")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Retitle:  true,
		ReviewID: id,
		NewTitle: title,
	})
}

func reviewMergeAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 2 {
		return fmt.Errorf("usage: gs review fold <lower-review-id> <upper-review-id>")
	}
	id1, err := reviewid.ParseID(c.Args().Get(0))
	if err != nil {
		return err
	}
	id2, err := reviewid.ParseID(c.Args().Get(1))
	if err != nil {
		return err
	}
	if err := ensureStackEditPushable(ctx, c, wd, cfg, repoName); err != nil {
		return err
	}
	if err := review.Run(ctx, cfg, review.Options{
		RepoName:  repoName,
		Workdir:   wd,
		Merge:     true,
		ReviewID:  id1,
		ReviewID2: id2,
	}); err != nil {
		return err
	}
	return pushStackEdit(ctx, c, wd, cfg, repoName, "fold "+id1+" "+id2)
}

func reviewReorderAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	args := c.Args().Slice()
	ids := make([]string, 0, len(args))
	for _, a := range args {
		id, err := reviewid.ParseID(a)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := review.Run(ctx, cfg, review.Options{
		RepoName:  repoName,
		Workdir:   wd,
		Reorder:   true,
		ReviewIDs: ids,
	}); err != nil {
		return err
	}
	res, err := push.Push(ctx, push.Opts{
		Workdir:      wd,
		ManifestOnly: true,
	})
	if err != nil {
		return fmt.Errorf("review reorder succeeded, but pushing the manifest failed: %w", err)
	}
	printPushResult(newRenderer(c, os.Stdout), res, true)
	return nil
}

func reviewAbandonAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs review abandon <review-id>")
	}
	id, err := reviewid.ParseID(c.Args().First())
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Abandon:  true,
		ReviewID: id,
		Reason:   c.String("reason"),
	})
}

func reviewRebaseAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	var id string
	if c.NArg() > 0 {
		id, err = reviewid.ParseID(c.Args().First())
		if err != nil {
			return err
		}
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Rebase:   true,
		Stack:    c.Bool("stack"),
		ReviewID: id,
		Onto:     c.String("onto"),
	})
}

func reviewCIAction(ctx context.Context, c *cli.Command) error {
	if c.Bool("cancel") && c.Bool("allow-ci-changes") {
		return fmt.Errorf("--cancel and --allow-ci-changes are mutually exclusive")
	}
	if c.Bool("cancel") && c.String("tip") != "" {
		return fmt.Errorf("--cancel and --tip are mutually exclusive")
	}
	if c.String("tip") != "" && !c.Bool("allow-ci-changes") {
		return fmt.Errorf("--tip needs --allow-ci-changes")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review ci [r<n>]")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName:       repoName,
		Workdir:        wd,
		CI:             true,
		CICancel:       c.Bool("cancel"),
		AllowCIChanges: c.Bool("allow-ci-changes"),
		CITip:          c.String("tip"),
		ReviewID:       id,
		Render:         renderOptions(c),
	})
}

func reviewShowAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review show [r<n>]")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Show:     true,
		ReviewID: id,
	})
}

func reviewForAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: gs review for <commit>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	return reviewfor.Run(ctx, cfg, reviewfor.Options{
		Repo:    repoName,
		Rev:     c.Args().First(),
		Workdir: wd,
	}, newRenderer(c, os.Stdout))
}

func reviewDiffAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review diff [r<n>]")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Diff:     true,
		ReviewID: id,
		Patchset: int(c.Int("patchset")),
	})
}

func reviewIDArgOrHead(ctx context.Context, wd string, c *cli.Command, usage string) (string, error) {
	if c.NArg() > 1 {
		return "", fmt.Errorf("usage: %s", usage)
	}
	if c.NArg() == 1 {
		return reviewid.ParseID(c.Args().First())
	}
	id, err := reviewAtHEAD(ctx, wd)
	if err != nil {
		return "", err
	}
	return id, nil
}

func reviewAtHEAD(ctx context.Context, wd string) (string, error) {
	m, err := manifest.Load(wd)
	if err != nil {
		if errors.Is(err, manifest.ErrNotFound) {
			return "", fmt.Errorf("no review at HEAD - pass r<n>")
		}
		return "", err
	}
	if m == nil || len(m.Reviews) == 0 {
		return "", fmt.Errorf("no review at HEAD - pass r<n>")
	}
	head, err := gitHeadSHA(ctx, wd)
	if err != nil {
		return "", err
	}
	prevTip := ""
	for _, row := range m.Reviews {
		if isAncestor(ctx, wd, head, row.TipSHA) {
			if prevTip == "" || !isAncestor(ctx, wd, head, prevTip) || head == row.TipSHA {
				return row.ReviewID, nil
			}
		}
		prevTip = row.TipSHA
	}
	return "", fmt.Errorf("no review at HEAD - pass r<n>")
}

func isAncestor(ctx context.Context, wd, a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return exec.CommandContext(ctx, "git", "-C", wd, "merge-base", "--is-ancestor", "--end-of-options", a, b).Run() == nil
}

// checkReviewOnBranch returns a descriptive error when id (a resolved global
// review id like "R1") is not on the current branch's stack. Review ids are
// global, but `r<n>` reads like a stack position, so `gs review comment r1` can
// silently target an unrelated review R1 on another branch. Callers warn with
// it (gs review comments; positionLikeWarning for the writes), naming the
// branch, its stack, and the review the user most likely meant. It returns nil whenever the review is on the branch or the check can't
// be made (HEAD detached, no manifest, or a manifest written for another
// branch), so non-stack usage is never blocked. When id's number is a stack
// position, the suggestion points at that position.
func checkReviewOnBranch(ctx context.Context, wd, id string) error {
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return nil
	}
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || m == nil || len(m.Reviews) == 0 {
		return nil
	}
	ids := make([]string, len(m.Reviews))
	for i, row := range m.Reviews {
		ids[i] = row.ReviewID
		if row.ReviewID == id {
			return nil
		}
	}
	suggestion := m.Reviews[0].ReviewID
	if n, _ := strconv.Atoi(strings.TrimPrefix(id, "R")); n >= 1 && n <= len(m.Reviews) {
		suggestion = m.Reviews[n-1].ReviewID
	}
	return fmt.Errorf("%s is not on the current branch %s (stack: %s); did you mean %s?",
		id, branch, strings.Join(ids, ", "), suggestion)
}

// positionLikeWarning is checkReviewOnBranch's message when id is off the
// current branch's stack and its number is a position in that stack, so
// `r2` may have meant the stack's second review rather than the repo's R2;
// "" otherwise. Comment, reply and resolve act on any review the caller can
// read, wherever they stand, so this only warns.
func positionLikeWarning(ctx context.Context, wd, id string) string {
	err := checkReviewOnBranch(ctx, wd, id)
	if err == nil {
		return ""
	}
	branch, berr := manifest.CurrentBranch(ctx, wd)
	if berr != nil {
		return ""
	}
	m, merr := manifest.LoadForBranch(wd, branch)
	if merr != nil || m == nil {
		return ""
	}
	if n, _ := strconv.Atoi(strings.TrimPrefix(id, "R")); n < 1 || n > len(m.Reviews) {
		return ""
	}
	return err.Error()
}

// warnPositionLike prints positionLikeWarning's message, if any, to stderr.
func warnPositionLike(ctx context.Context, wd, id string) {
	if w := positionLikeWarning(ctx, wd, id); w != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
}

func expandThreadPrefix(ctx context.Context, cfg *config.Config, repoName, reviewID, prefix string) (string, error) {
	threads, err := fetchReviewThreadRoots(ctx, cfg, repoName, reviewID)
	if err != nil {
		return "", err
	}
	return expandUniquePrefix(prefix, threads, "thread")
}

func reviewCommentAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review comment [r<n>] -m <body>")
	if err != nil {
		return err
	}
	warnPositionLike(ctx, wd, id)
	body, err := valueOrEditor(ctx, wd, c.String("message"), "message", "-m")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName:     repoName,
		Workdir:      wd,
		Comment:      true,
		ReviewID:     id,
		Message:      body,
		Patchset:     int(c.Int("patchset")),
		AnchorFile:   c.String("file"),
		AnchorLine:   c.String("line"),
		AnchorCommit: c.String("commit"),
		AnchorSide:   c.String("side"),
	})
}

func reviewCommentsAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review comments [r<n>]")
	if err != nil {
		return err
	}
	// Read-only: warn rather than refuse, so peeking at an off-branch review's
	// comments still works, but the likely stack-position mistake is surfaced.
	if werr := checkReviewOnBranch(ctx, wd, id); werr != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", werr)
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName:   repoName,
		Workdir:    wd,
		Comments:   true,
		ReviewID:   id,
		Patchset:   int(c.Int("patchset")),
		Filter:     c.String("filter"),
		Unresolved: c.Bool("unresolved"),
	})
}

func reviewLGTMAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review approve [r<n>]")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		LGTM:     true,
		Stack:    c.Bool("stack"),
		ReviewID: id,
		Patchset: int(c.Int("patchset")),
	})
}

func reviewNoLGTMAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review unapprove [r<n>]")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		NoLGTM:   true,
		ReviewID: id,
		Patchset: int(c.Int("patchset")),
	})
}

func reviewRequestChangesAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	id, err := reviewIDArgOrHead(ctx, wd, c, "gs review request-changes [r<n>] -m <what needs to change>")
	if err != nil {
		return err
	}
	body, err := valueOrEditor(ctx, wd, c.String("message"), "message", "-m")
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName:       repoName,
		Workdir:        wd,
		RequestChanges: true,
		ReviewID:       id,
		Message:        body,
	})
}

func reviewReplyAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 2 {
		return fmt.Errorf("usage: gs review reply <review-id> <thread> -m <body>")
	}
	reviewID, err := reviewid.ParseID(c.Args().Get(0))
	if err != nil {
		return err
	}
	warnPositionLike(ctx, wd, reviewID)
	body, err := valueOrEditor(ctx, wd, c.String("message"), "message", "-m")
	if err != nil {
		return err
	}
	threadID, err := expandThreadPrefix(ctx, cfg, repoName, reviewID, c.Args().Get(1))
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Reply:    true,
		ReviewID: reviewID,
		ThreadID: threadID,
		Message:  body,
	})
}

func reviewResolveAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 2 {
		return fmt.Errorf("usage: gs review resolve <review-id> <thread>")
	}
	reviewID, err := reviewid.ParseID(c.Args().Get(0))
	if err != nil {
		return err
	}
	warnPositionLike(ctx, wd, reviewID)
	threadID, err := expandThreadPrefix(ctx, cfg, repoName, reviewID, c.Args().Get(1))
	if err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName: repoName,
		Workdir:  wd,
		Resolve:  true,
		ReviewID: reviewID,
		ThreadID: threadID,
	})
}

func reviewReviewersAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs review reviewers <review-id> [--add who]... [--remove who]... [--only] [--reset]")
	}
	id, err := reviewid.ParseID(c.Args().First())
	if err != nil {
		return err
	}
	adds := c.StringSlice("add")
	removes := c.StringSlice("remove")
	reset := c.Bool("reset")
	if len(adds) == 0 && len(removes) == 0 && !reset {
		if c.Bool("only") {
			return fmt.Errorf("--only goes with --add or --remove")
		}
		return review.Run(ctx, cfg, review.Options{
			RepoName:  repoName,
			Workdir:   wd,
			Reviewers: true,
			ReviewID:  id,
		})
	}
	if reset && (len(adds) > 0 || len(removes) > 0) {
		return fmt.Errorf("--reset goes alone: it puts the review back on its stack's reviewers")
	}
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	// The whole stack by default, as the review page's picker does;
	// --only changes this review alone.
	scope := "stack"
	if c.Bool("only") {
		scope = "review"
	}
	if reset {
		return review.Run(ctx, cfg, review.Options{
			RepoName: repoName, Workdir: wd, ResetReviewers: true, ReviewID: id,
		})
	}
	for _, reviewer := range adds {
		if err := review.Run(ctx, cfg, review.Options{
			RepoName:      repoName,
			Workdir:       wd,
			AddReviewer:   true,
			ReviewID:      id,
			Reviewer:      reviewer,
			ReviewerScope: scope,
		}); err != nil {
			return err
		}
	}
	for _, reviewer := range removes {
		if err := review.Run(ctx, cfg, review.Options{
			RepoName:      repoName,
			Workdir:       wd,
			RemoveReview:  true,
			ReviewID:      id,
			Reviewer:      reviewer,
			ReviewerScope: scope,
		}); err != nil {
			return err
		}
	}
	return nil
}
