package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/cleanup"
	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/review"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/syncop"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/reviewid"
)

func commitCommand() *cli.Command {
	return &cli.Command{
		Name:  "commit",
		Usage: "Create a commit. Extends the topmost review at the top of the stack; inserts mid-stack when you're at a lower review.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "commit message"},
			&cli.BoolFlag{Name: "all", Aliases: []string{"a"}, Usage: "stage tracked modifications before committing"},
			&cli.BoolFlag{Name: "amend", Usage: "alias for gs amend"},
			&cli.BoolFlag{Name: "no-edit", Usage: "reuse the prior message with --amend"},
			&cli.BoolFlag{Name: "review", Usage: "after committing, carve a new single-commit review"},
			&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "new review title (with --review)"},
			&cli.StringSliceFlag{Name: "fixes", Usage: "issue this stack fixes, as a reference (I12, #12; a bare number is #12; repeatable, with --review); the issue closes when every review on the branch is landed or abandoned"},
			&cli.StringFlag{Name: "base", Usage: "branch the stack lands into (with --review, on a branch's first review; default: the repo's default branch)"},
			&cli.BoolFlag{Name: "automerge", Usage: "with --review: land the whole stack once every review is approved and CI is green (turns on when the stack is pushed; --automerge=false turns it off)"},
			&cli.StringSliceFlag{Name: "resolves", Usage: "thread id/prefix (repeatable) to mark resolved on next push"},
			&cli.BoolFlag{Name: "continue", Usage: "resume after a rebase conflict"},
			&cli.BoolFlag{Name: "abort", Usage: "discard the in-flight commit"},
			noVerifyFlag(),
			allowDirtyFlag(),
			&cli.StringFlag{Name: "description", Usage: "with --review: stack description (Markdown), set only when the stack has none yet"},
			&cli.StringFlag{Name: "description-file", Usage: "with --review: read the stack description from a file (- for stdin)"},
		},
		MutuallyExclusiveFlags: strategyFlagGroup(),
		Action:                 commitAction,
	}
}

func amendCommand() *cli.Command {
	return &cli.Command{
		Name:  "amend",
		Usage: "Amend HEAD's commit. Stays put when you're at the top of the stack; rebases downstream when mid-stack.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "new commit message"},
			&cli.BoolFlag{Name: "no-edit", Usage: "reuse the prior commit message"},
			// git's --reset-author, which gs amend does already: the amended
			// commit is authored as the user's git identity. Accepted so the
			// CLA refusal's remedy reads as it would in git.
			&cli.BoolFlag{Name: "reset-author", Usage: "author the amended commit as your git user.name and user.email, as gs amend always does"},
			&cli.BoolFlag{Name: "continue", Usage: "resume after a rebase conflict"},
			&cli.BoolFlag{Name: "abort", Usage: "discard the in-flight amend"},
			&cli.StringSliceFlag{Name: "resolves", Usage: "thread id/prefix (repeatable) to mark resolved on next push"},
			noVerifyFlag(),
		},
		Action: amendAction,
	}
}

func pushCommand() *cli.Command {
	return &cli.Command{
		Name:  "push",
		Usage: "Push the branch + manifest atomically",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "force", Usage: "force-with-lease the branch (rarely needed)"},
			&cli.BoolFlag{Name: "manifest-only", Usage: "push only the manifest ref (plumbing)", Hidden: true},
			&cli.BoolFlag{Name: "wait", Usage: "wait for provisional verdicts to settle (at most 10 minutes)"},
			allowDirtyFlag(),
			// Tags go through gs tag; these only say so.
			&cli.BoolFlag{Name: "tags", Hidden: true},
			&cli.BoolFlag{Name: "follow-tags", Hidden: true},
		},
		Action: pushAction,
	}
}

// allowDirtyFlag lifts the push gate's dirty-tree refusal for every
// verb that pushes. The push only ever sends commits, so uncommitted and
// untracked files stay local either way; the gate exists to catch a
// forgotten commit, and this flag says the leftovers are deliberate.
func allowDirtyFlag() cli.Flag {
	return &cli.BoolFlag{Name: "allow-dirty", Usage: "push even when the tree has uncommitted or untracked changes; they stay local and are not pushed"}
}

func syncCommand() *cli.Command {
	return &cli.Command{
		Name:  "sync",
		Usage: "Bring the stack current: reconcile the manifest, then rebase onto a moved base",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "manifest-only", Usage: "reconcile the manifest only; never rebase the stack"},
			&cli.BoolFlag{Name: "discard-local-edits", Usage: "adopt the server's stack even when that drops a local split, fold, or reorder the server never saw"},
			&cli.BoolFlag{Name: "take-remote", Usage: "take the server's stack over local commits you never pushed (the stack changed on the server, or a maintainer edited your lane); they are kept under refs/gitstack/backup/<branch>/ for gs pick"},
			&cli.BoolFlag{Name: "continue", Usage: "resume a sync paused on a rebase conflict"},
			&cli.BoolFlag{Name: "abort", Usage: "discard a paused sync and restore the stack"},
		},
		Action: syncAction,
	}
}

func syncAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if c.Bool("continue") && c.Bool("abort") {
		return fmt.Errorf("--continue and --abort are mutually exclusive")
	}
	switch {
	case c.Bool("abort"):
		return syncop.Abort(ctx, wd, os.Stdout)
	case c.Bool("continue"):
		return syncop.Continue(ctx, wd, os.Stdout)
	}
	if err := repostate.BisectRefusal(wd); err != nil {
		return err
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return fmt.Errorf("could not infer repo from origin")
	}
	return syncop.Run(ctx, cfg, repo, wd, os.Stdout, syncop.Opts{
		ManifestOnly:      c.Bool("manifest-only"),
		DiscardLocalEdits: c.Bool("discard-local-edits"),
		TakeRemote:        c.Bool("take-remote"),
	})
}

func submitCommand() *cli.Command {
	return &cli.Command{
		Name:      "submit",
		Usage:     "Submit the bottom review by default, or an explicit tested stack boundary (approvals and checks follow the repo's .gitstack/policy.star)",
		ArgsUsage: "[<review-id>]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "stack", Usage: "submit all reviews in the stack"},
			&cli.BoolFlag{Name: "skip-checks", Usage: "emergency override for repository owners and site admins"},
			&cli.BoolFlag{Name: "no-wait", Usage: "return at once when the land waits on required checks, instead of waiting and landing once they pass"},
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "squash commit message for the review you submit (not for rebase or whole-stack lands)"},
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
		},
		MutuallyExclusiveFlags: strategyFlagGroup(),
		Action:                 reviewSubmitAction,
	}
}

func cleanupCommand() *cli.Command {
	return &cli.Command{
		Name:      "cleanup",
		Usage:     "Clean up a fully landed branch (default: the current branch; a named branch is cleaned from anywhere)",
		ArgsUsage: "[<branch>]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
			&cli.StringFlag{Name: "remote", Usage: "remote name", Value: "origin"},
			&cli.StringFlag{Name: "base", Usage: "base branch to return to (default: remote HEAD or main)"},
			&cli.BoolFlag{Name: "dry-run", Usage: "report whether the branch is fully landed (exit 0) and what cleanup would delete - including a remote it would keep for lack of server review state - without deleting anything; squash-aware, unlike `git branch --merged`"},
			&cli.BoolFlag{Name: "keep-remote", Usage: "keep the remote branch even when it is safe to delete"},
			&cli.BoolFlag{Name: "force-base", Usage: "reset a diverged base branch to origin even when gs cannot confirm its unique commits are landed"},
			&cli.BoolFlag{Name: "discard-unlanded", Usage: "force-delete a named LOCAL junk branch even when its content is not landed (prints what it discards; never touches the remote)"},
			&cli.BoolFlag{Name: "force", Usage: "delete the REMOTE branch even when the server reports zero reviews for it (does not override an open review or an unreachable server check)"},
		},
		Action: cleanupAction,
	}
}

