package socket

import (
	"fmt"
	"strings"
	"testing"
)

func TestPreprocessAcceptsBranchOnly(t *testing.T) {
	b, msg := preprocess([]Update{{Old: zeroSHA, New: "aa", Ref: "refs/heads/feature"}})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch == nil || b.Manifest != nil || b.BranchOf != "feature" {
		t.Errorf("batch = %+v", b)
	}
}

func TestPreprocessAcceptsBranchAndManifest(t *testing.T) {
	b, msg := preprocess([]Update{
		{Old: "aa", New: "bb", Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/branches/feature/manifest"},
	})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch == nil || b.Manifest == nil || b.BranchOf != "feature" {
		t.Errorf("batch = %+v", b)
	}
}

func TestPreprocessAcceptsManifestOnly(t *testing.T) {
	b, msg := preprocess([]Update{
		{Old: "aa", New: "bb", Ref: "refs/gitstack/branches/feature/manifest"},
	})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch != nil || b.Manifest == nil || b.BranchOf != "feature" {
		t.Errorf("batch = %+v", b)
	}
}

func TestPreprocessLeavesBaseBranchForHandlerPolicy(t *testing.T) {
	b, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: "refs/heads/main"}})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch == nil || b.Manifest != nil || b.BranchOf != "main" {
		t.Errorf("batch = %+v", b)
	}
}

func TestPreprocessAcceptsTagOnlyBatch(t *testing.T) {
	b, msg := preprocess([]Update{
		{Old: zeroSHA, New: "aa", Ref: "refs/tags/v1"},
		{Old: "bb", New: zeroSHA, Ref: "refs/tags/v0"},
	})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if !b.IsTagBatch() || len(b.Tags) != 2 || b.Branch != nil || b.Manifest != nil || b.BranchOf != "" {
		t.Errorf("batch = %+v", b)
	}
}

func TestPreprocessRejectsTagsMixedWithBranches(t *testing.T) {
	for _, updates := range [][]Update{
		{{Old: zeroSHA, New: "aa", Ref: "refs/tags/v1"}, {Old: "aa", New: "bb", Ref: "refs/heads/feature"}},
		{{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/branches/feature/manifest"}, {Old: zeroSHA, New: "aa", Ref: "refs/tags/v1"}},
	} {
		_, msg := preprocess(updates)
		if !strings.Contains(msg, "a tag push carries only tags") || !strings.Contains(msg, "gs tag") {
			t.Errorf("%v: rejection = %q; want the tags-only refusal naming gs tag", updates, msg)
		}
	}
}

func TestPreprocessCapsTagsPerPush(t *testing.T) {
	var updates []Update
	for i := 0; i <= maxTagsPerPush; i++ {
		updates = append(updates, Update{Old: zeroSHA, New: "aa", Ref: fmt.Sprintf("refs/tags/v%d", i)})
	}
	if _, msg := preprocess(updates[:maxTagsPerPush]); msg != "" {
		t.Fatalf("%d tags rejected: %s", maxTagsPerPush, msg)
	}
	if _, msg := preprocess(updates); !strings.Contains(msg, "at most 100 tags") {
		t.Errorf("%d tags: rejection = %q", len(updates), msg)
	}
}

func TestPreprocessRejectsBadTagNames(t *testing.T) {
	for _, name := range []string{"-v1", "--exec=x", "v1@{0}", "v1..2", ".v1", "v1.lock", "v 1", "v1~", "v1^", "v1:", "a//b", "v1/", "v1.", "x*", ""} {
		_, msg := preprocess([]Update{{Old: zeroSHA, New: "aa", Ref: "refs/tags/" + name}})
		if !strings.Contains(msg, "tag_name") {
			t.Errorf("%q: rejection = %q; want tag_name", name, msg)
		}
	}
	// A dash-leading tag can still be deleted (it may predate the rule).
	if _, msg := preprocess([]Update{{Old: "aa", New: zeroSHA, Ref: "refs/tags/-old"}}); msg != "" {
		t.Errorf("delete of -old refused: %q", msg)
	}
	for _, name := range []string{"v1.2.0", "release/1.x", "v1-rc.1", "build_7"} {
		if _, msg := preprocess([]Update{{Old: zeroSHA, New: "aa", Ref: "refs/tags/" + name}}); msg != "" {
			t.Errorf("%q rejected: %q", name, msg)
		}
	}
}

func TestPreprocessRejectsMismatchedBranches(t *testing.T) {
	_, msg := preprocess([]Update{
		{Old: "aa", New: "bb", Ref: "refs/heads/feature-a"},
		{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/branches/feature-b/manifest"},
	})
	if msg == "" || !strings.Contains(msg, "different branches") {
		t.Errorf("not rejected: %s", msg)
	}
}

func TestPreprocessRejectsRefsForLegacy(t *testing.T) {
	_, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: "refs/for/main"}})
	if msg == "" {
		t.Errorf("accepted refs/for/* - should be rejected")
	}
}

