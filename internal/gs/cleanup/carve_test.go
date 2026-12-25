package cleanup

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// A review carved but never pushed (open, no patchset) is left on the
// server when its push is refused or its carve is dropped. Cleanup abandons
// the signed-in user's own such reviews instead of refusing over them;
// anyone else's still blocks.

// stubCarveServer stands in for GET /me (as me) and the abandon endpoint,
// which fails with abandonErr when it is set. It returns the reviews
// abandoned so far.
func stubCarveServer(t *testing.T, me string, abandonErr error) *[]string {
	t.Helper()
	var abandoned []string
	oldWho, oldAbandon := whoAmI, abandonReview
	whoAmI = func(context.Context, *config.Config) (string, error) { return me, nil }
	abandonReview = func(_ context.Context, _ *config.Config, _, id, _ string) error {
		if abandonErr != nil {
			return abandonErr
		}
		abandoned = append(abandoned, id)
		return nil
	}
	t.Cleanup(func() { whoAmI, abandonReview = oldWho, oldAbandon })
	return &abandoned
}

// landedPlusCarve reports R1 landed and R2 open with no patchset, carved by
// author.
func landedPlusCarve(author string) reviewsFunc {
	return func(context.Context, *config.Config, string, string) ([]reviewclient.ReviewSummary, error) {
		return []reviewclient.ReviewSummary{
			{ReviewID: "R1", Status: "landed", Patchsets: []reviewclient.Patchset{{Num: 1}}},
			{ReviewID: "R2", Status: "open", Author: reviewclient.Identity{ULID: author}},
		}, nil
	}
}

func carveOpts(out *bytes.Buffer, dryRun bool) Options {
	return Options{
		Repo: "tester/demo", Remote: "origin", Branch: "feature", DryRun: dryRun,
		Config: &config.Config{Server: "http://localhost:0"}, Out: out,
	}
}

func TestCleanupAbandonsOwnUnpushedCarve(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "branch", "feature")
	abandoned := stubCarveServer(t, "01ME", nil)

	var out bytes.Buffer
	opts := carveOpts(&out, false)
	opts.Workdir = wd
	if err := run(context.Background(), opts, nil, landedPlusCarve("01ME")); err != nil {
		t.Fatalf("cleanup beside an unpushed carve: %v\n%s", err, out.String())
	}
	if !slices.Equal(*abandoned, []string{"R2"}) {
		t.Errorf("abandoned %v; want [R2]", *abandoned)
	}
	if !strings.Contains(out.String(), "abandoned R2") {
		t.Errorf("output does not say R2 was abandoned:\n%s", out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Error("feature branch still exists")
	}
}

func TestCleanupDryRunPredictsCarveAbandon(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "branch", "feature")
	abandoned := stubCarveServer(t, "01ME", nil)

	var out bytes.Buffer
	opts := carveOpts(&out, true)
	opts.Workdir = wd
	if err := run(context.Background(), opts, nil, landedPlusCarve("01ME")); err != nil {
		t.Fatalf("dry run beside an unpushed carve: %v\n%s", err, out.String())
	}
	if len(*abandoned) != 0 {
		t.Errorf("dry run abandoned %v", *abandoned)
	}
	for _, want := range []string{"would abandon R2", "fully landed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run output missing %q:\n%s", want, out.String())
		}
	}
}

func TestCleanupRefusesSomeoneElsesCarve(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "branch", "feature")
	abandoned := stubCarveServer(t, "01ME", nil)

	var out bytes.Buffer
	opts := carveOpts(&out, false)
	opts.Workdir = wd
	err := run(context.Background(), opts, nil, landedPlusCarve("01OTHER"))
	if err == nil || !strings.Contains(err.Error(), "open review (R2)") {
		t.Fatalf("err = %v; want the open-review refusal naming R2", err)
	}
	if len(*abandoned) != 0 {
		t.Errorf("abandoned %v; want nothing", *abandoned)
	}
	if !branchExists(t, wd, "feature") {
		t.Error("feature branch was deleted")
	}
}

func TestCleanupStopsWhenTheCarveAbandonFails(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "branch", "feature")
	stubCarveServer(t, "01ME", errors.New("forbidden"))

	var out bytes.Buffer
	opts := carveOpts(&out, false)
	opts.Workdir = wd
	err := run(context.Background(), opts, nil, landedPlusCarve("01ME"))
	if err == nil || !strings.Contains(err.Error(), "gs review abandon R2") {
		t.Fatalf("err = %v; want the failed abandon with its way out", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Error("feature branch was deleted after the abandon failed")
	}
}

// The classic flow, on the branch itself: the carve is abandoned once HEAD
// is off the branch, and the remote gate counts R1 alone.
func TestCleanupCurrentBranchAbandonsOwnCarve(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	abandoned := stubCarveServer(t, "01ME", nil)

	var out bytes.Buffer
	opts := carveOpts(&out, false)
	opts.Workdir, opts.Branch = wd, ""
	if err := run(context.Background(), opts, nil, landedPlusCarve("01ME")); err != nil {
		t.Fatalf("cleanup beside an unpushed carve: %v\n%s", err, out.String())
	}
	if !slices.Equal(*abandoned, []string{"R2"}) {
		t.Errorf("abandoned %v; want [R2]", *abandoned)
	}
	if got := gittest.Git(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Errorf("HEAD = %q; want main", got)
	}
	if branchExists(t, wd, "feature") {
		t.Error("feature branch still exists")
	}
	if strings.Contains(out.String(), "open review") {
		t.Errorf("the remote gate still counted R2 as open:\n%s", out.String())
	}
}

// When gs cannot tell who is signed in, an empty review blocks as before.
func TestCleanupCarveBlocksWithoutIdentity(t *testing.T) {
	wd := setupOriginClone(t)
	gittest.Git(t, wd, "branch", "feature")
	abandoned := stubCarveServer(t, "", nil)

	var out bytes.Buffer
	opts := carveOpts(&out, false)
	opts.Workdir = wd
	err := run(context.Background(), opts, nil, landedPlusCarve("01ME"))
	if err == nil || !strings.Contains(err.Error(), "open review (R2)") {
		t.Fatalf("err = %v; want the open-review refusal naming R2", err)
	}
	if len(*abandoned) != 0 {
		t.Errorf("abandoned %v; want nothing", *abandoned)
	}
}
