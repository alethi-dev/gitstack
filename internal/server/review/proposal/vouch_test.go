package proposal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

var (
	requester = &users.User{ULID: aliceULID, Handle: "alice"}
	wren      = &users.User{ULID: bobULID, Handle: "wren"}
)

// seedBareFiles builds a bare repo whose main holds one commit with files
// (path to body) beside a README.
func seedBareFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	bare := repotest.Path(dir, "alice", "site")
	work := filepath.Join(dir, "work")
	mustRun(t, "", "git", "init", "--bare", bare)
	mustRun(t, "", "git", "init", work)
	mustRun(t, work, "git", "config", "user.email", "test@example.com")
	mustRun(t, work, "git", "config", "user.name", "Test")
	files["README.md"] = "hi\n"
	for path, body := range files {
		if err := os.MkdirAll(filepath.Join(work, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, work, "git", "add", "-f", path)
	}
	mustRun(t, work, "git", "commit", "-m", "seed")
	mustRun(t, work, "git", "push", bare, "HEAD:refs/heads/main")
	mustRun(t, bare, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	storeOnCore(t, bare)
	return bare
}

func listAt(t *testing.T, bare, branch, path string) string {
	t.Helper()
	return gitOut(t, bare, "cat-file", "-p", "refs/heads/"+branch+":"+path)
}

// A vouch is a review authored by the writer who asked, on their own
// reserved branch, and their later edits accumulate into it, retitled to
// say what the whole change does.
func TestProposeVouchEditAccumulates(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{".github/VOUCHED.td": "# Trust\nmitchellh\n"})
	git, rec := gitFor(bare), fixtureRepo()
	first, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:alice"), Details: "first PR"}, wren)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created || first.Branch != "settings/vouch-wren" {
		t.Fatalf("result = %+v", first)
	}
	pending, ok, err := PendingReview(ctx, git, rec, first.Branch)
	if err != nil || !ok {
		t.Fatalf("PendingReview: %v %v", ok, err)
	}
	if pending.AuthorULID != wren.ULID || pending.Title != "Vouch for alice" {
		t.Fatalf("review = author %s, title %q; want wren's, \"Vouch for alice\"", pending.AuthorULID, pending.Title)
	}
	second, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchDenounce, Entry: trustdown.ParseHandle("gitstack:bob"), Details: "spam"}, wren)
	if err != nil {
		t.Fatal(err)
	}
	if second.Created || second.ReviewID != first.ReviewID {
		t.Fatalf("second edit = %+v; want it added to %s", second, first.ReviewID)
	}
	pending, _, _ = PendingReview(ctx, git, rec, first.Branch)
	if pending.Title != "Vouch for alice, denounce gitstack:bob" {
		t.Errorf("title = %q", pending.Title)
	}
	if got := listAt(t, bare, first.Branch, ".github/VOUCHED.td"); got != "# Trust\ngithub:alice first PR\n-gitstack:bob spam\nmitchellh" {
		t.Errorf("list =\n%s", got)
	}
	// Another writer's edit is a review of its own.
	other, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:carol")}, requester)
	if err != nil || !other.Created || other.ReviewID == first.ReviewID || other.Branch != "settings/vouch-alice" {
		t.Fatalf("alice's edit = %+v, %v", other, err)
	}
}

