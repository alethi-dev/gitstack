package proposal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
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

func linkedFixtureRepo() *registry.Repo {
	rec := fixtureRepo()
	rec.GitHubLink = registry.GitHubLink{Owner: "alice", Repo: "site", InstallationID: 1, MirrorEnabled: true}
	return rec
}

var requester = &users.User{ULID: aliceULID, Handle: "alice"}

// policyAt reads the policy.toml on the proposal branch, and whether
// checks.toml is still there.
func policyAt(t *testing.T, bare string) (body string, checksToml bool) {
	t.Helper()
	body = gitOut(t, bare, "cat-file", "-p", "refs/heads/"+PolicyBranch+":"+reviewpolicy.PolicyPath)
	files := gitOut(t, bare, "ls-tree", "-r", "--name-only", "refs/heads/"+PolicyBranch)
	return body, strings.Contains(files, checkpolicy.ConfigPath)
}

func TestProposePolicyEditCreates(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{})
	edit := PolicyEdit{MinLGTMs: 2, OwnersBypass: true}
	res, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester)
	if err != nil {
		t.Fatalf("ProposePolicyEdit: %v", err)
	}
	if !res.Created || res.Branch != PolicyBranch || res.OldBranchTip != "" || res.NewBranchTip == "" {
		t.Fatalf("result = %+v", res)
	}
	pending, ok, err := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
	if err != nil || !ok || pending.ReviewID != res.ReviewID {
		t.Fatalf("PendingReview = %+v, %v, %v", pending, ok, err)
	}
	if pending.AuthorULID != refs.SystemULID || pending.Origin != Origin || pending.BranchName != PolicyBranch {
		t.Fatalf("review = %+v", pending)
	}
	if pending.Title != "landing policy: min_lgtms 0 -> 2" {
		t.Fatalf("title = %q", pending.Title)
	}
	body, _ := policyAt(t, bare)
	if want := string(reviewpolicy.Render(edit.approvals(), nil, nil, reviewpolicy.Kept{})); body != strings.TrimSpace(want) {
		t.Fatalf("policy.toml =\n%s\nwant\n%s", body, want)
	}
	msg := gitOut(t, bare, "log", "-1", "--format=%B", "refs/heads/"+PolicyBranch)
	if !strings.Contains(msg, "Requested-by: alice via repo settings") {
		t.Fatalf("commit message = %q", msg)
	}
	if parent, main := gitOut(t, bare, "rev-parse", "refs/heads/"+PolicyBranch+"^"), gitOut(t, bare, "rev-parse", "refs/heads/main"); parent != main {
		t.Fatalf("parent %s != main %s", parent, main)
	}
	if main := gitOut(t, bare, "ls-tree", "--name-only", "refs/heads/main"); strings.Contains(main, ".gitstack") {
		t.Fatal("the proposal wrote main")
	}
}

// A second edit updates the same review from the pending file, and the
// title describes the whole pending change against main.
func TestProposePolicyEditAccumulatesAndRetitles(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{reviewpolicy.PolicyPath: "[approvals]\nmin_lgtms = 1\n"})
	first, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{MinLGTMs: 0, OwnersBypass: true}, requester)
	if err != nil {
		t.Fatal(err)
	}
	edit := PolicyEdit{MinLGTMs: 0, OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"lint", " build "}}
	second, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester)
	if err != nil {
		t.Fatal(err)
	}
	if second.Created || second.ReviewID != first.ReviewID || second.OldBranchTip != first.NewBranchTip {
		t.Fatalf("second = %+v; want an update of %+v", second, first)
	}
	pending, _, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
	if len(pending.Patchsets) != 2 || pending.Title != "landing policy: min_lgtms 1 -> 0, require checks build, lint" {
		t.Fatalf("pending = %d patchsets, title %q", len(pending.Patchsets), pending.Title)
	}
	body, _ := policyAt(t, bare)
	for _, want := range []string{"min_lgtms = 0", `required = ["build", "lint"]`, "enabled = true"} {
		if !strings.Contains(body, want) {
			t.Fatalf("policy.toml missing %q:\n%s", want, body)
		}
	}
	// Submitting the pending state again changes nothing.
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); !errors.Is(err, ErrNoChange) {
		t.Fatalf("repeat = %v; want ErrNoChange", err)
	}
}