func commitAction(ctx context.Context, c *cli.Command) error {
	mergeKind, err := strategyFromFlags(c)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if c.Bool("amend") {
		if c.Bool("review") {
			return fmt.Errorf("gs commit --amend cannot be combined with --review")
		}
		return amendAction(ctx, c)
	}
	doc := startJSON(c)
	defer doc.done()
	if c.Bool("abort") || c.Bool("continue") {
		if err := refusePausedPick(wd); err != nil {
			return err
		}
	}
	if c.Bool("abort") {
		if err := commitop.Abort(ctx, wd); err != nil {
			return err
		}
		return emitJSON(doc, map[string]bool{"aborted": true})
	}
	if c.Bool("continue") {
		res, err := commitop.Continue(ctx, wd)
		if err != nil {
			return err
		}
		printEmptied(newRenderer(c, os.Stdout), res)
		return emitJSON(doc, commitResultJSON(res))
	}
	// --review and --resolves talk to the server after the commit is
	// made: refuse a server below the floor before writing anything.
	if c.Bool("review") || len(c.StringSlice("resolves")) > 0 {
		if err := requireServer(ctx); err != nil {
			return err
		}
	}
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	if err := claimManifestSlot(ctx, wd); err != nil {
		return err
	}
	if c.Bool("all") {
		if err := stageTracked(ctx, wd); err != nil {
			return err
		}
	}
	msg, err := valueOrEditor(ctx, wd, c.String("message"), "message", "-m")
	if err != nil {
		return err
	}
	resolves, err := expandResolvePrefixes(ctx, wd, c.StringSlice("resolves"))
	if err != nil {
		return err
	}

	newReview := c.Bool("review")
	title := c.String("title")
	fixes := c.StringSlice("fixes")
	if len(fixes) > 0 && !newReview {
		return fmt.Errorf("gs commit --fixes requires --review (the link is declared when a review is carved)")
	}
	if c.String("base") != "" && !newReview {
		return fmt.Errorf("gs commit --base requires --review (the base is set when a stack's first review is carved)")
	}
	if c.IsSet("automerge") && !newReview {
		return fmt.Errorf("gs commit --automerge requires --review (use gs stack automerge on|off for an existing stack)")
	}
	if (c.IsSet("description") || c.IsSet("description-file")) && !newReview {
		return fmt.Errorf("gs commit --description requires --review (use gs stack describe for an existing stack)")
	}
	description, err := readDescriptionFlags(c)
	if err != nil {
		return err
	}
	// Reject a malformed --fixes here, before commitop.Commit runs: this is
	// checkable from argv alone, and failing later (inside review create)
	// would strand the user in the carve-failed recovery flow — after the
	// commit was made, the top review's tip rewound, and a possible
	// auto-push — for a flag typo.
	for _, ref := range fixes {
		if !manifest.ValidRef(manifest.NormalizeRef(ref)) {
			return fmt.Errorf("gs commit: --fixes wants an issue reference such as I12 or #12, got %q", ref)
		}
	}

	// Capture the pre-commit top-of-stack tip so we can carve a new review
	// out of the just-made commit. If there are no reviews yet, the pre-tip
	// is current HEAD.
	var preTip, topReviewID, pendingBase string
	if newReview {
		// A checkout that never synced this branch holds no manifest, so the
		// carve would start a fresh stack and its push would leave out the
		// server's open reviews (the server refuses that). Pull the stack
		// down first so the new review goes on top of it. When the server
		// cannot show the stack, stop before committing anything.
		if err := hydrateBeforeCarve(ctx, wd); err != nil {
			return err
		}
		m, err := manifest.Load(wd)
		if err != nil && !errors.Is(err, manifest.ErrNotFound) {
			return err
		}
		// Settle the stack base before committing, so a refusal changes
		// nothing.
		if branch, berr := manifest.CurrentBranch(ctx, wd); berr == nil {
			if pendingBase, err = prepareStackBase(ctx, wd, branch, c.String("base"), m); err != nil {
				return err
			}
		} else if c.String("base") != "" {
			return berr
		}
		if m != nil && len(m.Reviews) > 0 {
			topReviewID = m.Reviews[len(m.Reviews)-1].ReviewID
			preTip = m.Reviews[len(m.Reviews)-1].TipSHA
		} else {
			// A stack's first review needs a base to sit on; on a repo
			// whose default branch is still empty, say so before committing.
			if err := stackbase.CheckSeeded(ctx, wd, "origin"); err != nil {
				return err
			}
			out, gerr := gitHeadSHA(ctx, wd)
			if gerr != nil {
				return gerr
			}
			preTip = out
		}
	}

	res, err := commitop.Commit(ctx, commitop.Opts{
		Workdir:   wd,
		Message:   msg,
		Resolves:  resolves,
		NewReview: newReview,
		Title:     title,
		MergeKind: mergeKind,
		Hooks:     hookMode(c),
	})
	if err != nil {
		if errors.Is(err, commitop.ErrHeadNotInSlice) {
			return repostate.CodedRecoveryErr("not_in_review",
				"you're not inside a review",
				"gs top   (or 'gs review create' to start a new one)",
			)
		}
		if errors.Is(err, commitop.ErrRebaseConflict) {
			return repostate.CodedRecoveryErr("rebase_conflict",
				"rebase paused on conflict",
				"resolve conflicts, stage them with 'gs add <files>', then 'gs commit --continue' (or '--abort' to discard)",
			)
		}
		var bme *manifest.BranchMismatchError
		if errors.As(err, &bme) {
			return foreignManifestErr(bme.Manifest, bme.Current)
		}
		return err
	}
	if !newReview {
		r := newRenderer(c, os.Stdout)
		printWriteConfirm(r, "committed", res.NewSHA, "")
		// A plain top-of-stack commit silently joins the topmost review. Say so,
		// and point at the way to start a separate review instead — otherwise a
		// follow-up `gs review create` baffles the user with "uncovered region is
		// empty" right after they committed.
		if note := extendedReviewNote(res); note != "" {
			fmt.Fprintln(r.Out(), note)
		}
		printEmptied(r, res)
		return emitJSON(doc, commitResultJSON(res))
	}

	// --review: the commit just extended the topmost review. Rewind that
	// review's tip in the local manifest, then call review --create to carve
	// the just-made commit into a fresh review above it.
	if topReviewID != "" && res.ReviewID != "" && res.ReviewID != topReviewID {
		return fmt.Errorf("gs commit --review only works at the top of the stack; commit landed in %s but top is %s. Use `gs review create` or `gs review split` for mid-stack reshaping", res.ReviewID, topReviewID)
	}
	if topReviewID != "" {
		m, err := manifest.Load(wd)
		if err != nil {
			return fmt.Errorf("gs commit --review: %w", err)
		}
		for i := range m.Reviews {
			if m.Reviews[i].ReviewID == topReviewID {
				m.Reviews[i].TipSHA = preTip
			}
		}
		// Preserve manifest invariant (last review tip == branch tip) during the
		// rewind. review --create below moves both forward to res.NewSHA when it
		// appends the new review.
		m.BranchTip = preTip
		if err := manifest.Save(wd, m); err != nil {
			return fmt.Errorf("gs commit --review: %w", err)
		}
	}
	if title == "" {
		title, err = commitSubject(ctx, wd, res.NewSHA)
		if err != nil {
			return err
		}
	}

	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	repoName := repoutil.InferRepoFromOrigin(wd)
	if repoName == "" {
		return fmt.Errorf("could not infer repo from origin")
	}
	branch, berr := manifest.CurrentBranch(ctx, wd)
	// Pre-push a never-pushed branch before the carve: the server
	// rejects the carve with branch_not_found until the branch exists there.
	// Deliberately narrower than review create's needsPrePush gate — that is
	// true after every fresh commit, and the push gate refuses dirty trees,
	// which would break the partial-staging workflow on branches origin already
	// knows (a carve there works without a push). Also never push a mid-carve
	// manifest (the rewind above makes branch_tip lag the real tip, which the
	// server would reject).
	if berr == nil && !originHasBranch(ctx, wd, branch) && manifestPushable(ctx, wd, branch) {
		if _, err := autoPushForCreate(ctx, c, wd, cfg, repoName); err != nil {
			return carveFailedErr(res.NewSHA, title, fixes, automergeFlagArg(c), fmt.Errorf("auto-push before review create: %w", err))
		}
	}
	// Parity with bare `gs review create`: run the post-carve push
	// too, so the server allocates patchset 1 immediately instead of leaving a
	// manual `gs push` afterward. Skip it when the tree still carries
	// uncommitted user changes — the push gate refuses those, and `gs commit --review`
	// deliberately supports committing one staged slice while other files stay
	// dirty (partial staging); the carve keeps its `next: gs push` hint in that
	// case, unless --allow-dirty says the leftovers are deliberate.
	// Unlike review create there is no mid-stack "push deferred" case: a
	// commit --review carve always reaches the branch tip (it only ever carves
	// the top commit), so the manifest is pushable straight after the carve.
	dirty, derr := manifest.HasUserChanges(ctx, wd)
	postPush := berr == nil && derr == nil && (!dirty || c.Bool("allow-dirty"))
	if berr == nil {
		fixes = withStartedIssues(wd, branch, fixes)
	}
	var created review.CreateResult
	if err := review.Run(ctx, cfg, review.Options{
		RepoName:     repoName,
		Workdir:      wd,
		Create:       true,
		Range:        preTip + ".." + res.NewSHA,
		Title:        title,
		MergeKind:    mergeKind,
		Fixes:        fixes,
		SkipPushHint: postPush,
		Created:      &created,
	}); err != nil {
		return carveFailedErr(res.NewSHA, title, fixes, automergeFlagArg(c), pendingBaseErr(err, pendingBase))
	}
	if berr == nil {
		forgetStartedIssues(wd, branch)
	}
	out := commitResultJSON(res)
	out.ReviewID = created.ReviewID
	out.createdReviewJSON = &createdReviewJSON{ReviewID: created.ReviewID, URL: created.URL, Position: created.Position}
	if description != "" && berr == nil {
		out.Description = applyCreateDescription(ctx, cfg, repoName, branch, description)
	}
	requestCreateAutomerge(ctx, c, reviewclient.New(cfg), wd, repoName)
	if !postPush {
		noteAutomergeWaiting(ctx, wd)
		out.PushDeferred = true
		return emitJSON(doc, out)
	}
	pushed, err := autoPushForCreate(ctx, c, wd, cfg, repoName)
	if err != nil {
		return postCarvePushErr(title, out.createdReviewJSON, err)
	}
	out.Push = pushResultJSON(pushed)
	return emitJSON(doc, out)
}

