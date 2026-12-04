package autostack

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
	"github.com/alethi-dev/gitstack/internal/autostack/toolchain"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Run executes the autostack pipeline on the current branch with live deps. The
// build/test/format commands are resolved per-repo by an agent (so autostack is
// not tied to one language); everything else is the live claude proposer/reviewer.
func Run(ctx context.Context, cfg *config.Config, opts Options) error {
	wd := opts.Workdir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	root, err := gitcmd.StateRoot(wd)
	if err != nil {
		return fmt.Errorf("resolve state root: %w", err)
	}
	opts.Workdir = root
	spec, err := toolchain.ClaudeResolver{}.Resolve(ctx, opts.Workdir)
	if err != nil {
		return fmt.Errorf("resolve toolchain: %w", err)
	}
	return RunWithDeps(ctx, cfg, depsFromSpec(spec), opts)
}

// depsFromSpec builds the live Deps from a resolved toolchain Spec. An empty
// Build command floors to ["true"] so a repo with no build step gets a vacuous
// (always-passing) per-entry build gate instead of an abort; empty Test/Format
// simply skip the tip test / formatting steps.
func depsFromSpec(spec toolchain.Spec) Deps {
	build := spec.Build
	if len(build) == 0 {
		build = []string{"true"}
	}
	return Deps{
		Proposer:  decompose.ClaudeProposer{},
		Reviewer:  review.ClaudeReviewer{},
		BuildCmd:  build,
		TestCmd:   spec.Test,
		FormatCmd: spec.Format,
		MaxRounds: 3,
	}
}

// RunWithProposer keeps Slice-1 call sites working: live reviewer is replaced by
// a no-op, and build/test/format are injected. Used by older tests.
func RunWithProposer(ctx context.Context, cfg *config.Config, proposer decompose.Proposer, buildCmd []string, opts Options) error {
	return RunWithDeps(ctx, cfg, Deps{
		Proposer:  proposer,
		Reviewer:  review.StubReviewer{}, // no findings
		BuildCmd:  buildCmd,
		TestCmd:   []string{"true"},
		MaxRounds: 3,
	}, opts)
}

// RunWithDeps is the fully-injected entry point (proposer, reviewer, commands).
func RunWithDeps(ctx context.Context, cfg *config.Config, deps Deps, opts Options) error {
	root, err := gitcmd.StateRoot(opts.Workdir)
	if err != nil {
		return fmt.Errorf("resolve state root: %w", err)
	}
	opts.Workdir = root
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	if deps.Reviewer == nil {
		deps.Reviewer = review.StubReviewer{}
	}
	if opts.Server == "" {
		opts.Server = cfg.Server
	}
	rc := newReviewClient(reviewclient.New(cfg))
	return run(ctx, rc, deps, opts)
}

