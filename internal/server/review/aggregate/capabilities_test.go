package aggregate

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// stubRepos serves one fixed record, its grants already on it, as the
// registry store returns them.
type stubRepos struct {
	registry.Store
	rec *registry.Repo
}

func (s *stubRepos) Get(ctx context.Context, ns, name string) (*registry.Repo, bool) {
	if s.rec == nil {
		return nil, false
	}
	cp := *s.rec
	return &cp, true
}

func TestNeedsRebaseBlocksLand(t *testing.T) {
	deps := Deps{}
	// Set up a review that would be landable in every other respect:
	// open, position 1, has a patchset, has an active non-author LGTM.
	rev := &store.Review{
		ReviewID:        "R1",
		Status:          store.StatusOpen,
		PositionInStack: 1,
		AuthorULID:      "U_AUTHOR",
		NeedsRebase:     true,
		Patchsets:       []store.Patchset{{Num: 1}},
	}
	lgtms := map[string]projection.LGTM{
		"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"},
	}
	caller := CallerUser{ULID: "U_AUTHOR"}
	caps := computeCapabilities(context.Background(), deps, rev, nil, nil, lgtms, nil, nil, caller)
	if caps.CanLand {
		t.Fatal("needs_rebase review must not be landable")
	}
	if caps.LandBlockedBy == nil || *caps.LandBlockedBy != "needs_rebase" {
		got := "<nil>"
		if caps.LandBlockedBy != nil {
			got = *caps.LandBlockedBy
		}
		t.Fatalf("LandBlockedBy=%q want needs_rebase", got)
	}
}

func TestStackPrefixCanLandThroughHighestApprovedReview(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:           repotest.ID("tester", "demo"),
		Namespace:    "tester",
		Name:         "demo",
		OwnerULID:    "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}
	deps := requireOneLGTM(Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec})
	caller := CallerUser{ULID: "U_AUTHOR"}
	bottom := &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", Status: store.StatusOpen,
		PositionInStack: 1, AuthorULID: "U_AUTHOR", Patchsets: []store.Patchset{{Num: 1}},
	}
	top := &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", Status: store.StatusOpen,
		PositionInStack: 2, AuthorULID: "U_AUTHOR", Patchsets: []store.Patchset{{Num: 1}},
	}
	stackLGTMs := map[string]map[string]projection.LGTM{
		"R1": {"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"}},
		"R2": {"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"}},
	}

	caps := computeCapabilities(context.Background(), deps, top, nil, nil, stackLGTMs["R2"], nil,
		[]*store.Review{bottom, top}, caller, stackLGTMs)
	if !caps.CanLand {
		t.Fatalf("CanLand = false; want true, blocked by %v", caps.LandBlockedBy)
	}
	if caps.LandReviewCount != 2 {
		t.Fatalf("LandReviewCount = %d, want 2", caps.LandReviewCount)
	}

	delete(stackLGTMs, "R1")
	caps = computeCapabilities(context.Background(), deps, top, nil, nil, stackLGTMs["R2"], nil,
		[]*store.Review{bottom, top}, caller, stackLGTMs)
	if caps.CanLand {
		t.Fatal("CanLand = true with only the upper review LGTM; want false")
	}
	if caps.LandBlockedBy == nil || *caps.LandBlockedBy != "no_lgtm" {
		t.Fatalf("LandBlockedBy = %v, want no_lgtm", caps.LandBlockedBy)
	}
}

// TestStackLandIgnoresPositionGaps pins the partial-land case: open reviews
// an older abandon left at positions 6 and 7 still land in order (the land
// heals the numbers), and only two reviews sharing a slot block the stack.
func TestStackLandIgnoresPositionGaps(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	caller := CallerUser{ULID: "U_AUTHOR"}
	review := func(id string, pos int) *store.Review {
		return &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", Status: store.StatusOpen,
			PositionInStack: pos, AuthorULID: "U_AUTHOR", Patchsets: []store.Patchset{{Num: 1}},
		}
	}
	lgtm := map[string]projection.LGTM{"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"}}
	stackLGTMs := map[string]map[string]projection.LGTM{"R6": lgtm, "R7": lgtm}

	bottom, top := review("R6", 6), review("R7", 7)
	caps := computeCapabilities(context.Background(), deps, top, nil, nil, lgtm, nil, []*store.Review{bottom, top}, caller, stackLGTMs)
	if !caps.CanLand || caps.LandReviewCount != 2 {
		t.Fatalf("gapped stack: CanLand = %v, count %d, blocked by %v; want 2 reviews landable",
			caps.CanLand, caps.LandReviewCount, caps.LandBlockedBy)
	}

	bottom, top = review("R6", 6), review("R7", 6)
	caps = computeCapabilities(context.Background(), deps, top, nil, nil, lgtm, nil, []*store.Review{bottom, top}, caller, stackLGTMs)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "dependency_not_landed" {
		t.Fatalf("shared slot: CanLand = %v, blocked by %v; want dependency_not_landed", caps.CanLand, caps.LandBlockedBy)
	}
}

func TestComputeCapabilitiesLandRoles(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_OWNER",
		Visibility: registry.VisibilityPrivate,
		WriteCollabs: []string{
			"U_AUTHOR",
			"U_OTHER_AUTHOR",
			"U_REVIEWER",
		},
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	lgtms := map[string]projection.LGTM{
		"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"},
	}
	ownReview := &store.Review{
		ReviewID: "R1", Repo: "tester/demo", Status: store.StatusOpen,
		PositionInStack: 1, AuthorULID: "U_AUTHOR",
		Patchsets: []store.Patchset{{Num: 1}},
	}
	otherReview := &store.Review{
		ReviewID: "R1", Repo: "tester/demo", Status: store.StatusOpen,
		PositionInStack: 1, AuthorULID: "U_OTHER_AUTHOR",
		Patchsets: []store.Patchset{{Num: 1}},
	}

	caps := computeCapabilities(context.Background(), deps, ownReview, nil, nil, lgtms, nil, nil, CallerUser{ULID: "U_AUTHOR"})
	if !caps.CanLand {
		t.Fatalf("writer landing own review CanLand=false, blocked by %v", caps.LandBlockedBy)
	}

	caps = computeCapabilities(context.Background(), deps, otherReview, nil, nil, lgtms, nil, nil, CallerUser{ULID: "U_AUTHOR"})
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "forbidden" {
		t.Fatalf("writer landing another review = can_land %v blocked %v; want forbidden",
			caps.CanLand, caps.LandBlockedBy)
	}

	caps = computeCapabilities(context.Background(), deps, otherReview, nil, nil, lgtms, nil, nil, CallerUser{ULID: "U_OWNER"})
	if !caps.CanLand {
		t.Fatalf("owner landing another review CanLand=false, blocked by %v", caps.LandBlockedBy)
	}
}