func TestPreprocessRejectsDashLeadingBranchNames(t *testing.T) {
	for _, ref := range []string{
		"refs/heads/-x",
		"refs/heads/--exec=x",
		"refs/gitstack/branches/-x/manifest",
		"refs/gitstack/branches/--output=x/manifest",
	} {
		_, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}})
		if msg == "" {
			t.Errorf("%s: accepted a dash-leading branch name", ref)
			continue
		}
		if !strings.HasPrefix(msg, "remote: refusing branch name ") || !strings.Contains(msg, "must not start with a dash") {
			t.Errorf("%s: rejection message = %q", ref, msg)
		}
	}
}

func TestPreprocessAcceptsDashInsideBranchName(t *testing.T) {
	b, msg := preprocess([]Update{{Old: zeroSHA, New: "aa", Ref: "refs/heads/feat/-x-y"}})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.BranchOf != "feat/-x-y" {
		t.Errorf("BranchOf = %q", b.BranchOf)
	}
}

func TestPreprocessRejectsCIBranchNamespace(t *testing.T) {
	for _, ref := range []string{
		"refs/heads/gitstack/ci/R7",
		"refs/heads/gitstack/ci",
		"refs/gitstack/branches/gitstack/ci/R7/manifest",
	} {
		_, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}})
		if !strings.Contains(msg, "reserved for CI runs") {
			t.Errorf("%s: rejection message = %q; want the CI namespace refusal", ref, msg)
		}
	}
	// A delete stays allowed, so a branch that predates the reservation can go.
	if _, msg := preprocess([]Update{{Old: "aa", New: zeroSHA, Ref: "refs/heads/gitstack/ci/R7"}}); msg != "" {
		t.Errorf("delete refused: %q", msg)
	}
	// Neighbours of the namespace are ordinary branches.
	for _, ref := range []string{"refs/heads/gitstack/cider", "refs/heads/gitstack-ci/R7", "refs/heads/gitstack/feature"} {
		if _, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}}); msg != "" {
			t.Errorf("%s: rejected: %q", ref, msg)
		}
	}
}

func TestPreprocessRejectsPRBranchNamespace(t *testing.T) {
	const want = "remote: refusing branch name \"gh-pr/foo\": gh-pr/ is reserved for GitHub pull requests GitStack fetches for review\n"
	for _, ref := range []string{"refs/heads/gh-pr/foo", "refs/gitstack/branches/gh-pr/foo/manifest"} {
		if _, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}}); msg != want {
			t.Errorf("%s: rejection message = %q; want %q", ref, msg, want)
		}
	}
	// A delete stays allowed, as for the CI namespace.
	if _, msg := preprocess([]Update{{Old: "aa", New: zeroSHA, Ref: "refs/heads/gh-pr/foo"}}); msg != "" {
		t.Errorf("delete refused: %q", msg)
	}
}

const laneOwner = "01HPABCDEFGHJKMNPQRSTVWXYZ"