func TestProposeVouchEditRefusesNoOps(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{"VOUCHED.td": "alice\n-github:bob\ngitstack:carol\n"})
	git, rec := gitFor(bare), fixtureRepo()
	for _, tc := range []struct {
		name string
		edit VouchEdit
		want error
	}{
		{"vouch for the vouched", VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:alice")}, ErrAlreadyVouched},
		{"vouched under another name", VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:carol-gh"), Also: []trustdown.Handle{trustdown.ParseHandle("gitstack:carol")}}, ErrAlreadyVouched},
		{"denounce the denounced", VouchEdit{Action: VouchDenounce, Entry: trustdown.ParseHandle("github:bob")}, ErrAlreadyDenounced},
		{"remove the unlisted", VouchEdit{Action: VouchRemove, Entry: trustdown.ParseHandle("github:dan")}, ErrNotListed},
		{"reason on two lines", VouchEdit{Action: VouchDenounce, Entry: trustdown.ParseHandle("github:dan"), Details: "x\n-github:victim"}, ErrBadVouchEdit},
		{"no platform", VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("dan")}, ErrBadVouchEdit},
		{"denounce prefix in a name", VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:-dan")}, ErrBadVouchEdit},
		{"space in a name", VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:da n")}, ErrBadVouchEdit},
	} {
		if _, err := ProposeVouchEdit(ctx, git, rec, tc.edit, wren); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v; want %v", tc.name, err, tc.want)
		}
	}
	if _, ok, _ := PendingReview(ctx, git, rec, VouchBranch("wren")); ok {
		t.Error("a refused edit opened a review")
	}
}

// A vouch replaces a denounce under the person's other name, so the
// vouch is never left behind it; a remove drops every name.
func TestProposeVouchEditReplacesOtherNames(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{"VOUCHED.td": "-gitstack:carol old\nzed\n"})
	git, rec := gitFor(bare), fixtureRepo()
	res, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:carol-gh"), Also: []trustdown.Handle{trustdown.ParseHandle("gitstack:carol")}}, wren)
	if err != nil {
		t.Fatal(err)
	}
	if got := listAt(t, bare, res.Branch, "VOUCHED.td"); got != "github:carol-gh\nzed" {
		t.Errorf("list = %q", got)
	}
	pending, _, _ := PendingReview(ctx, git, rec, res.Branch)
	if pending.Title != "Vouch for carol-gh, remove gitstack:carol" {
		t.Errorf("title = %q", pending.Title)
	}
}

// With no list anywhere, the first one goes where [vouch] names, else
// under .github.
func TestProposeVouchEditNewList(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{})
	res, err := ProposeVouchEdit(ctx, gitFor(bare), fixtureRepo(), VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("gitstack:bob")}, wren)
	if err != nil {
		t.Fatal(err)
	}
	if got := listAt(t, bare, res.Branch, reviewpolicy.VouchWritePath); got != "gitstack:bob" {
		t.Errorf("new list = %q", got)
	}
}

func TestProposeVouchEditNamedList(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{reviewpolicy.PolicyPath: "[vouch]\nfile = \"docs/TRUST.td\"\n"})
	res, err := ProposeVouchEdit(ctx, gitFor(bare), fixtureRepo(), VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("gitstack:bob")}, wren)
	if err != nil {
		t.Fatal(err)
	}
	if got := listAt(t, bare, res.Branch, "docs/TRUST.td"); got != "gitstack:bob" {
		t.Errorf("named list = %q", got)
	}
}