func TestClosedReviewSuppressesOpenOnlyCapabilities(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:         repotest.ID("tester", "demo"),
		Namespace:  "tester",
		Name:       "demo",
		OwnerULID:  "U_AUTHOR",
		Visibility: registry.VisibilityPrivate,
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	rev := &store.Review{
		ReviewID: "R2", Repo: "tester/demo", Status: store.StatusLanded,
		AuthorULID: "U_AUTHOR", BranchName: "feat", PositionInStack: 2,
		Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip", CommitSHAs: []string{"sha1", "tip"}}},
	}
	comments := []projection.Comment{{ID: "c1", Author: "U_OTHER"}}
	threads := map[string]projection.ThreadResolution{"c1": {Resolved: false}}
	lgtms := map[string]projection.LGTM{"U_REV": {Status: "active"}}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{
		{ReviewID: "R1"}, {ReviewID: "R2"}, {ReviewID: "R3"},
	}}
	siblings := []*store.Review{
		{ReviewID: "R1", BranchName: "feat", PositionInStack: 1, Status: store.StatusOpen},
		{ReviewID: "R3", BranchName: "feat", PositionInStack: 3, Status: store.StatusOpen},
	}
	caps := computeCapabilities(context.Background(), deps, rev, comments, threads, lgtms, m, siblings, CallerUser{ULID: "U_AUTHOR"})
	if caps.CanRequestReReview || len(caps.ReReviewEligibleAddressees) != 0 {
		t.Errorf("closed review got re-review capability: %+v", caps)
	}
	if len(caps.ResolvableThreadIDs) != 0 {
		t.Errorf("closed review thread capabilities = %v; want none",
			caps.ResolvableThreadIDs)
	}
	if len(caps.SplittableAtSHAs) != 0 {
		t.Errorf("closed review SplittableAtSHAs = %v; want none", caps.SplittableAtSHAs)
	}
	if caps.MergeableWithLower != nil || caps.MergeableWithUpper != nil || caps.Reorderable {
		t.Errorf("closed review merge/reorder capabilities = lower %v upper %v reorder %v; want none",
			caps.MergeableWithLower, caps.MergeableWithUpper, caps.Reorderable)
	}
	if caps.LandBlockedBy == nil || *caps.LandBlockedBy != "not_open" {
		t.Errorf("LandBlockedBy = %v; want not_open", caps.LandBlockedBy)
	}
}

func TestComputeCapabilitiesPRSyncedSuppressesStackingOps(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:           repotest.ID("tester", "demo"),
		Namespace:    "tester",
		Name:         "demo",
		OwnerULID:    "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_WRITER"},
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}

	// A PR-synced review that, native-rules-wise, would expose stacking ops:
	// open, has a multi-commit patchset (so SplittableAtSHAs would be non-empty),
	// has an open sibling (so MergeableWith* would be set), and a 2+ review
	// manifest (so Reorderable would be true).
	rev := &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "gh-pr/12",
		Status:          store.StatusOpen,
		PositionInStack: 1,
		AuthorULID:      "U_AUTHOR",
		Origin:          "github-pr",
		OriginRef:       "12",
		Patchsets:       []store.Patchset{{Num: 1, TipSHA: "tip", CommitSHAs: []string{"sha1", "tip"}}},
	}
	sibling := &store.Review{
		ReviewID:        "R2",
		Repo:            "tester/demo",
		BranchName:      "gh-pr/12",
		Status:          store.StatusOpen,
		PositionInStack: 2,
		AuthorULID:      "U_AUTHOR",
		Patchsets:       []store.Patchset{{Num: 1}},
	}
	m := &manifest.Manifest{Branch: "gh-pr/12", Reviews: []manifest.ManifestRow{
		{ReviewID: "R1"}, {ReviewID: "R2"},
	}}
	caller := CallerUser{ULID: "U_WRITER"}

	caps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, []*store.Review{sibling}, caller)

	if !caps.IsPRSynced {
		t.Fatal("IsPRSynced = false; want true for github-pr origin")
	}
	if len(caps.SplittableAtSHAs) != 0 {
		t.Errorf("SplittableAtSHAs = %v; want empty for PR-synced review", caps.SplittableAtSHAs)
	}
	if caps.MergeableWithLower != nil || caps.MergeableWithUpper != nil {
		t.Errorf("MergeableWith lower=%v upper=%v; want nil for PR-synced review",
			caps.MergeableWithLower, caps.MergeableWithUpper)
	}
	if caps.Reorderable {
		t.Error("Reorderable = true; want false for PR-synced review")
	}
	if caps.CanLand {
		t.Error("CanLand = true; want false for PR-synced review")
	}
	if caps.LandBlockedBy != nil {
		t.Errorf("LandBlockedBy = %v; want nil for PR-synced review", caps.LandBlockedBy)
	}
	if caps.CanAbandon {
		t.Error("CanAbandon = true; want false for PR-synced review")
	}
	if caps.CanComment {
		t.Error("CanComment = true; want false for PR-synced review (UI uses CanCommentPR)")
	}
	if !caps.CanEject {
		t.Error("CanEject = false; want true for write caller on PR-synced review")
	}
	if !caps.CanMergePR {
		t.Error("CanMergePR = false; want true for write caller on open PR-synced review")
	}
	if !caps.CanClosePR {
		t.Error("CanClosePR = false; want true for write caller on open PR-synced review")
	}
	if !caps.CanCommentPR {
		t.Error("CanCommentPR = false; want true for write caller on open PR-synced review")
	}
	if !caps.CanCommentPRInline {
		t.Error("CanCommentPRInline = false; want true for an open PR-synced review with write access")
	}
	if !caps.CanReviewPR {
		t.Error("CanReviewPR = false; want true for a write caller who did not write the PR")
	}

	// A non-open PR-synced review loses the open-only write capabilities,
	// including CanCommentPRInline.
	t.Run("closed", func(t *testing.T) {
		closedRev := *rev
		closedRev.Status = store.StatusAbandoned
		closedCaps := computeCapabilities(context.Background(), deps, &closedRev, nil, nil, nil, m, []*store.Review{sibling}, caller)
		if closedCaps.CanCommentPRInline {
			t.Error("CanCommentPRInline = true; want false for a non-open PR-synced review")
		}
		if closedCaps.CanCommentPR {
			t.Error("CanCommentPR = true; want false for a non-open PR-synced review")
		}
		if closedCaps.CanReviewPR {
			t.Error("CanReviewPR = true; want false for a non-open PR-synced review")
		}
	})

	// GitHub lets no one review their own pull request: the caller whose
	// GitHub login is the PR's author (in any case) cannot, anyone else can.
	t.Run("pr author", func(t *testing.T) {
		authored := *rev
		authored.OriginAuthor = "OctoCat"
		own := computeCapabilities(context.Background(), deps, &authored, nil, nil, nil, m, []*store.Review{sibling},
			CallerUser{ULID: "U_WRITER", GitHubLogin: "octocat"})
		if own.CanReviewPR {
			t.Error("CanReviewPR = true for the PR's own author")
		}
		if !own.CanMergePR {
			t.Error("CanMergePR = false; the PR's author may still merge it")
		}
		authored.OriginAuthorID = 583231
		renamed := computeCapabilities(context.Background(), deps, &authored, nil, nil, nil, m, []*store.Review{sibling},
			CallerUser{ULID: "U_WRITER", GitHubID: 583231, GitHubLogin: "octo-renamed"})
		if renamed.CanReviewPR {
			t.Error("CanReviewPR = true for the PR's author after a GitHub rename")
		}
		other := computeCapabilities(context.Background(), deps, &authored, nil, nil, nil, m, []*store.Review{sibling},
			CallerUser{ULID: "U_WRITER", GitHubID: 7, GitHubLogin: "hubot"})
		if !other.CanReviewPR {
			t.Error("CanReviewPR = false for a writer who is not the PR's author")
		}
	})

	t.Run("reader", func(t *testing.T) {
		readCaps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, []*store.Review{sibling}, CallerUser{ULID: "U_NOBODY"})
		if readCaps.CanReviewPR {
			t.Error("CanReviewPR = true for a caller without write access")
		}
	})
}