// run is the testable core (deps injected).
func run(ctx context.Context, rc ReviewClient, deps Deps, opts Options) error {
	wd := opts.Workdir
	branch, err := git(ctx, wd, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	// force is set when we're re-autostacking a branch that was already
	// stacked (and therefore already pushed). Rewriting it produces a
	// non-fast-forward branch ref, so both the pre-review branch push and the
	// final push.Push must force-update.
	force := false
	// The stack's base outlives a --reset, which abandons the reviews that
	// carry it: read it first, and hand it to the new stack.
	m0, lerr := manifest.LoadForBranch(wd, branch)
	if lerr != nil {
		m0 = nil
	}
	stackBase := stackbase.Explicit(wd, branch, m0)
	if alreadyStacked(wd, branch) {
		if !opts.Reset {
			return fmt.Errorf("branch %q already has reviews; re-run with --reset to abandon them and re-autostack", branch)
		}
		if err := resetBranch(ctx, rc, opts.RepoName, wd, branch); err != nil {
			return err
		}
		force = true
	}
	base, head, err := resolveRange(ctx, wd, opts.Remote, stackBase)
	if err != nil {
		return err
	}
	intent := deriveIntent(ctx, wd, branch, base, head)

	// Stage 2: decompose (propose + materialize + union + initial prefix build).
	res, err := decomposeBranch(ctx, wd, base, head, intent, deps.Proposer, buildOrDefault(deps.BuildCmd))
	if err != nil {
		return err
	}
	res.cleanup() // we re-materialize inside the loop; the initial stack is no longer needed

	// Stage 3 (Slice 2): validate + auto-fix loop. T evolves from head.
	vr, err := validateAndFix(ctx, wd, base, head, intent, res.cut, res.changed, deps)
	if err != nil {
		return err
	}

	// Materialize the FINAL stack (from T_final) for landing + review creation.
	finalStack, cleanup, err := decompose.Materialize(ctx, wd, base, vr.target, mustChanged(ctx, wd, base, vr.target), vr.cut)
	if err != nil {
		return err
	}
	commits := finalStack.Commits
	if err := landInPlace(ctx, wd, branch, finalStack); err != nil {
		cleanup()
		return err
	}
	cleanup()

	// Push the branch to the server before creating reviews: the server's
	// reviews/create endpoint validates that the branch ref exists. Without
	// this, CreateReview returns branch_not_found. On a reset the rewrite is
	// non-fast-forward, so push with --force-with-lease (leased against the
	// remote-tracking ref, which still matches the server).
	target := lane.For(ctx, wd, branch)
	pushArgs := []string{"push"}
	if force {
		pushArgs = append(pushArgs, "--force-with-lease="+target.TipRef())
	}
	pushArgs = append(pushArgs, opts.Remote, "refs/heads/"+branch+":"+target.TipRef())
	if _, err := gitWithHooks(ctx, wd, pushArgs...); err != nil {
		return recoverable(branch, err)
	}

	m, err := createReviewsAndManifest(ctx, rc, opts.RepoName, branch, base, stackBase, vr.cut, commits)
	if err != nil {
		return recoverable(branch, err)
	}
	if err := manifest.Save(wd, m); err != nil {
		return recoverable(branch, err)
	}
	// Record what the gate flagged + changed (Slice 3 posts the flags).
	delta, derr := gateDelta(ctx, wd, head, vr.target)
	if derr == nil {
		_ = writeFixSidecar(wd, FixRecord{Flags: vr.flags, GateDelta: delta})
	}
	// On a reset the final push.Push must also force-update the branch ref.
	// AddPendingForce writes the sidecar that push.Push reads to add
	// --force-with-lease.
	if force {
		if err := manifest.AddPendingForce(wd, branch); err != nil {
			return recoverable(branch, err)
		}
	}
	pushRes, err := push.Push(ctx, push.Opts{Workdir: wd, Remote: opts.Remote})
	if err != nil {
		return recoverable(branch, err)
	}
	fmt.Fprint(opts.Stdout, pushRes.ResolveOutcomeLines())
	if err := postReviewComments(ctx, rc, opts.RepoName, m, vr.cut, vr.flags); err != nil {
		return recoverable(branch, err)
	}
	report(opts.Stdout, opts.Server, opts.RepoName, branch, m, vr.flags)
	return nil
}

// buildOrDefault returns the build command or the live default.
func buildOrDefault(b []string) []string {
	if len(b) == 0 {
		return []string{"go", "build", "./..."}
	}
	return b
}

// mustChanged recomputes the base..target change set for the final materialize.
func mustChanged(ctx context.Context, wd, base, target string) []decompose.FileChange {
	c, _ := decompose.ChangedFiles(ctx, wd, base, target)
	return c
}

// recoverable annotates an error that happened AFTER the branch was rewritten
// in place, pointing the user at the backup ref / --reset so they aren't left
// with a silently rewritten branch and no path forward.
func recoverable(branch string, err error) error {
	return fmt.Errorf("%w\n(branch was rewritten; restore with refs/autostack/backup/%s or re-run with --reset)", err, branch)
}

// report prints the new stack, then each review's web URL alone on a line,
// so a tool reading the output can link every review it created.
func report(w io.Writer, server, repo, branch string, m *manifest.Manifest, flags []review.Finding) {
	fmt.Fprintf(w, "✓ Stack ready on %s - %d reviews\n", branch, len(m.Reviews))
	for i, row := range m.Reviews {
		fmt.Fprintf(w, "  %d  %s\n", i+1, row.ReviewID)
	}
	if len(flags) > 0 {
		fmt.Fprintf(w, "  %d flagged question(s) recorded for review.\n", len(flags))
	}
	for _, row := range m.Reviews {
		fmt.Fprintln(w, reviewclient.ReviewURL(server, repo, row.ReviewID))
	}
}