// Turning vouch on is one review that adds [vouch] and vouches for the
// contributors already at work, keeping the rest of the policy. Like any
// vouch review it is the asking writer's, on their own branch, and their
// later vouches add to it.
func TestProposeVouchOn(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{
		reviewpolicy.PolicyPath: "[checks]\nenabled = true\ndispatch = \"ci.yml\"\n\n[landing]\non_red = \"notify\"\n",
		"VOUCHED.td":            "gitstack:carol\n",
	})
	git, rec := gitFor(bare), fixtureRepo()
	on := VouchOn{Require: []string{reviewpolicy.VouchLanes}, Request: "#1",
		Seed: []trustdown.Handle{trustdown.ParseHandle("github:alice-gh"), trustdown.ParseHandle("gitstack:carol"), trustdown.ParseHandle("gitstack:bob")}}
	res, err := ProposeVouchOn(ctx, git, rec, on, requester)
	if err != nil {
		t.Fatal(err)
	}
	if res.Branch != VouchBranch(requester.Handle) {
		t.Fatalf("branch = %s; want the writer's vouch branch", res.Branch)
	}
	body := gitOut(t, bare, "cat-file", "-p", "refs/heads/"+res.Branch+":"+reviewpolicy.PolicyPath)
	f := reviewpolicy.FileFromBodies([]byte(body), nil, rec)
	if f.Invalid != nil || f.ChecksEnabledKey() == nil || f.Checks.Dispatch != "ci.yml" || f.OnRed != reviewpolicy.OnRedNotify {
		t.Fatalf("policy lost its settings:\n%s\n%v", body, f.Invalid)
	}
	if !f.HasVouch || f.VouchInvalid != nil || !f.Vouch.Requires(reviewpolicy.VouchLanes) || f.Vouch.Requires(reviewpolicy.VouchIssues) || f.Vouch.Request != "#1" {
		t.Fatalf("vouch = %+v (%v)", f.Vouch, f.VouchInvalid)
	}
	if got := listAt(t, bare, res.Branch, "VOUCHED.td"); got != "github:alice-gh\ngitstack:bob\ngitstack:carol" {
		t.Errorf("seeded list = %q", got)
	}
	pending, _, _ := PendingReview(ctx, git, rec, res.Branch)
	if pending.AuthorULID != requester.ULID {
		t.Errorf("author = %s; want the writer who asked, %s", pending.AuthorULID, requester.ULID)
	}
	if pending.Title != "Require a vouch for lane stacks, vouch for alice-gh, gitstack:bob" {
		t.Errorf("title = %q", pending.Title)
	}
	if _, err := ProposeVouchOn(ctx, git, rec, on, requester); !errors.Is(err, ErrVouchOn) {
		t.Errorf("second switch-on = %v; want ErrVouchOn (the pending review already has [vouch])", err)
	}
	if _, err := ProposeVouchOn(ctx, git, rec, VouchOn{Require: []string{"prs"}}, requester); !errors.Is(err, ErrBadVouchEdit) {
		t.Errorf("bad surface = %v", err)
	}
	// A later vouch joins the same review, which still says it turns the
	// gate on.
	if _, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("gitstack:dan")}, requester); err != nil {
		t.Fatal(err)
	}
	pending, _, _ = PendingReview(ctx, git, rec, res.Branch)
	if pending.Title != "Require a vouch for lane stacks, vouch for alice-gh, gitstack:bob, gitstack:dan" {
		t.Errorf("title after a vouch = %q", pending.Title)
	}
	tip := pending.Patchsets[len(pending.Patchsets)-1].TipSHA
	base := gitOut(t, bare, "rev-parse", "refs/heads/main")
	c, err := DescribeVouchReview(ctx, git, rec, tip, base, nil)
	if err != nil || !c.TurnsOn || !slices.Equal(c.Require, []string{reviewpolicy.VouchLanes}) || len(c.Vouch) != 3 {
		t.Errorf("DescribeVouchReview = %+v, %v; want it to turn the gate on for lanes, vouching three", c, err)
	}
}

// Titles name people by their GitStack handle when the namer knows them,
// and a person's other name dropped beside their new entry is not named
// twice.
func TestVouchTitlesUseHandles(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{"VOUCHED.td": "-gitstack:carol old\n"})
	git, rec := gitFor(bare), fixtureRepo()
	name := Namer(func(_ context.Context, lines []trustdown.Line) ([]string, error) {
		out := make([]string, len(lines))
		for i, l := range lines {
			switch l.Username {
			case "carol", "carol-gh":
				out[i] = "@carol"
			default:
				out[i] = l.Handle().String()
			}
		}
		return out, nil
	})
	res, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("github:carol-gh"),
		Also: []trustdown.Handle{trustdown.ParseHandle("gitstack:carol")}, Name: name}, wren)
	if err != nil {
		t.Fatal(err)
	}
	pending, _, _ := PendingReview(ctx, git, rec, res.Branch)
	if pending.Title != "Vouch for @carol" {
		t.Errorf("title = %q; want \"Vouch for @carol\"", pending.Title)
	}
}

// A writer's pending vouches survive their switch-on joining the same
// review, seeds or none.
func TestProposeVouchOnKeepsPendingVouches(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{"VOUCHED.td": "gitstack:carol\n"})
	git, rec := gitFor(bare), fixtureRepo()
	res, err := ProposeVouchEdit(ctx, git, rec, VouchEdit{Action: VouchAdd, Entry: trustdown.ParseHandle("gitstack:dan")}, requester)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ProposeVouchOn(ctx, git, rec, VouchOn{Require: []string{reviewpolicy.VouchLanes}}, requester); err != nil {
		t.Fatal(err)
	}
	if got := listAt(t, bare, res.Branch, "VOUCHED.td"); got != "gitstack:carol\ngitstack:dan" {
		t.Errorf("list = %q; want dan's vouch kept", got)
	}
	pending, _, _ := PendingReview(ctx, git, rec, res.Branch)
	if pending.Title != "Require a vouch for lane stacks, vouch for gitstack:dan" {
		t.Errorf("title = %q", pending.Title)
	}
}