// commitResultJSON is the --json document for a commit or amend: the new
// commit and the review it joined.
func commitResultJSON(res *commitop.Result) *commitJSON {
	if res == nil {
		return &commitJSON{}
	}
	return &commitJSON{SHA: res.NewSHA, ReviewID: res.ReviewID, Rebased: res.Rebased, Emptied: res.Emptied}
}

// postCarvePushErr wraps a failed post-carve push — the push that allocates
// patchset 1 once the review is already carved. Unlike carveFailedErr, the
// carve here has succeeded (the review is on the server and in the manifest),
// so the recovery is a plain `gs push`, never a re-carve: `gs review create`
// would dead-end at "no commits to review" because the commit is now covered.
// Errors that already carry their own recovery hint (e.g. a manifest
// divergence pointing at `gs sync`) keep their code and hint, so we never
// stack a second, contradictory `next:` line on top of theirs; only the
// message gains the fact that the review was created. Either way the error
// carries the created review, so the --json envelope names it.
func postCarvePushErr(title string, created *createdReviewJSON, err error) error {
	var review any // stays a nil interface without a review, so the envelope omits it
	if created != nil {
		review = &createdReviewJSON{ReviewID: created.ReviewID, URL: created.URL, Position: created.Position}
	}
	var rec *repostate.Recovery
	if errors.As(err, &rec) && rec.Next != "" {
		return &clierr.WithReview{Review: review, Err: &repostate.Recovery{
			Code: rec.Code,
			Next: rec.Next,
			Msg:  fmt.Sprintf("the review %q was created, but pushing it failed: %s", title, rec.Msg),
		}}
	}
	return &clierr.WithReview{Review: review, Err: repostate.RecoveryErr(
		fmt.Sprintf("the review %q was created, but pushing it failed: %v", title, err),
		"gs push",
	)}
}