func TestPreprocessAcceptsLaneBranchAndManifest(t *testing.T) {
	b, msg := preprocess([]Update{
		{Old: zeroSHA, New: "bb", Ref: "refs/lanes/" + laneOwner + "/fix-parser"},
		{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/lanes/" + laneOwner + "/fix-parser/manifest"},
	})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch == nil || b.Manifest == nil {
		t.Fatalf("batch = %+v", b)
	}
	if b.BranchOf != "@"+laneOwner+"/fix-parser" || !b.Stack().IsLane() || b.Stack().Lane != laneOwner || b.Stack().Branch != "fix-parser" {
		t.Errorf("batch stack = %+v, BranchOf %q", b.Stack(), b.BranchOf)
	}
}

func TestPreprocessOwnerBranchStack(t *testing.T) {
	b, msg := preprocess([]Update{{Old: zeroSHA, New: "aa", Ref: "refs/heads/feature"}})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Stack().IsLane() || b.Stack().Branch != "feature" || b.Stack().Key() != b.BranchOf {
		t.Errorf("stack = %+v, BranchOf %q", b.Stack(), b.BranchOf)
	}
}

func TestPreprocessAcceptsLaneManifestOnly(t *testing.T) {
	b, msg := preprocess([]Update{
		{Old: "aa", New: "bb", Ref: "refs/gitstack/lanes/" + laneOwner + "/fix/manifest"},
	})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Branch != nil || b.Manifest == nil || b.BranchOf != "@"+laneOwner+"/fix" {
		t.Errorf("batch = %+v", b)
	}
}

// A lane's tip and an owner branch's manifest (or the other way round), or
// two lanes, never make one batch: they are different stacks.
func TestPreprocessRejectsLaneMixedWithOtherStacks(t *testing.T) {
	const other = "01HQABCDEFGHJKMNPQRSTVWXYZ"
	for name, ups := range map[string][]Update{
		"lane tip, owner manifest": {
			{Old: zeroSHA, New: "bb", Ref: "refs/lanes/" + laneOwner + "/x"},
			{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/branches/x/manifest"},
		},
		"owner tip, lane manifest": {
			{Old: zeroSHA, New: "bb", Ref: "refs/heads/x"},
			{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/lanes/" + laneOwner + "/x/manifest"},
		},
		"two lanes": {
			{Old: zeroSHA, New: "bb", Ref: "refs/lanes/" + laneOwner + "/x"},
			{Old: zeroSHA, New: "cc", Ref: "refs/gitstack/lanes/" + other + "/x/manifest"},
		},
		"lane and owner tips": {
			{Old: zeroSHA, New: "bb", Ref: "refs/lanes/" + laneOwner + "/x"},
			{Old: zeroSHA, New: "cc", Ref: "refs/heads/x"},
		},
	} {
		if _, msg := preprocess(ups); msg == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPreprocessRejectsMalformedLaneRefs(t *testing.T) {
	for _, ref := range []string{
		"refs/lanes/" + laneOwner,
		"refs/lanes/" + laneOwner + "/-x",
		"refs/lanes/not-a-ulid/x",
		"refs/lanes/01hpabcdefghjkmnpqrstvwxyz/x",
		"refs/gitstack/lanes/" + laneOwner + "/x",
		"refs/gitstack/lanes/" + laneOwner + "/manifest",
		"refs/gitstack/lanes/bad/x/manifest",
		"refs/gitstack/lanes/" + laneOwner + "/x/description",
	} {
		if _, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}}); msg == "" {
			t.Errorf("%s: accepted", ref)
		}
	}
}

// Lanes are never mirrored, so the GitHub CI namespace means nothing there.
func TestPreprocessLaneIgnoresCINamespace(t *testing.T) {
	if _, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: "refs/lanes/" + laneOwner + "/gitstack/ci/R7"}}); msg != "" {
		t.Errorf("rejected: %q", msg)
	}
}

// An owner branch spelled like a lane key would share that lane's review
// records, so "@"-leading branch names are refused, deletes included.
func TestPreprocessRejectsLaneKeyShapedBranches(t *testing.T) {
	for _, ref := range []string{
		"refs/heads/@" + laneOwner + "/fix",
		"refs/gitstack/branches/@" + laneOwner + "/fix/manifest",
		"refs/heads/@x",
	} {
		if _, msg := preprocess([]Update{{Old: zeroSHA, New: "bb", Ref: ref}}); !strings.Contains(msg, "must not start with @") {
			t.Errorf("%s: message %q; want the @ refusal", ref, msg)
		}
	}
	if _, msg := preprocess([]Update{{Old: "aa", New: zeroSHA, Ref: "refs/heads/@" + laneOwner + "/fix"}}); msg == "" {
		t.Error("delete of an @-branch accepted")
	}
}