// The form does not edit cla, path rules, [prune], [mirror] or [landing], so
// a policy edit carries them over.
func TestProposePolicyEditKeepsUneditedTables(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{reviewpolicy.PolicyPath: "cla = \"CLA.md\"\n\n[approvals]\nmin_lgtms = 1\n\n[[approvals.rules]]\npaths = [\"docs/**\"]\nmin_lgtms = 0\n\n[[approvals.rules]]\npaths = [\"internal/**\"]\nmin_lgtms = 3\nowner_lgtm = true\n\n[prune]\nkeep = [\"staging\", \"release/*\"]\n\n[mirror]\ngithub_managed = [\"production\"]\npull_requests = \"close\"\n\n[landing]\non_red = \"notify\"\n"})
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{MinLGTMs: 2, OwnersBypass: true}, requester); err != nil {
		t.Fatal(err)
	}
	body, _ := policyAt(t, bare)
	for _, want := range []string{`cla = "CLA.md"`, "min_lgtms = 2", "[[approvals.rules]]\npaths = [\"docs/**\"]\nmin_lgtms = 0\n", "[[approvals.rules]]\npaths = [\"internal/**\"]\nmin_lgtms = 3\nowner_lgtm = true\n", "[prune]", `keep = ["staging", "release/*"]`, "[mirror]", `github_managed = ["production"]`, `pull_requests = "close"`, "[landing]\non_red = \"notify\""} {
		if !strings.Contains(body, want) {
			t.Fatalf("policy.toml missing %q:\n%s", want, body)
		}
	}
}

func TestProposePolicyEditNoChange(t *testing.T) {
	ctx := context.Background()
	for name, files := range map[string]map[string]string{
		"no file, defaults":    {},
		"file, same rules":     {reviewpolicy.PolicyPath: "[approvals]\nmin_lgtms = 0\n"},
		"checks.toml in force": {checkpolicy.ConfigPath: "enabled = true\nrequired = [\"build\"]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			bare := seedBareFiles(t, files)
			edit := PolicyEdit{OwnersBypass: true}
			if _, ok := files[checkpolicy.ConfigPath]; ok {
				edit.ChecksEnabled, edit.ChecksRequired = true, []string{"build"}
			}
			if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); !errors.Is(err, ErrNoChange) {
				t.Fatalf("err = %v; want ErrNoChange", err)
			}
			if _, ok, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch); ok {
				t.Fatal("a no-op opened a review")
			}
		})
	}
}

// An invalid policy.toml is replaced by the form's rules.
func TestProposePolicyEditFixesInvalidFile(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{reviewpolicy.PolicyPath: "[approvals]\nmin_lgtm = 2\n"})
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{OwnersBypass: true}, requester); err != nil {
		t.Fatal(err)
	}
	pending, _, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
	if pending.Title != "landing policy: fix invalid policy.toml" {
		t.Fatalf("title = %q", pending.Title)
	}
	f, err := reviewpolicy.LoadFileAt(ctx, coreDir(t, bare), fixtureRepo(), "refs/heads/"+PolicyBranch)
	if err != nil || f.Invalid != nil || !f.HasApprovals || f.Approvals != reviewpolicy.DefaultApprovals() {
		t.Fatalf("fixed policy = %+v, %v", f, err)
	}
}