// carveFailedErr wraps a `gs commit --review` carve failure. By this point
// the commit itself succeeded, so the working tree is fine — say so, and
// point at the standalone recovery: bare `gs review create` re-runs the same
// push-then-carve sequence over the uncovered commit. Any --fixes flags are
// threaded into the hinted command so following the recovery keeps the issue
// link, and the --automerge flag (pre-rendered by automergeFlagArg) likewise.
// Errors that already carry a recovery hint pass through untouched.
func carveFailedErr(sha, title string, fixes []string, automergeArg string, err error) error {
	var rec *repostate.Recovery
	if errors.As(err, &rec) && rec.Next != "" {
		return err
	}
	cmd := fmt.Sprintf("gs review create -t %q", title)
	for _, ref := range fixes {
		cmd += " --fixes " + shellQuoteRef(ref)
	}
	cmd += automergeArg
	msg := fmt.Sprintf("gs commit --review: commit %s was created, but carving the review failed: %v", sha[:min(12, len(sha))], err)
	// An archived repo refuses the carve until an owner unarchives it, so
	// retrying first would only meet the same refusal.
	if clierr.Code(err) == reviewclient.CodeRepoArchived {
		return &repostate.Recovery{
			Code: reviewclient.CodeRepoArchived,
			Msg:  msg,
			Next: "gs repo unarchive   (repo owners; the commit is safe), then " + cmd,
		}
	}
	return repostate.RecoveryErr(msg, cmd+"   (the commit is safe; this pushes the branch and carves it)")
}

// extendedReviewNote returns the one-line hint to print after a plain
// `gs commit` that extended an existing top-of-stack review, or "" when the
// commit joined no review: there are no reviews yet, the commit landed in the
// uncovered region above the top review (ReviewID==""), or it was a mid-stack
// insert (WasAttached==false), none of which extend the top review.
func extendedReviewNote(res *commitop.Result) string {
	if res == nil || !res.WasAttached || res.ReviewID == "" {
		return ""
	}
	return fmt.Sprintf("extended %s; use 'gs commit --review -t \"<title>\"' to start a new review on top instead", res.ReviewID)
}

func amendAction(ctx context.Context, c *cli.Command) error {
	doc := startJSON(c)
	defer doc.done()
	wd, _ := os.Getwd()
	if c.Bool("abort") || c.Bool("continue") {
		if err := refusePausedPick(wd); err != nil {
			return err
		}
	}
	if c.Bool("abort") {
		if err := commitop.Abort(ctx, wd); err != nil {
			return err
		}
		return emitJSON(doc, map[string]bool{"aborted": true})
	}
	if c.Bool("continue") {
		res, err := commitop.Continue(ctx, wd)
		if err != nil {
			return err
		}
		printEmptied(newRenderer(c, os.Stdout), res)
		return emitJSON(doc, commitResultJSON(res))
	}
	if len(c.StringSlice("resolves")) > 0 {
		if err := requireServer(ctx); err != nil {
			return err
		}
	}
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	if err := claimManifestSlot(ctx, wd); err != nil {
		return err
	}
	msg := c.String("message")
	if !c.Bool("no-edit") {
		var err error
		msg, err = valueOrEditor(ctx, wd, msg, "message", "-m")
		if err != nil {
			return err
		}
	}
	resolves, err := expandResolvePrefixes(ctx, wd, c.StringSlice("resolves"))
	if err != nil {
		return err
	}
	res, err := commitop.Amend(ctx, commitop.Opts{
		Workdir:  wd,
		Message:  msg,
		NoEdit:   c.Bool("no-edit"),
		Resolves: resolves,
		Hooks:    hookMode(c),
	})
	if err != nil {
		if errors.Is(err, commitop.ErrRebaseConflict) {
			return repostate.CodedRecoveryErr("rebase_conflict",
				"rebase paused on conflict",
				"resolve conflicts, stage them with 'gs add <files>', then 'gs amend --continue' (or '--abort' to discard)",
			)
		}
		var bme *manifest.BranchMismatchError
		if errors.As(err, &bme) {
			return foreignManifestErr(bme.Manifest, bme.Current)
		}
		return err
	}
	r := newRenderer(c, os.Stdout)
	printWriteConfirm(r, "amended", res.NewSHA, "")
	printEmptied(r, res)
	return emitJSON(doc, commitResultJSON(res))
}

// printEmptied names each review the edit left changing nothing (all of
// its changes are now in the reviews below) and how to retire it. The
// review keeps an empty commit until then, so every review keeps its own
// tip.
func printEmptied(r *render.Renderer, res *commitop.Result) {
	if res == nil {
		return
	}
	for _, id := range res.Emptied {
		fmt.Fprintf(r.Out(), "%s now changes nothing: the reviews below it hold all of its changes\nnext: gs push, then gs review abandon %s\n", id, id)
	}
}

// displayKind maps the server's patchset kind to user-facing wording. The
// server's strings are git-flavored (force_push, fast_forward, rebase); these
// are the only place the wire vocabulary leaks to the user, so translate at
// the CLI print layer.
func displayKind(k string) string {
	switch k {
	case "fast_forward":
		return "extended"
	case "force_push":
		return "revised"
	case "rebase":
		return "rebased"
	default:
		return render.SafeLine(k)
	}
}

func pushAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if err := refusePushTags(ctx, c, wd); err != nil {
		return err
	}
	doc := startJSON(c)
	defer doc.done()
	cfg, cerr := loadConfig(ctx)
	// A config error reads as "not signed in" below and the push goes
	// over git anyway; a server below the floor is refused either way.
	if err := requireServerFor(ctx, cfg); err != nil {
		return err
	}
	repo := repoutil.InferRepoFromOrigin(wd)
	force := c.Bool("force")
	allowDirty := c.Bool("allow-dirty")
	if cerr == nil && repo != "" {
		if err := ensureCleanForPush(ctx, wd, cfg, repo, force, allowDirty); err != nil {
			return err
		}
	} else {
		// Fall back to the local-only check when we don't have enough config
		// to ask the server (e.g., not logged in). gs push will fail anyway,
		// but we still want the basic gate (InFlight / WrongPosition).
		if err := ensureCleanGate(ctx, wd, force); err != nil {
			return err
		}
		if !allowDirty {
			if err := ensureNoUserChangesForPush(ctx, wd); err != nil {
				return err
			}
		}
	}
	if err := claimManifestSlot(ctx, wd); err != nil {
		return err
	}
	res, err := push.Push(ctx, push.Opts{
		Workdir:      wd,
		Force:        force,
		ManifestOnly: c.Bool("manifest-only"),
	})
	if err != nil {
		return err
	}
	out := newRenderer(c, os.Stdout)
	printPushResult(out, res, c.Bool("manifest-only"))
	if cerr == nil && repo != "" {
		client := reviewclient.New(cfg)
		applyPendingAutomerge(ctx, client, wd, repo)
		if !c.Bool("manifest-only") && !res.NoManifest {
			// Each review's verdict, in the web's words; the push does not
			// wait for checks unless asked to.
			fetch := func(ctx context.Context) ([]reviewclient.ReviewSummary, error) {
				bm, err := reviewclient.FetchBranchWithSignals(ctx, client, repo, res.Branch)
				if err != nil {
					return nil, err
				}
				return bm.Reviews, nil
			}
			if err := reportVerdicts(ctx, out, out.Out(), fetch, c.Bool("wait")); err != nil {
				return err
			}
		}
	}
	return emitJSON(doc, pushResultJSON(res))
}

// refusePushTags answers the git push forms that send tags (--tags,
// --follow-tags, a tag named as an argument): gs push sends only the
// branch and its stack, and a tag goes through gs tag, one at a time.
func refusePushTags(ctx context.Context, c *cli.Command, wd string) error {
	named := ""
	for _, a := range c.Args().Slice() {
		ref, _, _ := strings.Cut(strings.TrimPrefix(a, "+"), ":")
		if strings.HasPrefix(ref, "refs/tags/") {
			named = strings.TrimPrefix(ref, "refs/tags/")
			break
		}
		if ref != "" && exec.CommandContext(ctx, "git", "-C", wd, "show-ref", "--verify", "--quiet", "refs/tags/"+ref).Run() == nil &&
			exec.CommandContext(ctx, "git", "-C", wd, "show-ref", "--verify", "--quiet", "refs/heads/"+ref).Run() != nil {
			named = ref
			break
		}
	}
	if !c.Bool("tags") && !c.Bool("follow-tags") && named == "" {
		return nil
	}
	next := "gs tag <name> [<rev>]   (makes the tag on a landed commit and pushes it)"
	if named != "" {
		next = "gs tag " + named + "   (pushes the tag this clone has)"
	}
	return &repostate.Recovery{Code: "push_tags", Msg: "gs push sends the branch and its stack, never tags", Next: next}
}

// pushIsNoop reports whether a push changed nothing on the server: git
// found every ref up to date and no review got a patchset.
func pushIsNoop(res *push.Result) bool {
	return res.UpToDate && len(res.Patchsets) == 0
}

func printPushResult(r *render.Renderer, res *push.Result, manifestOnly bool) {
	for _, p := range res.Patchsets {
		fmt.Fprintf(r.Out(), "%s patchset %d %s %s\n",
			r.ID(render.SafeLine(p.ReviewID)), p.Num, r.Dim("("+displayKind(p.Kind)+")"), r.Dim(render.SafeLine(p.PushID)))
	}
	// Every push that changed nothing says so, with or without a stack, so
	// a caller can tell a no-op from a push that printed no patchsets.
	switch {
	case manifestOnly:
	case pushIsNoop(res):
		fmt.Fprintf(r.Out(), "branch %s %s\n", res.Branch, r.OK("already up to date"))
	case len(res.Patchsets) == 0 && res.NoManifest:
		fmt.Fprintf(r.Out(), "%s branch %s\n", r.OK("pushed"), res.Branch)
	}
	// Drained --resolves outcomes, as reported by the pre-receive hook. A
	// resolve that failed server-side is otherwise invisible — the sidecar is
	// already cleared — so the push is the only place to say so.
	// Servers that predate the gs-resolved lines report nothing.
	for _, id := range res.Resolved {
		fmt.Fprintf(r.Out(), "%s thread %s\n", r.OK("resolved"), r.Dim(render.SafeLine(id)))
	}
	for _, f := range res.ResolveFailures {
		fmt.Fprintf(r.Out(), "%s thread %s was not resolved: %s\n", r.Bad("warning:"), f.ThreadID, render.Safe(f.Reason))
	}
	if len(res.ResolveFailures) > 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("  gs review resolve r<n> <thread> resolves it directly"))
	}
	// A push git committed whose review records the server did not write
	// (its review storage was down): the commits are on the server, the
	// patchsets come later. Without this line the push printed nothing.
	for _, n := range res.RecordNotices {
		fmt.Fprintf(r.Out(), "%s %s\n", r.Warn("warning:"), render.Safe(n))
	}
	// GitHub mirror health, as reported by the post-receive hook: branches
	// whose last mirror push failed. State is persisted per ref server-side,
	// so a wedged branch keeps warning until its next successful push, or a
	// pull from GitHub finds it in sync.
	for _, w := range res.MirrorWarnings {
		fmt.Fprintf(r.Out(), "%s GitHub mirror failing for %s since %s: %s\n",
			r.Bad("warning:"), render.SafeLine(strings.TrimPrefix(w.Ref, "refs/heads/")), render.SafeLine(w.At), render.SafeLine(w.Error))
	}
	if len(res.MirrorWarnings) > 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("  gs repo mirror-status shows per-branch state; gs repo resync-github catches GitHub up"))
	}
}

