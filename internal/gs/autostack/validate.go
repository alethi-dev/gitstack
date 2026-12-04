package autostack

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
)

// entryDiff returns the unified diff for one stack entry alone: base_i..tip_i.
func entryDiff(ctx context.Context, wd, baseI, tipI string) (string, error) {
	return git(ctx, wd, "diff", "--no-renames", baseI, tipI)
}

// assignNewFiles ensures every path in changed is owned by some unit. Any path
// not already in the cut (introduced by an auto-fix) is appended to the unit at
// surfacingEntry (clamped into range). The result stays a valid partition.
func assignNewFiles(cut decompose.Cut, changed []decompose.FileChange, surfacingEntry int) decompose.Cut {
	if len(cut.Units) == 0 {
		return cut // nothing to assign into; callers never pass an empty cut
	}
	owned := make(map[string]bool)
	for _, u := range cut.Units {
		for _, f := range u.Files {
			owned[f] = true
		}
	}
	idx := surfacingEntry
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cut.Units) {
		idx = len(cut.Units) - 1
	}
	// Copy so we don't mutate the caller's slices.
	out := decompose.Cut{Units: make([]decompose.Unit, len(cut.Units))}
	copy(out.Units, cut.Units)
	for i := range out.Units {
		fs := make([]string, len(out.Units[i].Files))
		copy(fs, out.Units[i].Files)
		out.Units[i].Files = fs
	}
	for _, fc := range changed {
		if !owned[fc.Path] {
			out.Units[idx].Files = append(out.Units[idx].Files, fc.Path)
			owned[fc.Path] = true
		}
	}
	return out
}

// recomputeChangedAndCut refreshes the change set against a new target tree T
// and folds any fix-introduced files into the cut at surfacingEntry.
func recomputeChangedAndCut(ctx context.Context, wd, base, target string, cut decompose.Cut, surfacingEntry int) ([]decompose.FileChange, decompose.Cut, error) {
	changed, err := decompose.ChangedFiles(ctx, wd, base, target)
	if err != nil {
		return nil, decompose.Cut{}, err
	}
	cut = assignNewFiles(cut, changed, surfacingEntry)
	return changed, cut, nil
}

// roundResult is one validation pass over a materialized stack.
type roundResult struct {
	commits  []string         // the materialized stack commits (base_i..tip_i boundaries)
	findings []review.Finding // reviewer findings, Entry set
	allBuilt bool             // every prefix compiled
}

// runRound materializes the stack from target, enforces compile-each-prefix
// (capturing build output), and reviews each entry whose index is in
// reviewEntries (nil = review all). It is read-only w.r.t. the target tree.
func runRound(ctx context.Context, wd, base, target string, changed []decompose.FileChange, cut decompose.Cut, intent string, deps Deps, reviewEntries map[int]bool) (*roundResult, error) {
	stack, cleanup, err := decompose.Materialize(ctx, wd, base, target, changed, cut)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	build := deps.BuildCmd
	if len(build) == 0 {
		build = []string{"go", "build", "./..."}
	}
	prefixes, err := decompose.CheckPrefixes(ctx, stack, cut, build)
	if err != nil {
		return nil, err
	}
	allBuilt := true
	for _, p := range prefixes {
		allBuilt = allBuilt && p.Built
	}

	rr := &roundResult{commits: append([]string(nil), stack.Commits...), allBuilt: allBuilt}
	prevTip := base
	for i := range cut.Units {
		tipI := stack.Commits[i]
		if reviewEntries != nil && !reviewEntries[i] {
			prevTip = tipI
			continue
		}
		diff, derr := entryDiff(ctx, wd, prevTip, tipI)
		if derr != nil {
			return nil, derr
		}
		ec := review.EntryContext{
			Index: i, Title: cut.Units[i].Title, Intent: intent, Diff: diff,
		}
		if !prefixes[i].Built {
			ec.BuildOutput = prefixes[i].Output
		}
		fs, rerr := deps.Reviewer.Review(ctx, ec)
		if rerr != nil {
			return nil, fmt.Errorf("review entry %d: %w", i, rerr)
		}
		for j := range fs {
			fs[j].Entry = i
		}
		rr.findings = append(rr.findings, fs...)
		prevTip = tipI
	}
	return rr, nil
}

// validateResult is the loop's output, consumed by run().
type validateResult struct {
	cut    decompose.Cut    // final cut (may include fix-introduced files)
	target string           // final target commit T_final
	flags  []review.Finding // recorded flag findings (Slice 3 posts them)
}