func TestComputeCapabilitiesNativeReviewUnaffectedByPRSuppression(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:           repotest.ID("tester", "demo"),
		Namespace:    "tester",
		Name:         "demo",
		OwnerULID:    "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	lgtms := map[string]projection.LGTM{
		"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"},
	}
	// A native review (Origin=="") landable in every respect; the PR override
	// block must not touch it.
	rev := &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "feat",
		Status:          store.StatusOpen,
		PositionInStack: 1,
		AuthorULID:      "U_AUTHOR",
		Patchsets:       []store.Patchset{{Num: 1, TipSHA: "tip", CommitSHAs: []string{"sha1", "tip"}}},
	}
	caller := CallerUser{ULID: "U_AUTHOR"}

	caps := computeCapabilities(context.Background(), deps, rev, nil, nil, lgtms, nil, nil, caller)

	if caps.IsPRSynced {
		t.Error("IsPRSynced = true; want false for native review")
	}
	if caps.CanEject || caps.CanMergePR || caps.CanClosePR || caps.CanCommentPR || caps.CanCommentPRInline {
		t.Errorf("native review got PR capabilities: eject=%v merge=%v close=%v comment=%v inline=%v",
			caps.CanEject, caps.CanMergePR, caps.CanClosePR, caps.CanCommentPR, caps.CanCommentPRInline)
	}
	if !caps.CanLand {
		t.Fatalf("native review CanLand=false; want true, blocked by %v", caps.LandBlockedBy)
	}
	if !caps.CanAbandon {
		t.Error("native review CanAbandon=false; want true for author/writer")
	}
	if len(caps.SplittableAtSHAs) == 0 {
		t.Error("native review SplittableAtSHAs empty; want the non-tip sha")
	}
}

func TestComputeCapabilitiesCanCommentRequiresAuthenticatedRepoRead(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:           repotest.ID("dev", "sandbox"),
		Namespace:    "dev",
		Name:         "sandbox",
		OwnerULID:    "U_AUTHOR",
		Visibility:   registry.VisibilityPublic,
		WriteCollabs: []string{"U_WRITER"},
		ReadCollabs:  []string{"U_READER"},
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	rev := &store.Review{
		ReviewID:   "R1",
		Repo:       "dev/sandbox",
		Status:     store.StatusOpen,
		AuthorULID: "U_AUTHOR",
	}

	tests := []struct {
		name   string
		caller CallerUser
		want   bool
	}{
		{"owner", CallerUser{ULID: "U_AUTHOR"}, true},
		{"write collaborator", CallerUser{ULID: "U_WRITER"}, true},
		{"read collaborator", CallerUser{ULID: "U_READER"}, true},
		{"signed-in public stranger", CallerUser{ULID: "U_STRANGER"}, true},
		{"anonymous", CallerUser{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, tt.caller)
			if got.CanComment != tt.want {
				t.Fatalf("CanComment = %v; want %v", got.CanComment, tt.want)
			}
		})
	}
}

// TestComputeCapabilities_OrgMembershipGrants proves org-derived access
// reaches capability payloads: the synthetic caller user carries the org
// role map when deps provide it, so an org member sees the same read/write
// affordances the real endpoints would allow.
func TestComputeCapabilities_OrgMembershipGrants(t *testing.T) {
	repos := &stubRepos{}
	repos.rec = &registry.Repo{
		ID:         repotest.ID("acme", "demo"),
		Namespace:  "acme",
		Name:       "demo",
		OwnerULID:  "U_OWNER",
		Visibility: registry.VisibilityPrivate,
	}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	rev := &store.Review{
		ReviewID:        "R1",
		Repo:            "acme/demo",
		BranchName:      "feat",
		Status:          store.StatusOpen,
		PositionInStack: 1,
		AuthorULID:      "U_AUTHOR",
		Patchsets:       []store.Patchset{{Num: 1, TipSHA: "tip", CommitSHAs: []string{"sha1", "tip"}}},
	}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R1"}}}
	caller := CallerUser{ULID: "U_MEMBER"}

	// Without the membership dep the org member looks like a stranger.
	got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, nil, caller)
	if got.CanComment {
		t.Fatal("stranger must not get comment capability on a private org repo")
	}

	// With it, org membership grants surface.
	deps.OrgMembershipsFor = func(_ context.Context, ulid string) map[string]string {
		if ulid == "U_MEMBER" {
			return map[string]string{"acme": registry.OrgRoleMember}
		}
		return nil
	}
	got = computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, nil, caller)
	if !got.CanComment {
		t.Fatal("org member must get comment capability on the org repo")
	}
}