// printWriteConfirm prints a one-line, colored confirmation for a write command:
// a green state verb, the dim short SHA, and (optionally) the commit subject.
func printWriteConfirm(r *render.Renderer, verb, sha, subject string) {
	sha7 := sha
	if len(sha7) > 7 {
		sha7 = sha7[:7]
	}
	if subject != "" {
		fmt.Fprintf(r.Out(), "%s %s  %s\n", r.OK(verb), r.Dim(sha7), subject)
	} else {
		fmt.Fprintf(r.Out(), "%s %s\n", r.OK(verb), r.Dim(sha7))
	}
}

// ensureCleanForPush is the push-time variant. It runs the same local checks
// as ensureClean and additionally compares the *local view of the server*
// (the blob refs/gitstack/branches/<branch>/manifest points to — updated only
// by gs push/sync, never by local commits) against the server's current
// manifest blob. A mismatch means another client pushed since we last synced.
//
// The naive "current local manifest vs server" comparison would fire on
// every gs push that has unpushed local work — that's the normal case, not
// drift.
//
// allowDirty skips only the dirty-tree refusal (--allow-dirty);
// the in-flight and manifest-drift checks still run.
func ensureCleanForPush(ctx context.Context, wd string, cfg *config.Config, repo string, force, allowDirty bool) error {
	if err := ensureCleanGate(ctx, wd, force); err != nil {
		return err
	}
	if !allowDirty {
		if err := ensureNoUserChangesForPush(ctx, wd); err != nil {
			return err
		}
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		// Push will surface this with a proper error of its own.
		return nil
	}
	localView, ok := readLocalManifestRefHash(ctx, wd, branch)
	if !ok {
		// No local view of the server yet (e.g., first push on this branch).
		// Nothing meaningful to compare against — let the push proceed.
		return nil
	}
	bm, serverHash, err := fetchServerManifestHash(ctx, cfg, repo, branch)
	if err != nil || serverHash == "" {
		// Server unreachable or no manifest server-side: don't fail the gate
		// here; let git push surface the real issue.
		return nil
	}
	// A fold closes the upper review on the server before this push sends
	// the folded manifest, and the server's view leaves closed reviews out:
	// that difference is this clone's own edit, not another client's push.
	if localView != serverHash && !repostate.MirrorCurrentExceptClosed(repostate.LoadManifestMirror(ctx, wd, branch), bm) {
		// Refuse, but persist nothing: this refusal never reached the network
		// and the comparison is re-run fresh on every push. Writing the
		// push-rejected sidecar here would add a second gate that only a
		// successful sync clears — if sync then refuses for its own reasons
		// (e.g. the reset would orphan local commits), the two gates deadlock
		// against each other.
		return repostate.CodedRecoveryErr("manifest_diverged",
			"local manifest diverged from server",
			"gs sync",
		)
	}
	return nil
}

// ensureNoUserChangesForPush is the push-time dirty-tree gate: a push cannot
// carry uncommitted user changes, so it refuses them (callers skip it for
// --allow-dirty).
func ensureNoUserChangesForPush(ctx context.Context, wd string) error {
	dirty, err := manifest.HasUserChanges(ctx, wd)
	if err != nil {
		return err
	}
	if dirty {
		return repostate.CodedRecoveryErr("uncommitted_changes",
			"uncommitted changes are not pushed",
			"gs add <files> && gs commit -m \"...\"   (or rerun with --allow-dirty to push the commits and leave these changes local)",
		)
	}
	return nil
}

// readLocalManifestRefHash returns the SHA-1 hex of the canonical manifest
// blob stored at refs/gitstack/branches/<branch>/manifest, i.e., the local's
// view of what the server was at last push/sync. Returns ok=false when the
// ref is absent or the blob can't be read.
func readLocalManifestRefHash(ctx context.Context, wd, branch string) (string, bool) {
	ref := "refs/gitstack/branches/" + branch + "/manifest"
	body, err := exec.CommandContext(ctx, "git", "-C", wd, "cat-file", "blob", ref).Output()
	if err != nil {
		return "", false
	}
	return repostate.HashHex(body), true
}

func fetchServerManifestHash(ctx context.Context, cfg *config.Config, repo, branch string) (*reviewclient.BranchManifest, string, error) {
	c := reviewclient.New(cfg)
	bm, err := reviewclient.FetchBranch(ctx, c, repo, branch)
	if err != nil || bm == nil || bm.Manifest == nil {
		return nil, "", err
	}
	blob, err := manifest.MarshalBlob(bm.Manifest)
	if err != nil {
		return nil, "", err
	}
	return bm, repostate.HashHex(blob), nil
}