// validateAndFix runs the bounded validate-and-fix loop. It evolves a target
// tree T (starting at head) by applying auto-fix patches + formatter output,
// re-materializing the stack each round. It returns the final cut + T + flags.
func validateAndFix(ctx context.Context, wd, base, head, intent string, cut decompose.Cut, changed []decompose.FileChange, deps Deps) (*validateResult, error) {
	maxRounds := deps.MaxRounds
	if maxRounds == 0 {
		maxRounds = 3
	}
	tg, cleanup, err := newTarget(ctx, wd, head)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	var flags []review.Finding
	reviewAll := map[int]bool(nil) // nil = review all (round 0)

	for round := 0; ; round++ {
		rr, err := runRound(ctx, wd, base, tg.cur, changed, cut, intent, deps, reviewAll)
		if err != nil {
			return nil, err
		}

		// Partition findings.
		var autofixes []review.Finding
		var roundFlags []review.Finding
		for _, f := range rr.findings {
			if f.Kind == review.AutoFix {
				autofixes = append(autofixes, f)
			} else {
				roundFlags = append(roundFlags, f)
			}
		}
		flags = append(flags, roundFlags...)

		lastRound := round >= maxRounds-1

		// Build gate: a non-compiling entry is never shipped.
		if !rr.allBuilt && (lastRound || len(autofixes) == 0) {
			return nil, fmt.Errorf("entry fails to compile and no auto-fix resolved it (round %d)", round)
		}

		// Converged? Clean pass + all built → run the tip test once.
		if len(autofixes) == 0 && rr.allBuilt {
			ok, out, terr := runTipTest(ctx, wd, base, tg.cur, changed, cut, deps)
			if terr != nil {
				return nil, terr
			}
			if ok {
				return &validateResult{cut: cut, target: tg.cur, flags: flags}, nil
			}
			// Tip test failed: best-effort single fix attempt via the reviewer on the tip entry.
			if lastRound {
				flags = append(flags, review.Finding{
					Entry: len(cut.Units) - 1, Category: "test", Kind: review.Flag,
					Message: "tip test suite failing: " + truncate(out, 500),
				})
				return &validateResult{cut: cut, target: tg.cur, flags: flags}, nil
			}
			tipIdx := len(cut.Units) - 1
			tipDiff, _ := entryDiff(ctx, wd, parentTipOf(rr.commits, tipIdx, base), rr.commits[tipIdx])
			tf, rerr := deps.Reviewer.Review(ctx, review.EntryContext{
				Index: tipIdx, Title: cut.Units[tipIdx].Title, Intent: intent,
				Diff: tipDiff, BuildOutput: "TEST FAILURE:\n" + out,
			})
			if rerr != nil {
				return nil, rerr
			}
			for _, f := range tf {
				if f.Kind == review.AutoFix {
					autofixes = append(autofixes, f)
				} else {
					flags = append(flags, f)
				}
			}
			if len(autofixes) == 0 {
				// Can't fix; record and finish.
				return &validateResult{cut: cut, target: tg.cur, flags: flags}, nil
			}
		}

		// Budget exhausted: leftover auto-fixes become flags (build already gated above).
		if lastRound {
			for _, f := range autofixes {
				f.Kind = review.Flag
				flags = append(flags, f)
			}
			return &validateResult{cut: cut, target: tg.cur, flags: flags}, nil
		}

		// Apply this round's auto-fixes onto T. Un-appliable patches downgrade to flags.
		touched := map[string]bool{}
		for _, f := range autofixes {
			if err := tg.applyPatch(ctx, f.Patch); err != nil {
				f.Kind = review.Flag
				f.Message = "auto-fix patch did not apply: " + f.Message
				flags = append(flags, f)
				continue
			}
			if f.File != "" {
				touched[f.File] = true
			}
		}
		// Deterministic formatter over the whole tree.
		if len(deps.FormatCmd) > 0 {
			if err := tg.runFormat(ctx, deps.FormatCmd); err != nil {
				return nil, err
			}
		}
		dirty, err := tg.dirty(ctx)
		if err != nil {
			return nil, err
		}
		if !dirty {
			// Nothing actually changed (e.g. all patches failed): record and finish.
			return &validateResult{cut: cut, target: tg.cur, flags: flags}, nil
		}
		if _, err := tg.commit(ctx, "autostack: apply auto-fixes (round "+itoa(round)+")"); err != nil {
			return nil, err
		}

		// Refresh the change set + cut against the new T; re-review only changed entries next round.
		changed, cut, err = recomputeChangedAndCut(ctx, wd, base, tg.cur, cut, len(cut.Units)-1)
		if err != nil {
			return nil, err
		}
		reviewAll = changedEntries(cut, touched, len(deps.FormatCmd) > 0)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// parentTipOf returns base_i for entry i (commits[i-1], or base for i==0).
func parentTipOf(commits []string, i int, base string) string {
	if i == 0 {
		return base
	}
	return commits[i-1]
}

// changedEntries marks which entries to re-review next round: any entry owning
// a touched file (plus all entries when the formatter ran, since it can touch
// anything). Returns nil to mean "review all".
func changedEntries(cut decompose.Cut, touched map[string]bool, formatterRan bool) map[int]bool {
	if formatterRan || len(touched) == 0 {
		return nil // review all (cheap correctness; formatter may touch any file)
	}
	m := map[int]bool{}
	for i, u := range cut.Units {
		for _, f := range u.Files {
			if touched[f] {
				m[i] = true
			}
		}
	}
	return m
}

// runTipTest materializes the stack from target and runs the test suite once at
// the tip. Returns (passed, output, error). A nil/empty TestCmd passes trivially.
func runTipTest(ctx context.Context, wd, base, target string, changed []decompose.FileChange, cut decompose.Cut, deps Deps) (bool, string, error) {
	if len(deps.TestCmd) == 0 {
		return true, "", nil
	}
	stack, cleanup, err := decompose.Materialize(ctx, wd, base, target, changed, cut)
	if err != nil {
		return false, "", err
	}
	defer cleanup()
	tip := stack.Commits[len(stack.Commits)-1]
	if _, err := git(ctx, stack.WorktreeDir, "checkout", "--quiet", "--detach", tip); err != nil {
		return false, "", err
	}
	cmd := exec.CommandContext(ctx, deps.TestCmd[0], deps.TestCmd[1:]...)
	cmd.Dir = stack.WorktreeDir
	out, err := cmd.CombinedOutput()
	return err == nil, truncate(string(out), 2000), nil
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}
