package proposal

import (
	"context"
	"testing"
)

// The Result must surface the proposal branch's ref move (old and new tips)
// so callers can mirror the entirely server-side branch write to a linked
// GitHub repo (issue #243): "" -> tip on create, previous tip -> new tip on
// update.
func TestProposeReportsBranchTips(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{seedPath: "seed = 1\n"})
	const branch = "settings/test"

	first, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, false, appendLine(ctx, t, bare, "a"))
	if err != nil {
		t.Fatalf("first propose: %v", err)
	}
	firstTip := gitOut(t, bare, "rev-parse", "refs/heads/"+branch)
	if first.OldBranchTip != "" {
		t.Errorf("first OldBranchTip = %q; want empty (branch newly created)", first.OldBranchTip)
	}
	if first.Branch != branch {
		t.Errorf("first Branch = %q; want %q", first.Branch, branch)
	}
	if first.NewBranchTip != firstTip {
		t.Errorf("first NewBranchTip = %q; want branch tip %s", first.NewBranchTip, firstTip)
	}

	second, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, false, appendLine(ctx, t, bare, "b"))
	if err != nil {
		t.Fatalf("second propose: %v", err)
	}
	secondTip := gitOut(t, bare, "rev-parse", "refs/heads/"+branch)
	if second.OldBranchTip != firstTip {
		t.Errorf("second OldBranchTip = %q; want previous tip %s", second.OldBranchTip, firstTip)
	}
	if second.NewBranchTip != secondTip || second.NewBranchTip == first.NewBranchTip {
		t.Errorf("second NewBranchTip = %q; want new branch tip %s (!= %s)",
			second.NewBranchTip, secondTip, first.NewBranchTip)
	}
}
