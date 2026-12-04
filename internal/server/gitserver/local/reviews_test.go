package local

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

var fixtureRepo = repotest.RepoID(reviewfixture.Namespace, reviewfixture.Name)

// newReviewFixture builds the review fixture (reviewfixture.Build) under a
// fresh root and stores it in the truth of the test's storage core
// (onCore): fx.Bare is its workbench (storeOnCore). The core comes first,
// so the review data the fixture writes is keyed by the repo's id.
func newReviewFixture(t *testing.T) (*Server, reviewfixture.Repo, string) {
	t.Helper()
	onCore(t)
	s, fx, root := buildReviewFixture(t)
	storeOnCore(t, fx.Bare)
	return s, fx, root
}

// buildReviewFixture builds newReviewFixture's repo in its folder alone,
// before newReviewFixture stores it in the truth.
func buildReviewFixture(t *testing.T) (*Server, reviewfixture.Repo, string) {
	t.Helper()
	root := t.TempDir()
	fx := reviewfixture.Build(t, root)
	return New(root), fx, root
}

func reviewIDs(recs []gitserver.ReviewRecord) string {
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.Review.ReviewID
	}
	return strings.Join(ids, ",")
}

func TestReviewAndListReviews(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	rec, err := s.Review(ctx, fixtureRepo, "R1")
	if err != nil {
		t.Fatal(err)
	}
	_, blob, err := storetest.LoadReview(ctx, fx.Bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Review.Title != "app: shout line two" || rec.Version != blob {
		t.Errorf("Review(R1) = %q at %s; want the record at its meta blob %s", rec.Review.Title, rec.Version, blob)
	}
	if _, err := s.Review(ctx, fixtureRepo, "R99"); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("Review(R99) err = %v; want ErrReviewNotFound", err)
	}
	if _, err := s.Review(ctx, gitserver.RepoID{Namespace: "acme", Name: "site"}, "R1"); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("Review on a bad repo id err = %v; want ErrRepoNotFound", err)
	}

	for _, c := range []struct {
		filter store.Filter
		want   string
	}{
		{store.Filter{}, "R1,R2,R3,R4,R5"},
		{store.Filter{Status: store.StatusOpen}, "R1,R2,R3"},
		{store.Filter{Repo: fixtureRepo.String(), Status: store.StatusLanded}, "R4,R5"},
		{store.Filter{Repo: "acme/renamed"}, ""},
		{store.Filter{Branch: "stack"}, "R1,R2"},
	} {
		got, err := s.ListReviews(ctx, fixtureRepo, c.filter)
		if err != nil {
			t.Fatal(err)
		}
		if ids := reviewIDs(got); ids != c.want {
			t.Errorf("ListReviews(%+v) = %s; want %s", c.filter, ids, c.want)
		}
		for _, r := range got {
			if r.Version == "" {
				t.Errorf("ListReviews(%+v): %s has no version", c.filter, r.Review.ReviewID)
			}
		}
	}
}

// TestReviewRecordsOnTheBackend pins where this package's tests keep the
// review records: on Postgres (reviewdbtest serves records from the
// backend for every handle opened with the repo's ID), so every record
// read and write above runs against Postgres. The fixture writes its
// records through the same handles; none reaches a git meta ref, and the
// versions are Postgres's.
func TestReviewRecordsOnTheBackend(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	rec, err := s.Review(context.Background(), fixtureRepo, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Version, "v") {
		t.Errorf("R1 version = %q; want a Postgres v<n> version", rec.Version)
	}
	out, err := exec.Command("git", "--git-dir", coreDir(t, fx.Bare), "for-each-ref", "--format=%(refname)", "refs/gitstack/reviews/").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range strings.Fields(string(out)) {
		if strings.HasSuffix(ref, "/meta") {
			t.Errorf("record ref %s in git; want every record on the backend", ref)
		}
	}
}