func stageTracked(ctx context.Context, wd string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "add", "-u").CombinedOutput()
	if err != nil {
		return fmt.Errorf("git add -u: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func expandResolvePrefixes(ctx context.Context, wd string, prefixes []string) ([]string, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, err
	}
	repoName := repoutil.InferRepoFromOrigin(wd)
	if repoName == "" {
		return nil, fmt.Errorf("could not infer repo from origin")
	}
	reviewID, err := reviewAtHEAD(ctx, wd)
	if err != nil {
		return nil, err
	}
	threads, err := fetchReviewThreadRoots(ctx, cfg, repoName, reviewID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		id, err := expandUniquePrefix(prefix, threads, "thread")
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func reviewSubmitAction(ctx context.Context, c *cli.Command) error {
	mergeKind, err := strategyFromFlags(c)
	if err != nil {
		return err
	}
	if c.String("message") != "" && (mergeKind == "rebase" || c.Bool("stack")) {
		// A rebase land keeps each commit's own message, and a whole-stack
		// land has no one review to give the message to.
		return fmt.Errorf("-m/--message sets the squash commit message of the review you submit; it does not combine with --rebase or --stack")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs submit [r<n>] [--stack]")
	}
	if c.Bool("stack") && c.NArg() > 0 {
		return fmt.Errorf("usage: gs submit --stack")
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	// A lane contributor's gs submit sends their stack for review: it pushes
	// their lane and a maintainer lands it.
	rc := reviewclient.New(cfg)
	if contributor, cerr := ensureContributorClone(ctx, rc, wd, repoName); cerr == nil && contributor {
		return submitLane(ctx, c, rc, wd, repoName)
	}
	var id string
	if c.NArg() > 0 {
		id, err = reviewid.ParseID(c.Args().First())
		if err != nil {
			return err
		}
	} else if !c.Bool("stack") {
		id, err = bottomMostReviewID(wd)
		if err != nil {
			return err
		}
	}
	if err := review.Run(ctx, cfg, review.Options{
		RepoName:   repoName,
		Workdir:    wd,
		Submit:     true,
		Stack:      c.Bool("stack"),
		ReviewID:   id,
		MergeKind:  mergeKind,
		Message:    c.String("message"),
		SkipChecks: c.Bool("skip-checks"),
		NoWait:     c.Bool("no-wait"),
		Render:     renderOptions(c),
	}); err != nil {
		return err
	}
	// The land may have rebased the reviews above the target server-side, so the
	// local checkout is now stale. Reconcile it automatically (reset the branch
	// to the rebased tip, refresh the manifest, surface any needs_rebase) so the
	// author doesn't have to run `gs sync` by hand. ensureClean above refuses
	// only a paused operation, not uncommitted changes, and the reconcile
	// never touches those: it skips the update. The land succeeded, so that
	// is a note and exit 0, never an error a script would read as a failed
	// land and retry.
	if err := syncop.Run(ctx, cfg, repoName, wd, os.Stdout, syncop.Opts{ManifestOnly: true}); err != nil {
		if dirty, derr := syncop.Dirty(ctx, wd); derr == nil && dirty {
			fmt.Fprintln(os.Stdout, "landed; your local checkout was not updated (uncommitted changes)\nnext: commit or stash, then gs sync")
			return nil
		}
		return fmt.Errorf("submit landed, but updating your local checkout failed: %w (run 'gs sync')", err)
	}
	return nil
}

func bottomMostReviewID(wd string) (string, error) {
	m, err := manifest.Load(wd)
	if err != nil {
		if errors.Is(err, manifest.ErrNotFound) {
			return "", fmt.Errorf("usage: gs submit [r<n>] (no current branch stack; pass a review id)")
		}
		return "", err
	}
	if len(m.Reviews) == 0 {
		return "", fmt.Errorf("usage: gs submit [r<n>] (current branch has no reviews)")
	}
	return m.Reviews[0].ReviewID, nil
}

func cleanupAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	// A bare cleanup moves HEAD to the base branch.
	if c.NArg() == 0 && !c.Bool("dry-run") {
		if err := repostate.BisectRefusal(wd); err != nil {
			return err
		}
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs cleanup [<branch>]")
	}
	return cleanup.Run(ctx, cleanup.Options{
		Workdir:         wd,
		Repo:            repoName,
		Config:          cfg,
		Remote:          c.String("remote"),
		Branch:          c.Args().First(),
		BaseBranch:      c.String("base"),
		DryRun:          c.Bool("dry-run"),
		KeepRemote:      c.Bool("keep-remote"),
		ForceBase:       c.Bool("force-base"),
		DiscardUnlanded: c.Bool("discard-unlanded"),
		Force:           c.Bool("force"),
		Out:             os.Stdout,
		Render:          renderOptions(c),
	})
}

// shellQuoteRef is ref as a shell word: "#12" starts a comment unquoted.
func shellQuoteRef(ref string) string {
	if strings.ContainsAny(ref, "#'\" $`\\!&;|<>(){}[]*?~") {
		return "'" + strings.ReplaceAll(ref, "'", `'\''`) + "'"
	}
	return ref
}