// Resolved threads the caller could have resolved (its author, or the review
// author) are reopenable; open ones stay resolvable; a stranger gets neither.
func TestReopenableThreadIDs(t *testing.T) {
	repos := &stubRepos{rec: &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_OWNER",
		Visibility: registry.VisibilityPublic,
	}}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	rev := &store.Review{
		ReviewID: "R2", Repo: "tester/demo", Status: store.StatusOpen,
		AuthorULID: "U_AUTHOR", BranchName: "feat", PositionInStack: 1,
		Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip"}},
	}
	comments := []projection.Comment{{ID: "open1", Author: "U_OTHER"}, {ID: "done1", Author: "U_OTHER"}}
	threads := map[string]projection.ThreadResolution{"done1": {Resolved: true}}

	caps := computeCapabilities(context.Background(), deps, rev, comments, threads, nil, nil, nil, CallerUser{ULID: "U_AUTHOR"})
	if len(caps.ResolvableThreadIDs) != 1 || caps.ResolvableThreadIDs[0] != "open1" {
		t.Errorf("ResolvableThreadIDs = %v; want [open1]", caps.ResolvableThreadIDs)
	}
	if len(caps.ReopenableThreadIDs) != 1 || caps.ReopenableThreadIDs[0] != "done1" {
		t.Errorf("ReopenableThreadIDs = %v; want [done1]", caps.ReopenableThreadIDs)
	}

	caps = computeCapabilities(context.Background(), deps, rev, comments, threads, nil, nil, nil, CallerUser{ULID: "U_STRANGER"})
	if len(caps.ReopenableThreadIDs) != 0 {
		t.Errorf("a stranger got ReopenableThreadIDs = %v", caps.ReopenableThreadIDs)
	}
}

const capabilityTestRepo = "tester/demo"

// depsWithWritableRepo serves one private tester/demo repo owned by
// U_AUTHOR with the given write collaborators.
func depsWithWritableRepo(t testing.TB, writeCollabs ...string) Deps {
	return withRepo(Deps{RepoRoot: emptyRoot(t), Repos: &stubRepos{rec: &registry.Repo{
		ID:           repotest.ID("tester", "demo"),
		Namespace:    "tester",
		Name:         "demo",
		OwnerULID:    "U_AUTHOR",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: append([]string(nil), writeCollabs...),
	}}})
}

// withRepo sets the repo the capabilities are computed for to the stub's
// record, as GetReview sets the one it resolved.
func withRepo(d Deps) Deps {
	if s, ok := d.Repos.(*stubRepos); ok {
		d.repo = s.rec
	}
	return d
}

// stubUsers resolves a fixed set of users by ULID; every other users.Store
// method is unused by capability computation.
type stubUsers struct {
	users.Store
	ids map[string]*users.User
}

func (s stubUsers) ByULID(ctx context.Context, id string) (*users.User, bool) {
	u, ok := s.ids[id]
	return u, ok
}

func (s stubUsers) ByULIDs(ctx context.Context, ids []string) (map[string]*users.User, error) {
	out := map[string]*users.User{}
	for _, id := range ids {
		if u, ok := s.ByULID(ctx, id); ok {
			out[id] = u
		}
	}
	return out, nil
}

func strEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestComputeCapabilitiesCanLand(t *testing.T) {
	deps := requireOneLGTM(withRepo(Deps{RepoRoot: emptyRoot(t), Repos: &stubRepos{rec: &registry.Repo{
		ID:           repotest.ID("tester", "demo"),
		Namespace:    "tester",
		Name:         "demo",
		OwnerULID:    "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}}}))
	author := CallerUser{ULID: "U_AUTHOR"}

	tests := []struct {
		name      string
		rev       *store.Review
		lgtms     map[string]projection.LGTM
		caller    CallerUser
		canLand   bool
		blockedBy *string
	}{
		{
			name: "open bottom with active non-author lgtm",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusOpen,
				PositionInStack: 1, AuthorULID: author.ULID,
				Patchsets: []store.Patchset{{Num: 1}},
			},
			lgtms: map[string]projection.LGTM{
				"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"},
			},
			caller:    author,
			canLand:   true,
			blockedBy: nil,
		},
		{
			name: "no lgtm",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusOpen,
				PositionInStack: 1, AuthorULID: author.ULID,
				Patchsets: []store.Patchset{{Num: 1}},
			},
			caller:    author,
			canLand:   false,
			blockedBy: strPtr("no_lgtm"),
		},
		{
			name: "withdrawn lgtm is not active",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusOpen,
				PositionInStack: 1, AuthorULID: author.ULID,
				Patchsets: []store.Patchset{{Num: 1}},
			},
			lgtms: map[string]projection.LGTM{
				"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "withdrawn"},
			},
			caller:    author,
			canLand:   false,
			blockedBy: strPtr("no_lgtm"),
		},
		{
			name: "author's own lgtm doesn't count",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusOpen,
				PositionInStack: 1, AuthorULID: author.ULID,
				Patchsets: []store.Patchset{{Num: 1}},
			},
			lgtms: map[string]projection.LGTM{
				author.ULID: {Reviewer: author.ULID, Status: "active"},
			},
			caller:    author,
			canLand:   false,
			blockedBy: strPtr("no_lgtm"),
		},
		{
			name: "no patchsets",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusOpen,
				PositionInStack: 1, AuthorULID: author.ULID,
			},
			caller:    author,
			canLand:   false,
			blockedBy: strPtr("behind_base_branch"),
		},
		{
			name: "already landed",
			rev: &store.Review{
				ReviewID: "R1", Status: store.StatusLanded,
				PositionInStack: 1, AuthorULID: author.ULID,
				Patchsets: []store.Patchset{{Num: 1}},
			},
			caller:    author,
			canLand:   false,
			blockedBy: strPtr("not_open"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.rev.Repo == "" {
				tt.rev.Repo = capabilityTestRepo
			}
			got := computeCapabilities(context.Background(), deps, tt.rev, nil, nil, tt.lgtms, nil, nil, tt.caller)
			if got.CanLand != tt.canLand {
				t.Errorf("CanLand = %v; want %v", got.CanLand, tt.canLand)
			}
			if !strEq(got.LandBlockedBy, tt.blockedBy) {
				t.Errorf("LandBlockedBy = %v; want %v", deref(got.LandBlockedBy), deref(tt.blockedBy))
			}

			// land_targets is computed by the same call. A single-review
			// stack has one target (this review), and its verdict must agree
			// with the top-level one; a closed review has none.
			if tt.rev.Status != store.StatusOpen {
				if len(got.LandTargets) != 0 {
					t.Errorf("LandTargets = %+v; want none for a closed review", got.LandTargets)
				}
				return
			}
			if len(got.LandTargets) != 1 {
				t.Fatalf("LandTargets = %+v; want exactly this review", got.LandTargets)
			}
			target := got.LandTargets[0]
			if target.ReviewID != tt.rev.ReviewID {
				t.Errorf("LandTargets[0].ReviewID = %q; want %q", target.ReviewID, tt.rev.ReviewID)
			}
			if target.CanLand != got.CanLand || !strEq(target.LandBlockedBy, got.LandBlockedBy) {
				t.Errorf("LandTargets[0] = can_land %v blocked %v; top level = can_land %v blocked %v",
					target.CanLand, deref(target.LandBlockedBy), got.CanLand, deref(got.LandBlockedBy))
			}
			if got.CanLand && target.ReviewCount != got.LandReviewCount {
				t.Errorf("LandTargets[0].ReviewCount = %d; want LandReviewCount %d",
					target.ReviewCount, got.LandReviewCount)
			}
		})
	}
}