func TestSignals(t *testing.T) {
	s, _, _ := newReviewFixture(t)
	got, err := s.Signals(context.Background(), fixtureRepo, []string{"R1", "R2", "R3"})
	if err != nil {
		t.Fatal(err)
	}
	if l := got["R1"].LGTMs[reviewfixture.Reviewer]; l.Status != "active" || l.GrantedAtPatchset != 2 {
		t.Errorf("R1 LGTMs = %+v; want the reviewer's active LGTM at patchset 2", got["R1"].LGTMs)
	}
	// R1: the line thread is open (its reply does not resolve it), the
	// agent thread resolved. R2: one open thread. R3: no ops.
	for id, want := range map[string]int{"R1": 1, "R2": 1, "R3": 0} {
		if got[id].OpenThreads != want {
			t.Errorf("%s open threads = %d; want %d", id, got[id].OpenThreads, want)
		}
	}
	if got["R3"].LGTMs == nil || len(got["R3"].LGTMs) != 0 {
		t.Errorf("R3 LGTMs = %#v; want empty, not nil", got["R3"].LGTMs)
	}
}

func TestStack(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	st, err := s.Stack(ctx, fixtureRepo, "stack")
	if err != nil {
		t.Fatal(err)
	}
	if st.Manifest == nil || reviewIDs(st.Reviews) != "R1,R2" || st.BaseBranch != "main" || st.BranchSHA != fx.Commits["c3"] {
		t.Fatalf("stack = %+v", st)
	}
	if !strings.HasPrefix(st.Description, "Shout line two") {
		t.Errorf("description = %q", st.Description)
	}
	if u := st.Uncovered; u == nil || u.Commits != 1 || u.BaseSHA != fx.Commits["c2"] || u.TipSHA != fx.Commits["c3"] || u.Subject != "notes: wip" {
		t.Errorf("uncovered = %+v; want notes: wip above R2", st.Uncovered)
	}

	top, err := s.Stack(ctx, fixtureRepo, "landed-top")
	if err != nil {
		t.Fatal(err)
	}
	if reviewIDs(top.Reviews) != "R4" || top.Uncovered == nil || top.Uncovered.Commits != 1 {
		t.Errorf("landed-top = %+v; want the landed R4 and one commit above it", top)
	}

	solo, err := s.Stack(ctx, fixtureRepo, "solo")
	if err != nil {
		t.Fatal(err)
	}
	if reviewIDs(solo.Reviews) != "R3" || solo.Uncovered != nil || solo.Description != "" {
		t.Errorf("solo = %+v", solo)
	}

	if solo.DescriptionErr != nil {
		t.Errorf("absent description reported %v", solo.DescriptionErr)
	}

	missing, err := s.Stack(ctx, fixtureRepo, "missing")
	if err != nil {
		t.Fatal(err)
	}
	if missing.Manifest != nil || missing.BranchSHA != "" || len(missing.Reviews) != 0 {
		t.Errorf("missing branch = %+v; want an empty stack", missing)
	}
}