// When to write [checks]: only when the source already has one or the
// checks change, and then checks.toml goes in the same commit.
func TestProposePolicyEditChecksTable(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name         string
		rec          *registry.Repo
		files        map[string]string
		edit         PolicyEdit
		wantTable    bool
		wantChecks   bool // checks.toml still on the branch
		wantTitle    string
		wantRequired string
	}{
		{
			name:  "linked default: checks.toml names build, unchanged",
			rec:   linkedFixtureRepo(),
			files: map[string]string{checkpolicy.ConfigPath: "required = [\"build\"]\n"},
			edit:  PolicyEdit{MinLGTMs: 1, OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build"}},
			// No [checks]: the checks in force are unchanged.
			wantChecks: true, wantTitle: "landing policy: min_lgtms 0 -> 1",
		},
		{
			name:      "linked default: checks change",
			rec:       linkedFixtureRepo(),
			files:     map[string]string{checkpolicy.ConfigPath: "required = [\"build\"]\n"},
			edit:      PolicyEdit{OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build", "lint"}},
			wantTable: true, wantTitle: "landing policy: require checks build, lint", wantRequired: `["build", "lint"]`,
		},
		{
			name:       "unlinked: required names but not enabled, unchanged",
			rec:        fixtureRepo(),
			files:      map[string]string{checkpolicy.ConfigPath: "required = [\"build\"]\n"},
			edit:       PolicyEdit{MinLGTMs: 2, OwnersBypass: true, ChecksRequired: []string{"build"}},
			wantChecks: true, wantTitle: "landing policy: min_lgtms 0 -> 2",
		},
		{
			name:      "unlinked: enabling is a change",
			rec:       fixtureRepo(),
			files:     map[string]string{checkpolicy.ConfigPath: "required = [\"build\"]\n"},
			edit:      PolicyEdit{OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build"}},
			wantTable: true, wantTitle: "landing policy: require checks build", wantRequired: `["build"]`,
		},
		{
			name:      "policy.toml [checks] is always rewritten",
			rec:       fixtureRepo(),
			files:     map[string]string{reviewpolicy.PolicyPath: "[checks]\nrequired = [\"build\"]\nenabled = true\n"},
			edit:      PolicyEdit{MinLGTMs: 1, OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build"}},
			wantTable: true, wantTitle: "landing policy: min_lgtms 0 -> 1", wantRequired: `["build"]`,
		},
		{
			name: "turning checks off",
			rec:  fixtureRepo(),
			files: map[string]string{
				reviewpolicy.PolicyPath: "[checks]\nenabled = true\nrequired = [\"build\"]\n",
				checkpolicy.ConfigPath:  "enabled = true\nrequired = [\"old\"]\n",
			},
			edit:      PolicyEdit{OwnersBypass: true, ChecksRequired: []string{"build"}},
			wantTable: true, wantTitle: "landing policy: stop requiring checks", wantRequired: `["build"]`,
		},
		{
			name:      "invalid checks.toml is replaced",
			rec:       fixtureRepo(),
			files:     map[string]string{checkpolicy.ConfigPath: "enabled = definitely\n"},
			edit:      PolicyEdit{OwnersBypass: true},
			wantTable: true, wantTitle: "landing policy: fix invalid checks.toml", wantRequired: `[]`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bare := seedBareFiles(t, tt.files)
			if _, err := ProposePolicyEdit(ctx, gitFor(bare), tt.rec, tt.edit, requester); err != nil {
				t.Fatalf("ProposePolicyEdit: %v", err)
			}
			body, checksToml := policyAt(t, bare)
			if hasTable := strings.Contains(body, "[checks]"); hasTable != tt.wantTable {
				t.Fatalf("[checks] written = %v; want %v\n%s", hasTable, tt.wantTable, body)
			}
			if tt.wantTable && !strings.Contains(body, "required = "+tt.wantRequired) {
				t.Fatalf("policy.toml required want %s:\n%s", tt.wantRequired, body)
			}
			if checksToml != tt.wantChecks {
				t.Fatalf("checks.toml on the branch = %v; want %v", checksToml, tt.wantChecks)
			}
			pending, _, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
			if pending.Title != tt.wantTitle {
				t.Fatalf("title = %q; want %q", pending.Title, tt.wantTitle)
			}
			// The proposal is exactly the form's rules.
			f, err := reviewpolicy.LoadFileAt(ctx, coreDir(t, bare), tt.rec, "refs/heads/"+PolicyBranch)
			if err != nil || f.Invalid != nil || f.Approvals != tt.edit.approvals() || !checksEqual(f.Checks, tt.edit.checks()) {
				t.Fatalf("policy at the proposal = %+v, %v; want %+v %+v", f, err, tt.edit.approvals(), tt.edit.checks())
			}
		})
	}
}

// The form does not edit [checks] dispatch, so an edit keeps it.
func TestProposePolicyEditKeepsDispatch(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{reviewpolicy.PolicyPath: "[checks]\nenabled = true\nrequired = [\"build\"]\ndispatch = \"ci.yml\"\n"})
	edit := PolicyEdit{MinLGTMs: 1, OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build", "lint"}}
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); err != nil {
		t.Fatal(err)
	}
	f, err := reviewpolicy.LoadFileAt(ctx, coreDir(t, bare), fixtureRepo(), "refs/heads/"+PolicyBranch)
	if err != nil || f.Invalid != nil || f.Checks.Dispatch != "ci.yml" || strings.Join(f.Checks.Required, ",") != "build,lint" {
		t.Fatalf("policy at the proposal = %+v, %v; want dispatch ci.yml kept", f.Checks, err)
	}
}

// A pending proposal that deleted checks.toml keeps it deleted when the
// next edit is built on main again.
func TestProposePolicyEditKeepsChecksTomlDeleted(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{checkpolicy.ConfigPath: "enabled = true\nrequired = [\"build\"]\n"})
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"lint"}}, requester); err != nil {
		t.Fatal(err)
	}
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{MinLGTMs: 1, OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"lint"}}, requester); err != nil {
		t.Fatal(err)
	}
	if _, checksToml := policyAt(t, bare); checksToml {
		t.Fatal("checks.toml came back on the second edit")
	}
	pending, _, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
	if pending.Title != "landing policy: min_lgtms 0 -> 1, require checks lint" {
		t.Fatalf("title = %q", pending.Title)
	}
}

// starPolicy is a policy.star that compiles.
const starPolicy = "def review(r):\n    return [lgtms(1)]\n"