func TestComputeCapabilitiesCanAbandon(t *testing.T) {
	deps := depsWithWritableRepo(t)
	author := CallerUser{ULID: "U_AUTHOR"}
	other := CallerUser{ULID: "U_OTHER"}
	admin := CallerUser{ULID: "U_ADMIN", IsAdmin: true}
	open := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen}
	landed := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusLanded}
	cases := []struct {
		name   string
		rev    *store.Review
		caller CallerUser
		want   bool
	}{
		{"open + author", open, author, true},
		{"open + other", open, other, false},
		{"open + admin", open, admin, true},
		{"landed + author", landed, author, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := computeCapabilities(context.Background(), deps, c.rev, nil, nil, nil, nil, nil, c.caller)
			if got.CanAbandon != c.want {
				t.Errorf("CanAbandon = %v; want %v", got.CanAbandon, c.want)
			}
		})
	}
}

// A repo owner may abandon a writer's review, and abandon the whole stack;
// a writer may abandon the stack only when they wrote every open review.
func TestComputeCapabilitiesOwnerAndStackAbandon(t *testing.T) {
	owner := CallerUser{ULID: "U_AUTHOR"} // depsWithWritableRepo's owner
	writer := CallerUser{ULID: "U_W1"}
	other := CallerUser{ULID: "U_W2"}
	deps := depsWithWritableRepo(t, writer.ULID, other.ULID)
	stack := func(lowerAuthor string) (*store.Review, []*store.Review) {
		lower := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, BranchName: "f", AuthorULID: lowerAuthor, Status: store.StatusOpen, PositionInStack: 1}
		upper := &store.Review{ReviewID: "R2", Repo: capabilityTestRepo, BranchName: "f", AuthorULID: writer.ULID, Status: store.StatusOpen, PositionInStack: 2}
		return upper, []*store.Review{lower, upper}
	}
	cases := []struct {
		name                string
		lowerAuthor         string
		caller              CallerUser
		abandon, wholeStack bool
	}{
		{"author of every review", writer.ULID, writer, true, true},
		{"author of the top only", other.ULID, writer, true, false},
		{"owner, not the author", other.ULID, owner, true, true},
		{"writer, not the author", writer.ULID, other, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rev, siblings := stack(c.lowerAuthor)
			got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, siblings, c.caller)
			if got.CanAbandon != c.abandon || got.CanAbandonStack != c.wholeStack {
				t.Errorf("CanAbandon %v CanAbandonStack %v; want %v %v", got.CanAbandon, got.CanAbandonStack, c.abandon, c.wholeStack)
			}
		})
	}
}

func TestComputeCapabilitiesCanRevert(t *testing.T) {
	writer := CallerUser{ULID: "U_W1"}
	reader := CallerUser{ULID: "U_READER"}
	deps := depsWithWritableRepo(t, writer.ULID)
	landed := func(kind string) *store.Review {
		return &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: writer.ULID,
			Status: store.StatusLanded, LandedCommitSHA: "abc", LandedMergeKind: kind}
	}
	recorded := landed(store.MergeKindRebase)
	recorded.LandedBaseSHA = "def"
	cases := []struct {
		name    string
		rev     *store.Review
		derived string // the snapshot's LandedBase
		caller  CallerUser
		want    bool
	}{
		{"squash land, writer", landed(store.MergeKindSquash), "", writer, true},
		{"merge land, writer", landed(store.MergeKindMerge), "", writer, true},
		{"rebase land, base recorded", recorded, "", writer, true},
		{"rebase land, base derived", landed(store.MergeKindRebase), "def", writer, true},
		{"rebase land, base unknown", landed(store.MergeKindRebase), "", writer, false},
		{"no write access", landed(store.MergeKindSquash), "", reader, false},
		{"open review", &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, Status: store.StatusOpen}, "", writer, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			deps := deps
			deps.landedBase = c.derived
			if got := computeCapabilities(context.Background(), deps, c.rev, nil, nil, nil, nil, nil, c.caller).CanRevert; got != c.want {
				t.Errorf("CanRevert = %v; want %v", got, c.want)
			}
		})
	}
}

