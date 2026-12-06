package proposal

import (
	"context"
	"errors"
	"testing"
)

// A starting policy opens one review on the policy branch; another starter
// replaces its script and retitles it, the same one again changes nothing,
// and a base that has a script refuses every starter.
func TestProposePolicyScript(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{})
	git, rec := gitFor(bare), fixtureRepo()
	solo := "OWNERS_BYPASS = True\n\ndef review(r):\n    return []\n"
	first, err := ProposePolicyScript(ctx, git, rec, []byte(solo), "Start the landing policy: Solo", requester)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created || first.Branch != PolicyBranch {
		t.Fatalf("result = %+v", first)
	}
	if got := listAt(t, bare, PolicyBranch, ".gitstack/policy.star"); got != solo[:len(solo)-1] {
		t.Errorf("script =\n%s", got)
	}
	team := "OWNERS_BYPASS = True\n\ndef review(r):\n    return [lgtms(1)]\n"
	second, err := ProposePolicyScript(ctx, git, rec, []byte(team), "Start the landing policy: Team", requester)
	if err != nil || second.Created || second.ReviewID != first.ReviewID {
		t.Fatalf("second = %+v, %v; want %s updated", second, err, first.ReviewID)
	}
	pending, _, _ := PendingReview(ctx, git, rec, PolicyBranch)
	if pending.Title != "Start the landing policy: Team" {
		t.Errorf("title = %q", pending.Title)
	}
	if _, err := ProposePolicyScript(ctx, git, rec, []byte(team), "Start the landing policy: Team", requester); !errors.Is(err, ErrNoChange) {
		t.Errorf("the same starter again = %v, want ErrNoChange", err)
	}

	scripted := seedBareFiles(t, map[string]string{".gitstack/policy.star": solo})
	if _, err := ProposePolicyScript(ctx, gitFor(scripted), fixtureRepo(), []byte(team), "Start", requester); !errors.Is(err, ErrPolicyExists) {
		t.Errorf("beside a script = %v, want ErrPolicyExists", err)
	}
}