// Beside a policy.star the form edits only owners_bypass and
// require_fixes: the proposal writes [approvals] with owners_bypass alone,
// keeps the [checks] enabled and dispatch it found, and stays valid.
func TestProposePolicyEditBesideScript(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{
		".gitstack/policy.star": starPolicy,
		reviewpolicy.PolicyPath: "[checks]\nenabled = true\ndispatch = \"ci.yml\"\n\n[approvals]\nowners_bypass = true\n\n[prune]\nkeep = [\"release/*\"]\n",
	})
	edit := PolicyEdit{OwnersBypass: false, RequireFixes: true}
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); err != nil {
		t.Fatalf("ProposePolicyEdit: %v", err)
	}
	body, _ := policyAt(t, bare)
	for _, bad := range []string{"min_lgtms", "require_requested_reviewers", "required =", "cla ="} {
		if strings.Contains(body, bad) {
			t.Errorf("policy.toml beside policy.star has %q:\n%s", bad, body)
		}
	}
	for _, want := range []string{"owners_bypass = false", "enabled = true", `dispatch = "ci.yml"`, `keep = ["release/*"]`, "require_fixes = true"} {
		if !strings.Contains(body, want) {
			t.Errorf("policy.toml lacks %q:\n%s", want, body)
		}
	}
	pending, _, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch)
	if pending.Title != "landing policy: owners_bypass true -> false, require_fixes false -> true" {
		t.Errorf("title = %q", pending.Title)
	}
	f, err := reviewpolicy.LoadFileAt(ctx, coreDir(t, bare), fixtureRepo(), "refs/heads/"+PolicyBranch)
	if err != nil || f.Invalid != nil || !f.HasScript() || f.Approvals.OwnersBypass || !f.RequireFixes || f.Checks.Dispatch != "ci.yml" {
		t.Fatalf("policy at the proposal = %+v, %v", f, err)
	}
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); !errors.Is(err, ErrNoChange) {
		t.Fatalf("repeat = %v; want ErrNoChange", err)
	}
}

// The server refuses to write a rule policy.star decides, whatever the
// form sent.
func TestProposePolicyEditRefusesRulesBesideScript(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{".gitstack/policy.star": starPolicy})
	for name, edit := range map[string]PolicyEdit{
		"min_lgtms":                   {MinLGTMs: 2, OwnersBypass: true},
		"require_requested_reviewers": {RequireRequestedReviewers: true, OwnersBypass: true},
		"checks required":             {OwnersBypass: true, ChecksEnabled: true, ChecksRequired: []string{"build"}},
	} {
		if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), edit, requester); !errors.Is(err, ErrScriptPolicyEdit) || !errors.Is(err, ErrBadPolicyEdit) {
			t.Errorf("%s: err = %v; want ErrScriptPolicyEdit", name, err)
		}
	}
	if _, ok, _ := PendingReview(ctx, gitFor(bare), fixtureRepo(), PolicyBranch); ok {
		t.Fatal("a refused edit opened a review")
	}
}

// A policy.star that does not compile leaves policy.toml unreadable, so
// the form can't rewrite it without dropping tables.
func TestProposePolicyEditRefusesBrokenScript(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [lgtms(\n",
		reviewpolicy.PolicyPath: "[prune]\nkeep = [\"release/*\"]\n",
	})
	if _, err := ProposePolicyEdit(ctx, gitFor(bare), fixtureRepo(), PolicyEdit{RequireFixes: true}, requester); !errors.Is(err, ErrScriptInvalid) {
		t.Fatalf("err = %v; want ErrScriptInvalid", err)
	}
}

func TestProposePolicyEditRejectsOutOfRange(t *testing.T) {
	bare := seedBareFiles(t, map[string]string{})
	for _, n := range []int{-1, reviewpolicy.MaxMinLGTMs + 1} {
		if _, err := ProposePolicyEdit(context.Background(), gitFor(bare), fixtureRepo(), PolicyEdit{MinLGTMs: n}, requester); !errors.Is(err, ErrBadPolicyEdit) {
			t.Fatalf("min_lgtms %d = %v; want ErrBadPolicyEdit", n, err)
		}
	}
}

func TestProposePolicyEditNoBaseCommit(t *testing.T) {
	bare := repotest.Path(t.TempDir(), "alice", "site")
	mustRun(t, "", "git", "init", "--bare", "--initial-branch=main", bare)
	storeOnCore(t, bare)
	if _, err := ProposePolicyEdit(context.Background(), gitFor(bare), fixtureRepo(), PolicyEdit{MinLGTMs: 1}, requester); !errors.Is(err, ErrNoBaseCommit) {
		t.Fatalf("err = %v; want ErrNoBaseCommit", err)
	}
}