func TestComputeCapabilitiesCanLGTMAndWithdraw(t *testing.T) {
	author := CallerUser{ULID: "U_AUTHOR"}
	reviewer := CallerUser{ULID: "U_REVIEWER"}
	reader := CallerUser{ULID: "U_READER"}
	deps := depsWithWritableRepo(t, reviewer.ULID)
	openRev := func() *store.Review {
		return &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen}
	}
	tests := []struct {
		name        string
		rev         *store.Review
		lgtms       map[string]projection.LGTM
		caller      CallerUser
		canLGTM     bool
		canWithdraw bool
	}{
		{"non-author no lgtm yet", openRev(), nil, reviewer, true, false},
		{"non-author has active lgtm", openRev(),
			map[string]projection.LGTM{reviewer.ULID: {Status: "active"}},
			reviewer, false, true},
		{"non-author withdrew can re-lgtm", openRev(),
			map[string]projection.LGTM{reviewer.ULID: {Status: "withdrawn"}},
			reviewer, true, false},
		{"author cannot lgtm self", openRev(), nil, author, false, false},
		{"closed review", &store.Review{ReviewID: "R1", AuthorULID: author.ULID, Status: store.StatusLanded},
			nil, reviewer, false, false},
		{"closed but caller has active lgtm - can still withdraw",
			&store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusLanded},
			map[string]projection.LGTM{reviewer.ULID: {Status: "active"}},
			reviewer, false, true},
		{"read-only reviewer cannot lgtm", openRev(), nil, reader, false, false},
		{"read-only reviewer cannot withdraw",
			openRev(),
			map[string]projection.LGTM{reader.ULID: {Status: "active"}},
			reader, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.rev.Repo == "" {
				tt.rev.Repo = capabilityTestRepo
			}
			got := computeCapabilities(context.Background(), deps, tt.rev, nil, nil, tt.lgtms, nil, nil, tt.caller)
			if got.CanLGTM != tt.canLGTM {
				t.Errorf("CanLGTM = %v; want %v", got.CanLGTM, tt.canLGTM)
			}
			if got.CanWithdrawLGTM != tt.canWithdraw {
				t.Errorf("CanWithdrawLGTM = %v; want %v", got.CanWithdrawLGTM, tt.canWithdraw)
			}
		})
	}
}

// A writer may LGTM a change to an owner-controlled file only when every
// owner is one of its authors: then no one can give the owner's LGTM, and
// the writer's counts toward the rest of the policy.
func TestComputeCapabilitiesCanLGTMOwnerFile(t *testing.T) {
	owner := CallerUser{ULID: "U_AUTHOR"} // depsWithWritableRepo's owner
	writer := CallerUser{ULID: "U_W1"}
	other := CallerUser{ULID: "U_W2"}
	deps := depsWithWritableRepo(t, writer.ULID, other.ULID)
	deps.touches = map[string]bool{"R1": true}
	rev := func(by CallerUser) *store.Review {
		return &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: by.ULID, Status: store.StatusOpen}
	}
	cases := []struct {
		name   string
		author CallerUser
		caller CallerUser
		want   bool
	}{
		{"writer on the only owner's change", owner, writer, true},
		{"writer on a writer's change", other, writer, false},
		{"owner on a writer's change", other, owner, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := computeCapabilities(context.Background(), deps, rev(c.author), nil, nil, nil, nil, nil, c.caller).CanLGTM; got != c.want {
				t.Errorf("CanLGTM = %v; want %v", got, c.want)
			}
		})
	}
	second := deps
	rec := *deps.repo
	rec.OwnerCollabs = []string{"U_OWNER2"}
	second.repo = &rec
	if computeCapabilities(context.Background(), second, rev(owner), nil, nil, nil, nil, nil, writer).CanLGTM {
		t.Error("with a second owner, a writer may LGTM the owner's change; want not")
	}
	unread := withUnreadOrgMembers(deps)
	if computeCapabilities(context.Background(), unread, rev(owner), nil, nil, nil, nil, nil, writer).CanLGTM {
		t.Error("with the org's member list unread, a writer may LGTM the owner's change; want not")
	}
	if !computeCapabilities(context.Background(), unread, rev(other), nil, nil, nil, nil, nil, owner).CanLGTM {
		t.Error("with the org's member list unread, the owner may not LGTM a writer's change; want may")
	}
}

// withUnreadOrgMembers is deps whose org member list read fails, as a
// database error would: it may hold an owner no one can see.
func withUnreadOrgMembers(deps Deps) Deps {
	if deps.Users == nil {
		deps.Users = &stubUsers{ids: map[string]*users.User{}}
	}
	deps.OrgMembersOf = func(context.Context, string) ([]registry.OrgMember, error) {
		return nil, errors.New("org member list read failed")
	}
	return deps
}

// StackLGTMIDs is CanLGTM's rule over the stack: the caller's own reviews,
// the ones they already LGTM'd, a policy change they do not own, a review
// with no patchset and a landed one are left out.
func TestComputeCapabilitiesStackLGTMIDs(t *testing.T) {
	owner := CallerUser{ULID: "U_AUTHOR"} // depsWithWritableRepo's owner
	writer := CallerUser{ULID: "U_W1"}
	author := CallerUser{ULID: "U_W2"}
	reader := CallerUser{ULID: "U_READER"}
	deps := depsWithWritableRepo(t, writer.ULID, author.ULID)
	deps.touches = map[string]bool{"R1": false, "R2": false, "R3": false, "R4": false, "R5": true, "R6": false}
	ps := []store.Patchset{{Num: 1}}
	review := func(id string, pos int, by CallerUser) *store.Review {
		return &store.Review{ReviewID: id, Repo: capabilityTestRepo, BranchName: "f", AuthorULID: by.ULID,
			Status: store.StatusOpen, PositionInStack: pos, Patchsets: ps}
	}
	landed := review("R0", 0, author)
	landed.Status = store.StatusLanded
	empty := review("R6", 6, author)
	empty.Patchsets = nil
	siblings := []*store.Review{landed, review("R1", 1, author), review("R2", 2, author), review("R3", 3, writer),
		review("R4", 4, author), review("R5", 5, author), empty}
	m := &manifest.Manifest{Branch: "f"}
	for _, id := range []string{"R1", "R2", "R3", "R4", "R5", "R6"} {
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: id})
	}
	stackLGTMs := map[string]map[string]projection.LGTM{
		"R1": {writer.ULID: {Status: "withdrawn"}},
		"R4": {writer.ULID: {Status: "active"}},
	}
	byID := map[string]*store.Review{}
	for _, r := range siblings {
		byID[r.ReviewID] = r
	}
	cases := []struct {
		name   string
		rev    string
		caller CallerUser
		pr     bool
		m      *manifest.Manifest
		want   []string
	}{
		{"writer on someone else's review", "R2", writer, false, m, []string{"R1", "R2"}},
		{"writer on their own review", "R3", writer, false, m, nil},
		{"writer who already LGTM'd this one", "R4", writer, false, m, []string{"R1", "R2"}},
		{"owner takes the policy change too", "R2", owner, false, m, []string{"R1", "R2", "R3", "R4", "R5"}},
		{"author of most of the stack", "R3", author, false, m, []string{"R3"}},
		{"reader", "R2", reader, false, m, nil},
		{"review not in the manifest", "R2", writer, false, &manifest.Manifest{Branch: "f",
			Reviews: []manifest.ManifestRow{{ReviewID: "R1"}}}, nil},
		{"PR-synced review", "R2", writer, true, m, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rev := *byID[c.rev]
			if c.pr {
				rev.Origin = "github-pr"
			}
			got := computeCapabilities(context.Background(), deps, &rev, nil, nil, stackLGTMs[c.rev], c.m, siblings, c.caller, stackLGTMs).StackLGTMIDs
			if got == nil {
				t.Fatal("StackLGTMIDs is nil; want an empty list on the wire")
			}
			if len(got) != len(c.want) || (len(got) > 0 && !reflect.DeepEqual(got, c.want)) {
				t.Errorf("StackLGTMIDs = %v; want %v", got, c.want)
			}
		})
	}
}