func TestReviewIndex(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	idx, err := s.ReviewIndex(ctx, fixtureRepo, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if idx.Unchanged || reviewIDs(idx.Reviews) != "R1,R2,R3,R4,R5" || idx.Descriptions["landed-top"] != "Top file, landed already." || len(idx.Descriptions) != 2 {
		t.Fatalf("index = %+v", idx)
	}
	again, err := s.ReviewIndex(ctx, fixtureRepo, idx.Fingerprint, "")
	if err != nil {
		t.Fatal(err)
	}
	if !again.Unchanged || again.Reviews != nil || again.Fingerprint != idx.Fingerprint {
		t.Errorf("same fingerprint = %+v; want Unchanged and nothing else", again)
	}
	// A push moves only the manifests, which the index ignores.
	git(t, fx.Bare, "update-ref", "refs/heads/stack", fx.Commits["c2"])
	sendToCore(t, fx.Bare, "refs/heads/stack")
	if again, _ := s.ReviewIndex(ctx, fixtureRepo, idx.Fingerprint, ""); !again.Unchanged {
		t.Error("index changed on a branch move")
	}
	if err := storetest.SetBranchDescription(ctx, fx.Bare, "solo", "solo stack", reviewfixture.Owner); err != nil {
		t.Fatal(err)
	}
	changed, err := s.ReviewIndex(ctx, fixtureRepo, idx.Fingerprint, "")
	if err != nil {
		t.Fatal(err)
	}
	if changed.Unchanged || changed.Descriptions["solo"] != "solo stack" {
		t.Errorf("after a new description = %+v", changed)
	}
}

func TestRepoFacts(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	got, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{
		{Repo: fixtureRepo, BaseBranch: "main"},
		{Repo: repotest.RepoID("acme", "absent"), BaseBranch: "main"},
		{Repo: gitserver.RepoID{ID: "bad"}, BaseBranch: "main"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := got[0]
	if f.Err != nil || f.Unchanged || f.Partial || f.ConfigErr != nil {
		t.Fatalf("facts = %+v", f)
	}
	if reviewIDs(f.OpenReviews) != "R1,R2,R3" || f.LastPushAt.IsZero() {
		t.Errorf("open = %s, last push %v", reviewIDs(f.OpenReviews), f.LastPushAt)
	}
	if string(f.Config[reviewpolicy.PolicyPath]) != "[approvals]\nmin_lgtms = 1\n" || len(f.Config) != 1 {
		t.Errorf("config = %q", f.Config)
	}
	if len(f.TouchesConfig) != 3 || f.TouchesConfig["R1"] {
		t.Errorf("touches = %v", f.TouchesConfig)
	}
	if f.ChangedFiles != nil {
		t.Errorf("changed files listed for a policy without path rules: %v", f.ChangedFiles)
	}
	var lines []string
	for _, l := range f.Stacks {
		u := "-"
		if l.Uncovered != nil {
			u = l.Uncovered.Subject + "@" + l.Author
		}
		lines = append(lines, l.Branch+"|"+strings.SplitN(l.Description, "\n", 2)[0]+"|"+map[bool]string{true: "stacked", false: "bare"}[l.Stacked]+"|"+u)
	}
	want := "landed-top|Top file, landed already.|stacked|top: after land@" + reviewfixture.Reviewer +
		";solo||stacked|-" +
		";stack|Shout line two, then add the lib.|stacked|notes: wip@" + reviewfixture.Owner
	if strings.Join(lines, ";") != want {
		t.Errorf("stacks =\n%s\nwant\n%s", strings.Join(lines, ";"), want)
	}
	if !errors.Is(got[2].Err, gitserver.ErrRepoNotFound) {
		t.Errorf("bad repo id err = %v", got[2].Err)
	}
	if got[1].Err == nil {
		t.Error("absent repo read without error")
	}

	count := gittest.CountGit(t, onCore(t).CacheDir(repoIDOf(fx.Bare)))
	same, _ := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, Fingerprint: f.Fingerprint, BaseBranch: "main"}})
	if !same[0].Unchanged || same[0].OpenReviews != nil {
		t.Errorf("same fingerprint = %+v; want Unchanged", same[0])
	}
	// One for-each-ref, whichever side holds the records: with the records
	// elsewhere their version joins the fingerprint, a query on Postgres.
	if n := len(count()); n != 1 {
		t.Errorf("unchanged facts cost %d git processes; want 1", n)
	}
	other, _ := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, Fingerprint: f.Fingerprint, BaseBranch: "release"}})
	if other[0].Unchanged {
		t.Error("facts unchanged under another base branch")
	}
}

func TestSnapshot(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	req := gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"}
	snap, err := s.Snapshot(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if snap.ETag == "" || snap.Record.Review.ReviewID != "R1" || snap.Manifest == nil || reviewIDs(snap.Siblings) != "R1,R2" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if _, ok := snap.SiblingProjections["R2"]; !ok || len(snap.SiblingProjections) != 1 {
		t.Errorf("sibling projections = %v; want R2 only", snap.SiblingProjections)
	}
	if len(snap.Projection.Comments) != 3 || len(snap.Display) != 3 {
		t.Errorf("comments %d, display %d; want 3 each", len(snap.Projection.Comments), len(snap.Display))
	}
	if d := snap.Display[reviewfixture.LineComment]; d.Status != "outdated" || d.StartLine != 2 {
		t.Errorf("line comment display = %+v; want outdated at line 2", d)
	}
	if len(snap.TouchesConfig) != 2 || snap.ConfigErr != nil || snap.Config[reviewpolicy.PolicyPath] == nil {
		t.Errorf("touches %v, config %q (%v)", snap.TouchesConfig, snap.Config, snap.ConfigErr)
	}
	if snap.ChangedFiles != nil {
		t.Errorf("changed files listed for a policy without path rules: %v", snap.ChangedFiles)
	}

	agent, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", Filter: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := agent.Display[reviewfixture.AgentComment]; !ok || len(agent.Display) != 1 {
		t.Errorf("agent filter display = %v; want the agent comment only", agent.Display)
	}
	if agent.Config != nil || agent.TouchesConfig != nil {
		t.Error("snapshot without a base branch read the policy")
	}

	req.IfNoneMatch = snap.ETag
	if _, err := s.Snapshot(ctx, req); !errors.Is(err, gitserver.ErrNotModified) {
		t.Errorf("matching IfNoneMatch err = %v; want ErrNotModified", err)
	}
	req.IfNoneMatch = ""
	req.Patchset = 7
	if miss, err := s.Snapshot(ctx, req); !errors.Is(err, gitserver.ErrPatchsetNotFound) || miss.ETag == "" {
		t.Errorf("patchset 7 err = %v; want ErrPatchsetNotFound with the ETag", err)
	}
	req.Patchset = 1
	ps1, err := s.Snapshot(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if d := ps1.Display[reviewfixture.LineComment]; d.Status != "active" {
		t.Errorf("line comment on its own patchset = %+v; want active", d)
	}
	if _, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R99"}); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("R99 err = %v; want ErrReviewNotFound", err)
	}
	_ = fx
}