func TestComputeCapabilitiesRequestReReview(t *testing.T) {
	deps := depsWithWritableRepo(t)
	deps.Users = stubUsers{ids: map[string]*users.User{
		"U_REV1": {ULID: "U_REV1", Handle: "rev1", DisplayName: "Rev 1"},
	}}
	author := CallerUser{ULID: "U_AUTHOR"}
	rev := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen}
	lgtms := map[string]projection.LGTM{
		"U_REV1": {Status: "active"},
		"U_REV2": {Status: "withdrawn"},
	}
	got := computeCapabilities(context.Background(), deps, rev, nil, nil, lgtms, nil, nil, author)
	if !got.CanRequestReReview {
		t.Errorf("CanRequestReReview = false; want true")
	}
	if len(got.ReReviewEligibleAddressees) != 1 || got.ReReviewEligibleAddressees[0].ULID != "U_REV1" {
		t.Errorf("ReReviewEligibleAddressees = %v", got.ReReviewEligibleAddressees)
	}
	// Non-author: empty.
	got = computeCapabilities(context.Background(), deps, rev, nil, nil, lgtms, nil, nil, CallerUser{ULID: "U_OTHER"})
	if got.CanRequestReReview {
		t.Errorf("non-author got CanRequestReReview=true")
	}
	landed := *rev
	landed.Status = store.StatusLanded
	got = computeCapabilities(context.Background(), deps, &landed, nil, nil, lgtms, nil, nil, author)
	if got.CanRequestReReview || len(got.ReReviewEligibleAddressees) != 0 {
		t.Errorf("landed review got re-review capability: %+v", got)
	}
}

func TestComputeCapabilitiesThreads(t *testing.T) {
	author := CallerUser{ULID: "U_AUTHOR"}
	commenter := CallerUser{ULID: "U_COMMENTER"}
	other := CallerUser{ULID: "U_OTHER"}
	deps := depsWithWritableRepo(t, commenter.ULID, other.ULID)
	rev := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen}
	comments := []projection.Comment{
		{ID: "c1", Author: commenter.ULID},
		{ID: "c2", Author: other.ULID},
		{ID: "c3", Author: commenter.ULID, ParentID: "c1"}, // reply, skipped
	}
	threads := map[string]projection.ThreadResolution{
		"c1": {Resolved: false},
		"c2": {Resolved: true},
	}

	// Commenter: can resolve their own open thread (c1).
	got := computeCapabilities(context.Background(), deps, rev, comments, threads, nil, nil, nil, commenter)
	if len(got.ResolvableThreadIDs) != 1 || got.ResolvableThreadIDs[0] != "c1" {
		t.Errorf("commenter ResolvableThreadIDs = %v; want [c1]", got.ResolvableThreadIDs)
	}
	// Review author: can resolve any open thread (c1, c2 already resolved).
	got = computeCapabilities(context.Background(), deps, rev, comments, threads, nil, nil, nil, author)
	if len(got.ResolvableThreadIDs) != 1 || got.ResolvableThreadIDs[0] != "c1" {
		t.Errorf("author ResolvableThreadIDs = %v; want [c1] (c2 is already resolved)", got.ResolvableThreadIDs)
	}
	// Other: authored c2, but c2 is already resolved.
	got = computeCapabilities(context.Background(), deps, rev, comments, threads, nil, nil, nil, other)
	if len(got.ResolvableThreadIDs) != 0 {
		t.Errorf("other ResolvableThreadIDs = %v; want [] (c2 already resolved)", got.ResolvableThreadIDs)
	}
	landed := *rev
	landed.Status = store.StatusLanded
	got = computeCapabilities(context.Background(), deps, &landed, comments, threads, nil, nil, nil, author)
	if len(got.ResolvableThreadIDs) != 0 {
		t.Errorf("landed review thread capabilities = %v; want none",
			got.ResolvableThreadIDs)
	}
}

func TestComputeCapabilitiesSplittable(t *testing.T) {
	deps := depsWithWritableRepo(t)
	author := CallerUser{ULID: "U_AUTHOR"}
	rev := &store.Review{
		ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen,
		Patchsets: []store.Patchset{
			{Num: 1, TipSHA: "tip-old"},
			{Num: 2, TipSHA: "tip", CommitSHAs: []string{"sha1", "sha2", "tip"}},
		},
	}
	got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, author)
	if len(got.SplittableAtSHAs) != 2 || got.SplittableAtSHAs[0] != "sha1" {
		t.Errorf("SplittableAtSHAs = %v; want [sha1 sha2]", got.SplittableAtSHAs)
	}
	landed := *rev
	landed.Status = store.StatusLanded
	got = computeCapabilities(context.Background(), deps, &landed, nil, nil, nil, nil, nil, author)
	if len(got.SplittableAtSHAs) != 0 {
		t.Errorf("landed SplittableAtSHAs = %v; want none", got.SplittableAtSHAs)
	}
}

func TestComputeCapabilitiesMergeableAndReorder(t *testing.T) {
	deps := depsWithWritableRepo(t)
	author := CallerUser{ULID: "U_AUTHOR"}
	rev := &store.Review{
		ReviewID: "R2", Repo: capabilityTestRepo, AuthorULID: author.ULID, Status: store.StatusOpen,
		BranchName: "feat", PositionInStack: 2,
		Patchsets: []store.Patchset{{Num: 1}},
	}
	siblings := []*store.Review{
		{ReviewID: "R1", BranchName: "feat", PositionInStack: 1, Status: store.StatusOpen},
		{ReviewID: "R3", BranchName: "feat", PositionInStack: 3, Status: store.StatusOpen},
		// landed adjacent should not count
		{ReviewID: "R0", BranchName: "feat", PositionInStack: 1, Status: store.StatusLanded},
	}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{
		{ReviewID: "R1"}, {ReviewID: "R2"}, {ReviewID: "R3"},
	}}
	got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, siblings, author)
	if got.MergeableWithLower == nil || *got.MergeableWithLower != "R1" {
		t.Errorf("MergeableWithLower = %v; want R1", deref(got.MergeableWithLower))
	}
	if got.MergeableWithUpper == nil || *got.MergeableWithUpper != "R3" {
		t.Errorf("MergeableWithUpper = %v; want R3", deref(got.MergeableWithUpper))
	}
	if !got.Reorderable {
		t.Errorf("Reorderable = false; want true")
	}
	if !got.CanSetReady {
		t.Errorf("CanSetReady = false; want true for a writer on an open review")
	}
	// Single-review branch.
	mOne := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R2"}}}
	got = computeCapabilities(context.Background(), deps, rev, nil, nil, nil, mOne, nil, author)
	if got.Reorderable {
		t.Errorf("single-review Reorderable = true; want false")
	}
	landed := *rev
	landed.Status = store.StatusLanded
	got = computeCapabilities(context.Background(), deps, &landed, nil, nil, nil, m, siblings, author)
	if got.MergeableWithLower != nil || got.MergeableWithUpper != nil || got.Reorderable || got.CanSetReady {
		t.Errorf("landed merge/reorder capabilities = lower %v upper %v reorder %v ready %v; want none",
			deref(got.MergeableWithLower), deref(got.MergeableWithUpper), got.Reorderable, got.CanSetReady)
	}
	got = computeCapabilities(context.Background(), deps, rev, nil, nil, nil, m, siblings, CallerUser{ULID: "U_STRANGER"})
	if got.CanSetReady {
		t.Error("CanSetReady = true for a caller who cannot push to the stack")
	}
	// A review opened from repo settings starts as a draft like any other;
	// only one synced from a pull request is always ready.
	fromSettings := *rev
	fromSettings.Origin = "repo-settings"
	if got = computeCapabilities(context.Background(), deps, &fromSettings, nil, nil, nil, m, siblings, author); !got.CanSetReady {
		t.Error("CanSetReady = false on a review opened from repo settings")
	}
	fromPR := *rev
	fromPR.Origin = "github-pr"
	if got = computeCapabilities(context.Background(), deps, &fromPR, nil, nil, nil, m, siblings, author); got.CanSetReady {
		t.Error("CanSetReady = true on a review synced from a pull request")
	}
}

// stackReady flags the open reviews of the stack at or below its line, in
// manifest order: after a reorder that puts the line's review on top,
// every review is under it.
func TestStackReady(t *testing.T) {
	rev := &store.Review{ReviewID: "R2", BranchName: "feat", PositionInStack: 2, Status: store.StatusOpen}
	siblings := []*store.Review{
		{ReviewID: "R1", BranchName: "feat", PositionInStack: 1, Status: store.StatusOpen},
		{ReviewID: "R3", BranchName: "feat", PositionInStack: 3, Status: store.StatusOpen},
	}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{
		{ReviewID: "R1"}, {ReviewID: "R2"}, {ReviewID: "R3"},
	}}
	got := stackReady(rev, siblings, m, "R2")
	if !got["R1"] || !got["R2"] || got["R3"] {
		t.Errorf("stackReady(R2) = %v; want R1, R2", got)
	}
	reordered := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{
		{ReviewID: "R3"}, {ReviewID: "R1"}, {ReviewID: "R2"},
	}}
	if got := stackReady(rev, siblings, reordered, "R2"); !got["R3"] {
		t.Errorf("stackReady after reorder = %v; want all ready", got)
	}
	if got := stackReady(rev, siblings, m, ""); got["R1"] || got["R2"] || got["R3"] {
		t.Errorf("stackReady with no line = %v; want none", got)
	}
}

func TestComputeCapabilitiesEditableComments(t *testing.T) {
	me := CallerUser{ULID: "U_ME"}
	deps := depsWithWritableRepo(t, me.ULID)
	rev := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, Status: store.StatusOpen}
	comments := []projection.Comment{
		{ID: "c1", Author: me.ULID},
		{ID: "c2", Author: "U_OTHER"},
		{ID: "c3", Author: me.ULID, ParentID: "c1"},
	}
	got := computeCapabilities(context.Background(), deps, rev, comments, nil, nil, nil, nil, me)
	if len(got.EditableCommentIDs) != 2 {
		t.Errorf("EditableCommentIDs = %v; want [c1 c3]", got.EditableCommentIDs)
	}
	if len(got.DeletableCommentIDs) != 2 {
		t.Errorf("DeletableCommentIDs = %v; want [c1 c3]", got.DeletableCommentIDs)
	}
}

func TestComputeCapabilitiesNilCaller(t *testing.T) {
	rev := &store.Review{ReviewID: "R1", Status: store.StatusOpen}
	got := computeCapabilities(context.Background(), Deps{}, rev, nil, nil, nil, nil, nil, CallerUser{})
	if got.CanLand || got.CanAbandon || got.CanLGTM || got.CanWithdrawLGTM ||
		got.CanRequestReReview || got.Reorderable || len(got.LandTargets) != 0 {
		t.Errorf("nil caller granted a capability: %+v", got)
	}
}

// A repo owner may land past missing LGTMs (unless policy.star sets
// OWNERS_BYPASS = False) and past
// required checks; the bar needs to know so it can offer that apart from
// the plain Land.
func TestComputeCapabilitiesOwnerBypass(t *testing.T) {
	owner := CallerUser{ULID: "U_AUTHOR"} // depsWithWritableRepo's owner
	writer := CallerUser{ULID: "U_W1"}
	admin := CallerUser{ULID: "U_ADMIN", IsAdmin: true}
	rev := &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, AuthorULID: writer.ULID, Status: store.StatusOpen}
	for _, c := range []struct {
		name           string
		caller         CallerUser
		bypass         bool
		approvals, ckx bool
	}{
		{"owner, OWNERS_BYPASS unset", owner, true, true, true},
		{"owner, OWNERS_BYPASS = False", owner, false, false, true},
		{"site admin, OWNERS_BYPASS = False", admin, false, true, true},
		{"writer", writer, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			deps := requireOneLGTM(depsWithWritableRepo(t, writer.ULID))
			if !c.bypass {
				deps = ownersBypassOff(deps, rev)
			}
			got := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, c.caller)
			if got.CanBypassApprovals != c.approvals || got.CanSkipChecks != c.ckx {
				t.Errorf("CanBypassApprovals %v CanSkipChecks %v; want %v %v", got.CanBypassApprovals, got.CanSkipChecks, c.approvals, c.ckx)
			}
		})
	}
}