// An old-side comment is a line of the diff's base. It maps onto the
// viewed patchset's default base (the base branch at the bottom of a
// stack, the parent review's tip above it) and keeps its side.
func TestSnapshotOldSideDisplay(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	c := fx.Commits
	const (
		onBase     = "01HZ0000000000000000000D01"
		baseMoved  = "01HZ0000000000000000000D02"
		belowMoved = "01HZ0000000000000000000D03"
		goneFile   = "01HZ0000000000000000000D04"
	)
	comment := func(opID, id, commit, file string, line int) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(map[string]any{
			"op": "comment_created", "op_id": opID, "comment_id": id, "author": reviewfixture.Reviewer,
			"body": "about the removed line", "created_at": "2026-05-20T11:00:00Z",
			"anchor": map[string]any{"kind": "line", "commit_sha": commit, "file": file,
				"start_line": line, "end_line": line, "side": "old"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	appendOps := func(reviewID string, ops ...json.RawMessage) {
		t.Helper()
		if _, err := s.AppendOps(ctx, gitserver.AppendOpsRequest{
			Repo: fixtureRepo, ReviewID: reviewID, ActorULID: reviewfixture.Reviewer,
			Ops: ops, At: time.Date(2026, 5, 20, 11, 0, 0, 0, time.UTC), Message: "old-side comments",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// R1 sits on main, which still has "line2" at line 2: R1 removes it.
	appendOps("R1", comment("01HY0000000000000000000Q01", onBase, c["main"], "app.txt", 2))
	// R2's diff is drawn against R1's tip (c1). Written against c0, whose
	// line 2 c1 changed again, and whose line 4 c1 left alone; lib.txt is
	// not in c1 at all.
	appendOps("R2",
		comment("01HY0000000000000000000Q02", baseMoved, c["c0"], "app.txt", 2),
		comment("01HY0000000000000000000Q03", belowMoved, c["c0"], "app.txt", 4),
		comment("01HY0000000000000000000Q04", goneFile, c["c2"], "lib.txt", 1),
	)

	for _, ps := range []int{1, 2} {
		snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", Patchset: ps})
		if err != nil {
			t.Fatal(err)
		}
		want := diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "app.txt", StartLine: 2, EndLine: 2, Side: "old"}
		if got := snap.Display[onBase]; got != want {
			t.Errorf("R1 patchset %d: old-side display = %+v; want %+v", ps, got, want)
		}
		// A new-side comment keeps no side.
		if got := snap.Display[reviewfixture.LineComment]; got.Side != "" {
			t.Errorf("R1 patchset %d: new-side display has side %q", ps, got.Side)
		}
	}

	snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Display[baseMoved]; got.Status != diffmap.StatusOutdated || got.Side != "old" || got.File != "app.txt" {
		t.Errorf("line the base changed = %+v; want outdated on the old side", got)
	}
	want := diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "app.txt", StartLine: 4, EndLine: 4, Side: "old"}
	if got := snap.Display[belowMoved]; got != want {
		t.Errorf("line the base left alone = %+v; want %+v", got, want)
	}
	if got := snap.Display[goneFile]; got.Status != diffmap.StatusStale || got.Side != "" {
		t.Errorf("file missing from the base = %+v; want stale", got)
	}
}

// The ETag moves with everything the page shows: a sibling's title, the
// landing policy on the base branch, a new op.
func TestSnapshotETagMoves(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	etag := func() string {
		t.Helper()
		snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"})
		if err != nil {
			t.Fatal(err)
		}
		return snap.ETag
	}
	before := etag()
	if etag() != before {
		t.Fatal("ETag unstable for unchanged state")
	}
	sib, blob, err := storetest.LoadReview(ctx, fx.Bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	sib.Title = "lib: add (retitled)"
	if _, err := storetest.SaveReview(ctx, fx.Bare, sib, blob); err != nil {
		t.Fatal(err)
	}
	retitled := etag()
	if retitled == before {
		t.Error("ETag unchanged across a sibling retitle")
	}
	gittest.WriteCommits(t, fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: fx.Commits["main"], Message: "policy",
		Files: map[string]string{".gitstack/policy.toml": "[approvals]\nmin_lgtms = 2\n"}})
	sendToCore(t, fx.Bare, "refs/heads/main")
	if etag() == retitled {
		t.Error("ETag unchanged across a landing policy change")
	}
}

// A policy-file check that fails reads as touching one, so the page shows
// the review needing an owner's LGTM rather than approved on a guess.
func TestSnapshotTouchesFailsTowardBlocked(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	rev, blob, err := storetest.LoadReview(ctx, fx.Bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	last := &rev.Patchsets[len(rev.Patchsets)-1]
	last.BaseSHA = ""
	rev.BaseBranch = "no-such-branch"
	if _, err := storetest.SaveReview(ctx, fx.Bare, rev, blob); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if !snap.TouchesConfig["R2"] || snap.TouchesConfig["R1"] {
		t.Errorf("touches = %v; want R2 assumed true, R1 false", snap.TouchesConfig)
	}
}

func git(t *testing.T, bare string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A policy with path rules makes the facts and the snapshot list each
// open review's own changed files, for the approval evaluator.
func TestPathRulesListChangedFiles(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	gittest.WriteCommits(t, fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: fx.Commits["main"], Message: "path rules",
		Files: map[string]string{reviewpolicy.PolicyPath: "[approvals]\nmin_lgtms = 1\n\n[[approvals.rules]]\npaths = [\"lib.txt\"]\nmin_lgtms = 2\n"}})
	sendToCore(t, fx.Bare, "refs/heads/main")
	got, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, BaseBranch: "main"}})
	if err != nil || got[0].Err != nil || got[0].Partial {
		t.Fatalf("facts = %+v, %v", got[0], err)
	}
	want := map[string][]string{"R1": {"app.txt"}, "R2": {"lib.txt"}, "R3": {"solo.txt"}}
	if !reflect.DeepEqual(got[0].ChangedFiles, want) {
		t.Errorf("facts changed files = %v; want %v", got[0].ChangedFiles, want)
	}
	snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[string][]string{"R1": {"app.txt"}, "R2": {"lib.txt"}}); !reflect.DeepEqual(snap.ChangedFiles, want) {
		t.Errorf("snapshot changed files = %v; want %v", snap.ChangedFiles, want)
	}
	files, err := s.ChangedFiles(ctx, fixtureRepo, snap.Siblings[1].Review)
	if err != nil || !reflect.DeepEqual(files, []string{"lib.txt"}) {
		t.Errorf("ChangedFiles(R2) = %v, %v", files, err)
	}
	pc, err := s.PolicyChange(ctx, fixtureRepo, snap.Siblings[1].Review)
	if err != nil || len(pc.Files) != 1 || pc.Files[0].Path != "lib.txt" || len(pc.Commits) == 0 || pc.TouchesScript {
		t.Errorf("PolicyChange(R2) = %+v, %v", pc, err)
	}
}

// Without a policy.star at the base, a review that changes another
// owner-controlled file gets no change facts read: only one that changes
// policy.star runs its own version (the self-check).
func TestPolicyChangesOfSkipsReviewsThatKeepPolicyStar(t *testing.T) {
	bare := t.TempDir()
	git(t, bare, "init", "--bare", "-q")
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{reviewpolicy.PolicyPath: "[approvals]\nmin_lgtms = 1\n"}},
		gittest.Commit{Ref: "refs/heads/toml", Parent: ":1", Message: "toml", Files: map[string]string{reviewpolicy.PolicyPath: "[approvals]\nmin_lgtms = 2\n"}},
		gittest.Commit{Ref: "refs/heads/star", Parent: ":1", Message: "star", Files: map[string]string{policyscript.Path: "def review(r):\n    return []\n"}},
	)
	rev := func(id, tip string) *store.Review {
		return &store.Review{ReviewID: id, BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: shas[0], TipSHA: tip}}}
	}
	got, ok := policyChangesOf(context.Background(), bare, false, map[string]bool{"R1": true, "R2": true},
		[]*store.Review{rev("R1", shas[1]), rev("R2", shas[2])}, func(string) string { return "" })
	if !ok {
		t.Fatal("a change could not be read")
	}
	if pc, has := got["R1"]; !has || !reflect.DeepEqual(pc, gitserver.PolicyChange{}) {
		t.Errorf("R1, changing policy.toml only: %+v (has %v); want the zero change, nothing read", pc, has)
	}
	if pc := got["R2"]; !pc.TouchesScript || len(pc.Files) != 1 || string(pc.NewScript) != "def review(r):\n    return []\n" {
		t.Errorf("R2, adding policy.star: %+v; want its facts and new script", pc)
	}
}

// Under a policy.star a warm review page and a recomputed dashboard read
// no git for the open reviews' change facts (they are memoized by
// patchset and base branch tip), and carry no diffs: the script's
// results are keyed on the change's identity, and its diffs are read
// through PolicyChange only when a result is not memoized.
func TestPolicyChangesWarmReadsNoGit(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	gittest.WriteCommits(t, fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: fx.Commits["main"], Message: "policy.star",
		Files: map[string]string{policyscript.Path: "def review(r):\n    return []\n"}})
	sendToCore(t, fx.Bare, "refs/heads/main")
	req := gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"}
	if _, err := s.Snapshot(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, BaseBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	count := gittest.CountGit(t, onCore(t).CacheDir(repoIDOf(fx.Bare)))
	snap, err := s.Snapshot(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	snapGit := count()
	facts, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, BaseBranch: "main"}})
	if err != nil || facts[0].Err != nil {
		t.Fatal(err, facts[0].Err)
	}
	factsGit := count()
	carried := func(m map[string]gitserver.PolicyChange) (n int, diffs int) {
		for _, pc := range m {
			n++
			for _, d := range pc.Diffs {
				diffs += len(d.Added) + len(d.Removed)
			}
		}
		return n, diffs
	}
	for name, got := range map[string]struct {
		git     []string
		changes map[string]gitserver.PolicyChange
	}{"warm snapshot": {snapGit, snap.PolicyChanges}, "facts recompute": {factsGit, facts[0].PolicyChanges}} {
		for _, cmd := range got.git {
			if strings.Contains(cmd, " merge-base ") || strings.Contains(cmd, " diff ") && strings.Contains(cmd, "--numstat") {
				t.Errorf("%s ran %q for the change facts", name, cmd)
			}
		}
		n, diffs := carried(got.changes)
		if n == 0 || diffs != 0 {
			t.Errorf("%s carries %d changes with %d diff lines; want some, without diffs", name, n, diffs)
		}
		for id, pc := range got.changes {
			if pc.Key == "" {
				t.Errorf("%s: %s's change has no Key", name, id)
			}
		}
	}
	// The whole change, diffs and all, is one PolicyChange away, and its
	// Key is the one the facts carried.
	rec := facts[0].OpenReviews[0].Review
	full, err := s.PolicyChange(ctx, fixtureRepo, rec)
	if err != nil || full.Key != facts[0].PolicyChanges[rec.ReviewID].Key {
		t.Fatalf("PolicyChange(%s) = key %q, %v; want the facts' %q", rec.ReviewID, full.Key, err, facts[0].PolicyChanges[rec.ReviewID].Key)
	}
	if n, diffs := carried(map[string]gitserver.PolicyChange{"": full}); n != 1 || diffs == 0 {
		t.Errorf("PolicyChange(%s) carries no diff lines", rec.ReviewID)
	}
}
