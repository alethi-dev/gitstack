package policy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var (
	unlinkedRepo = &registry.Repo{DefaultBranch: "main"}
	linkedRepo   = &registry.Repo{DefaultBranch: "main", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "demo", InstallationID: 1, MirrorEnabled: true}}
)

func TestLoadFileNoFilesIsDefault(t *testing.T) {
	bare := initBare(t)
	// Unborn base branch.
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatalf("LoadFile unborn: %v", err)
	}
	if f.Checks.Enabled || f.ChecksSource != "" || f.PolicyExists || f.Invalid != nil || f.Approvals != DefaultApprovals() {
		t.Fatalf("unborn branch policy = %+v; want defaults", f)
	}
	commitFile(t, bare, "README.md", "hi\n")
	f, err = LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.Checks.Enabled || f.PolicyExists || f.Approvals != DefaultApprovals() {
		t.Fatalf("no files = %+v, %v; want defaults", f, err)
	}
	if d := DefaultApprovals(); d.MinLGTMs != 0 || d.RequireRequestedReviewers || !d.OwnersBypass {
		t.Fatalf("DefaultApprovals = %+v; want no LGTM needed, owners bypass", d)
	}
}

func TestLoadFileChecksTomlFallback(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, checkpolicy.ConfigPath, "required = [\"build\", \"test\"]\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || !f.Checks.Enabled || strings.Join(f.Checks.Required, ",") != "build,test" || f.ChecksSource != checkpolicy.ConfigPath {
		t.Fatalf("checks.toml only = %+v, %v", f, err)
	}
	if f, _ := LoadFile(context.Background(), bare, unlinkedRepo); f.Checks.Enabled {
		t.Fatalf("unlinked with required but no enabled key = %+v", f.Checks)
	}
	// policy.toml without [checks] keeps checks.toml in force.
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 2\n")
	f, err = LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.ChecksSource != checkpolicy.ConfigPath || f.ChecksTomlIgnored || !f.Checks.Enabled {
		t.Fatalf("policy.toml without [checks] = %+v, %v", f, err)
	}
	if !f.HasApprovals || f.Approvals.MinLGTMs != 2 || !f.Approvals.OwnersBypass || f.Approvals.RequireRequestedReviewers {
		t.Fatalf("approvals = %+v; want min 2, other keys default", f.Approvals)
	}
}

func TestLoadFilePolicyChecksWin(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, checkpolicy.ConfigPath, "enabled = true\nrequired = [\"old\"]\n")
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = true\nrequired = [\"lint\", \"build-and-test\"]\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.ChecksSource != PolicyPath || !f.ChecksTomlIgnored || strings.Join(f.Checks.Required, ",") != "build-and-test,lint" {
		t.Fatalf("both files = %+v; want policy.toml checks, checks.toml ignored", f)
	}
	if f.HasApprovals || f.Approvals != DefaultApprovals() {
		t.Fatalf("no [approvals] table = %+v; want defaults", f.Approvals)
	}
	// An explicit disable in policy.toml turns checks.toml's gate off.
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = false\n")
	if f, _ := LoadFile(context.Background(), bare, unlinkedRepo); f.Checks.Enabled || f.ChecksSource != PolicyPath {
		t.Fatalf("policy.toml disable = %+v", f)
	}
}

func TestLoadFileEmptyChecksTableIsAbsent(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, checkpolicy.ConfigPath, "required = [\"build\"]\n")
	commitFile(t, bare, PolicyPath, "[checks]\n\n[approvals]\nmin_lgtms = 1\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.ChecksSource != checkpolicy.ConfigPath || f.ChecksTomlIgnored || !f.Checks.Enabled || strings.Join(f.Checks.Required, ",") != "build" {
		t.Fatalf("empty [checks] table = %+v; want checks.toml still in force", f)
	}
	// Setting either key makes the table count.
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = []\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.ChecksSource != PolicyPath || !f.ChecksTomlIgnored || f.Checks.Enabled {
		t.Fatalf("[checks] with required = [] = %+v; want policy.toml in force (no required names, so off)", f)
	}
}

// [checks] dispatch names the workflow GitStack starts; it counts as a key
// that makes the table supersede checks.toml, and a value that is not a
// bare workflow file name makes policy.toml invalid.
func TestLoadFileChecksDispatch(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = [\"build\"]\ndispatch = \"ci.yml\"\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.Invalid != nil || f.Checks.Dispatch != "ci.yml" || !f.Checks.Enabled {
		t.Fatalf("dispatch = %+v; want ci.yml with checks on", f)
	}
	commitFile(t, bare, checkpolicy.ConfigPath, "required = [\"old\"]\n")
	commitFile(t, bare, PolicyPath, "[checks]\ndispatch = \"ci.yml\"\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.ChecksSource != PolicyPath || !f.ChecksTomlIgnored || f.Checks.Dispatch != "ci.yml" {
		t.Fatalf("dispatch-only [checks] = %+v; want policy.toml in force", f)
	}
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = [\"build\"]\ndispatch = \".github/workflows/ci.yml\"\n")
	f, err = LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), "checks.dispatch") {
		t.Fatalf("dispatch path: Invalid = %v; want a checks.dispatch error", f.Invalid)
	}
}

// A required name may be pinned to a connector kind; one that names the
// kind and no check makes policy.toml invalid.
func TestLoadFileChecksPinnedNames(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = [\"test\", \"buildkite:deploy\"]\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("LoadFile = %+v, %v", f, err)
	}
	if got := strings.Join(f.Checks.Required, ","); got != "buildkite:deploy,test" {
		t.Fatalf("required = %q", got)
	}
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = [\"buildkite:\"]\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.Invalid == nil || !strings.Contains(f.Invalid.Error(), "names no check") {
		t.Fatalf("Invalid = %v; want a names-no-check error", f.Invalid)
	}
}

// A repo with a CI integration and no GitHub mirror has checks on by
// default once required names are set, as a mirrored repo does.
func TestLoadFileChecksDefaultOnWithCIIntegration(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[checks]\nrequired = [\"buildkite:deploy\"]\n")
	withCI := *unlinkedRepo
	withCI.CIIntegrations = 1
	if f, err := LoadFile(context.Background(), bare, &withCI); err != nil || !f.Checks.Enabled {
		t.Fatalf("with a CI integration: checks = %+v, %v; want enabled", f.Checks, err)
	}
	if f, err := LoadFile(context.Background(), bare, unlinkedRepo); err != nil || f.Checks.Enabled {
		t.Fatalf("with no CI: checks = %+v, %v; want disabled", f.Checks, err)
	}
}

func TestLoadFileApprovals(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 0\nrequire_requested_reviewers = true\nowners_bypass = false\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("LoadFile = %+v, %v", f, err)
	}
	want := Approvals{MinLGTMs: 0, RequireRequestedReviewers: true, OwnersBypass: false}
	if f.Approvals != want || f.ChecksSource != "" || f.Checks.Enabled {
		t.Fatalf("approvals = %+v, checks %+v; want %+v and no checks", f.Approvals, f.Checks, want)
	}
}

func TestLoadFilePruneKeep(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 1\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.PruneKeep != nil || f.PruneKeeps("staging") {
		t.Fatalf("no [prune] table = %+v, %v; want nothing kept", f, err)
	}
	commitFile(t, bare, PolicyPath, "[prune]\nkeep = [\"staging\", \"release/*\"]\n")
	f, err = LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.Invalid != nil || strings.Join(f.PruneKeep, ",") != "staging,release/*" {
		t.Fatalf("[prune] table = %+v, %v", f, err)
	}
	if f.HasApprovals || f.Approvals != DefaultApprovals() {
		t.Fatalf("a [prune]-only file changed approvals: %+v", f.Approvals)
	}
	for branch, want := range map[string]bool{
		"staging":        true,
		"release/1.2":    true,
		"release/1/hot":  false, // * does not cross a slash
		"staging-old":    false,
		"feature/stage1": false,
	} {
		if got := f.PruneKeeps(branch); got != want {
			t.Errorf("PruneKeeps(%q) = %v; want %v", branch, got, want)
		}
	}
}

func TestLoadFileInvalidPolicy(t *testing.T) {
	for _, tt := range []struct {
		name, body, wantErr string
	}{
		{"toml syntax", "[approvals\nmin_lgtms = 2\n", "line 1"},
		{"out of range", "[approvals]\nmin_lgtms = 11\n", "between 0 and 10"},
		{"negative", "[approvals]\nmin_lgtms = -1\n", "between 0 and 10"},
		{"wrong type", "[approvals]\nmin_lgtms = \"2\"\n", PolicyPath},
		{"float", "[approvals]\nmin_lgtms = 1.5\n", PolicyPath},
		{"unknown key", "[approvals]\nmin_lgtm = 2\n", "unknown key approvals.min_lgtm"},
		{"unknown table", "[paths]\nprotected = [\"x\"]\n", "unknown key paths"},
		{"unknown prune key", "[prune]\nprotect = [\"staging\"]\n", "unknown key prune.protect"},
		{"bad prune glob", "[prune]\nkeep = [\"release/[\"]\n", `invalid glob "release/["`},
		{"empty prune glob", "[prune]\nkeep = [\"\"]\n", `invalid glob ""`},
		{"unknown on_red", "[landing]\non_red = \"rollback\"\n", `landing.on_red must be "revert" or "notify", got "rollback"`},
		{"test_first not built", "[landing]\non_red = \"test_first\"\n", `"test_first" (land only after CI passes on the exact result) is not supported yet`},
		{"unknown landing key", "[landing]\nretries = 2\n", "unknown key landing.retries"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bare := initBare(t)
			commitFile(t, bare, checkpolicy.ConfigPath, "enabled = true\nrequired = [\"build\"]\n")
			commitFile(t, bare, PolicyPath, tt.body)
			f, err := LoadFile(context.Background(), bare, unlinkedRepo)
			if err != nil {
				t.Fatalf("LoadFile: %v; an invalid policy.toml is reported in File.Invalid", err)
			}
			if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), tt.wantErr) || !strings.Contains(f.Invalid.Error(), PolicyPath) {
				t.Fatalf("Invalid = %v; want it to name %s and mention %q", f.Invalid, PolicyPath, tt.wantErr)
			}
			if f.Approvals != DefaultApprovals() || f.ChecksSource != checkpolicy.ConfigPath || !f.Checks.Enabled || f.PruneKeep != nil {
				t.Fatalf("invalid policy = %+v; want default approvals and checks.toml checks", f)
			}
			if f.OnRed != OnRedNotify || f.HasLanding {
				t.Fatalf("invalid policy on_red = %q (has %v); want notify, so nothing is reverted on a rule nobody can read", f.OnRed, f.HasLanding)
			}
		})
	}
}

func TestLoadFileInvalidChecksTomlFailsClosed(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, checkpolicy.ConfigPath, "enabled = definitely\n")
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 2\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	var ce *ChecksConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("LoadFile with invalid checks.toml = %v; want a ChecksConfigError", err)
	}
	if f.Approvals.MinLGTMs != 2 || f.Checks.Enabled {
		t.Fatalf("policy returned with the checks error = %+v; want approvals filled, checks off", f)
	}
	// policy.toml's [checks] supersedes it, so the broken file is not read.
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = false\n")
	if _, err := LoadFile(context.Background(), bare, unlinkedRepo); err != nil {
		t.Fatalf("LoadFile with superseded broken checks.toml: %v", err)
	}
}

func TestLoadFileAbsentConfigWithFileInCwd(t *testing.T) {
	// git reports a path missing from a rev as "exists on disk, but not in
	// '<rev>'" when the relative path is present in the process cwd. The
	// sandbox server runs from a checkout of this repo, so LoadFile must
	// never read the policy from disk.
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hello\n")
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, ".gitstack"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{checkpolicy.ConfigPath, PolicyPath} {
		if err := os.WriteFile(filepath.Join(cwd, p), []byte("[checks]\nenabled = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(cwd)
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil {
		t.Fatalf("LoadFile with config in cwd but not in rev: %v", err)
	}
	if f.Checks.Enabled || f.PolicyExists || f.ChecksSource != "" {
		t.Fatalf("policy leaked from on-disk file: %+v", f)
	}
}

// The landing policy files are owner-controlled; owners.toml no longer is,
// since grants are database rows and the file grants nothing.
func TestReviewTouchesOwnersFileCoversPolicyToml(t *testing.T) {
	controlled := map[string]bool{}
	for _, q := range OwnerControlledPaths {
		controlled[q] = true
	}
	for _, p := range []string{PolicyPath, checkpolicy.ConfigPath} {
		if !controlled[p] {
			t.Errorf("OwnerControlledPaths is missing %s", p)
		}
	}
	if controlled[LegacyOwnersPath] {
		t.Errorf("OwnerControlledPaths still holds %s", LegacyOwnersPath)
	}
}

func initBare(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "repo.git")
	// Pin the branch: with init.defaultBranch unset, repeated commitFile
	// clones would otherwise commit on an unborn master.
	run(t, "", "git", "init", "--bare", "-b", "main", bare)
	return bare
}

func commitFile(t *testing.T, bare, name, body string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	run(t, "", "git", "clone", bare, work)
	run(t, work, "git", "config", "user.name", "Test")
	run(t, work, "git", "config", "user.email", "test@example.com")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(work, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, work, "git", "add", name)
	run(t, work, "git", "commit", "-m", "config")
	run(t, work, "git", "push", "origin", "HEAD:main")
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	c := exec.Command(name, args...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func TestReviewTouchesOwnersFileDetectsPolicyToml(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	base := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "src/main.go", "package main\n")
	plain := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 2\n")
	withPolicy := revParse(t, bare, "refs/heads/main")
	ctx := context.Background()
	for _, tt := range []struct {
		name      string
		base, tip string
		want      bool
	}{
		{"plain change", base, plain, false},
		{"policy change", plain, withPolicy, true},
		{"policy change, memoized", plain, withPolicy, true},
	} {
		rev := &store.Review{ReviewID: "R1", BaseBranch: "main",
			Patchsets: []store.Patchset{{Num: 1, BaseSHA: tt.base, TipSHA: tt.tip}}}
		got, err := ReviewTouchesOwnersFile(ctx, bare, rev)
		if err != nil || got != tt.want {
			t.Errorf("%s: ReviewTouchesOwnersFile = %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
}

func revParse(t *testing.T, bare, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", rev).Output()
	if err != nil {
		t.Fatalf("rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

func TestLoadFileGitHubManaged(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[mirror]\ngithub_managed = [\"production\", \"deploy/*\"]\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("[mirror] table = %+v, %v", f, err)
	}
	for branch, want := range map[string]bool{
		"production": true, "deploy/eu": true, "deploy/eu/x": false, "main": false, "productions": false,
	} {
		if got := f.GitHubManaged(branch); got != want {
			t.Errorf("GitHubManaged(%q) = %v; want %v", branch, got, want)
		}
	}
}

// The default branch can't be GitHub-managed: every stack lands into it.
// Matching it, by name or glob, makes the whole file invalid like any other
// bad rule, and so do malformed globs and unknown [mirror] keys.
func TestLoadFileGitHubManagedInvalid(t *testing.T) {
	for _, tt := range []struct{ name, body, wantErr string }{
		{"default branch", "[mirror]\ngithub_managed = [\"main\"]\n", `matches the default branch "main"`},
		{"default by glob", "[mirror]\ngithub_managed = [\"*\"]\n", `matches the default branch "main"`},
		{"bad glob", "[mirror]\ngithub_managed = [\"deploy/[\"]\n", `invalid glob "deploy/["`},
		{"unknown key", "[mirror]\nmanaged = [\"x\"]\n", "unknown key mirror.managed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bare := initBare(t)
			commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 2\n"+tt.body)
			f, err := LoadFile(context.Background(), bare, unlinkedRepo)
			if err != nil {
				t.Fatal(err)
			}
			if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), tt.wantErr) {
				t.Fatalf("Invalid = %v; want it to mention %q", f.Invalid, tt.wantErr)
			}
			if f.Approvals != DefaultApprovals() {
				t.Fatalf("invalid policy kept rules: %+v", f)
			}
			if f.GitHubManaged("main") {
				t.Fatal("the default branch reads as GitHub-managed")
			}
		})
	}
}

// An invalid policy.toml drops its rules, but the github_managed list (its
// well-formed globs) is recovered, so a typo elsewhere can't let GitStack
// push over a branch GitHub owns. Unparseable TOML recovers nothing.
func TestLoadFileGitHubManagedSurvivesInvalidFile(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		managed    bool
	}{
		{"unknown key elsewhere", "[approvals]\nmin_lgtm = 2\n\n[mirror]\ngithub_managed = [\"production\"]\n", true},
		{"out of range", "[approvals]\nmin_lgtms = 99\n\n[mirror]\ngithub_managed = [\"production\"]\n", true},
		{"bad glob beside", "[mirror]\ngithub_managed = [\"production\", \"deploy/[\"]\n", true},
		{"default branch beside", "[mirror]\ngithub_managed = [\"main\", \"production\"]\n", true},
		{"unparseable", "[mirror\ngithub_managed = [\"production\"]\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bare := initBare(t)
			commitFile(t, bare, PolicyPath, tt.body)
			f, err := LoadFile(context.Background(), bare, unlinkedRepo)
			if err != nil {
				t.Fatal(err)
			}
			if f.Invalid == nil {
				t.Fatal("want an invalid policy")
			}
			if got := f.GitHubManaged("production"); got != tt.managed {
				t.Fatalf("GitHubManaged(production) = %v; want %v", got, tt.managed)
			}
			if f.GitHubManaged("main") {
				t.Fatal("the default branch reads as GitHub-managed")
			}
		})
	}
}

func TestFileApprovalRules(t *testing.T) {
	body := `[approvals]
min_lgtms = 1

[[approvals.rules]]
paths = ["docs/**", "marketing/content/changelog/**"]
min_lgtms = 0

[[approvals.rules]]
paths = ["internal/server/review/**"]
min_lgtms = 2
owner_lgtm = true
`
	f, err := FileFromBodies([]byte(body), nil, unlinkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("FileFromBodies = %+v, %v", f, err)
	}
	want := []ApprovalRule{
		{Paths: []string{"docs/**", "marketing/content/changelog/**"}, MinLGTMs: 0},
		{Paths: []string{"internal/server/review/**"}, MinLGTMs: 2, OwnerLGTM: true},
	}
	if f.Approvals.MinLGTMs != 1 || !reflect.DeepEqual(f.ApprovalRules, want) {
		t.Fatalf("approvals = %+v, rules %+v; want min 1, rules %+v", f.Approvals, f.ApprovalRules, want)
	}
	if !HasPathRules([]byte(body)) {
		t.Fatal("HasPathRules = false for a file with rules")
	}
	if f, _ := FileFromBodies([]byte("[approvals]\nmin_lgtms = 1\n"), nil, unlinkedRepo); f.ApprovalRules != nil {
		t.Fatalf("no rules read as %+v", f.ApprovalRules)
	}
	for _, b := range []string{"", "[approvals]\nmin_lgtms = 1\n", "[[approvals.rules]]\npaths = []\nmin_lgtms = 1\n", "not toml ["} {
		if HasPathRules([]byte(b)) {
			t.Errorf("HasPathRules(%q) = true", b)
		}
	}
	if HasPathRules(nil) {
		t.Error("HasPathRules(nil) = true")
	}
}

// A bad rule makes the whole policy invalid, like any other bad key: a
// rule that silently matched nothing would weaken the policy unnoticed.
func TestFileApprovalRulesInvalid(t *testing.T) {
	for _, tt := range []struct{ name, rule, wantErr string }{
		{"no paths", "min_lgtms = 1\n", "approvals.rules #1: paths must list at least one glob"},
		{"empty paths", "paths = []\nmin_lgtms = 1\n", "paths must list at least one glob"},
		{"no min_lgtms", "paths = [\"docs/**\"]\n", "min_lgtms is required"},
		{"min_lgtms too high", "paths = [\"docs/**\"]\nmin_lgtms = 11\n", "min_lgtms must be between 0 and 10, got 11"},
		{"min_lgtms negative", "paths = [\"docs/**\"]\nmin_lgtms = -1\n", "min_lgtms must be between 0 and 10, got -1"},
		{"leading slash", "paths = [\"/docs/**\"]\nmin_lgtms = 1\n", "drop the leading /"},
		{"trailing slash", "paths = [\"docs/\"]\nmin_lgtms = 1\n", "empty path segment"},
		{"double star in segment", "paths = [\"docs/**.md\"]\nmin_lgtms = 1\n", "must be a whole path segment"},
		{"bad class", "paths = [\"docs/[\"]\nmin_lgtms = 1\n", `malformed glob "docs/["`},
		{"empty glob", "paths = [\"\"]\nmin_lgtms = 1\n", "malformed glob"},
		{"unknown key", "paths = [\"docs/**\"]\nmin_lgtms = 1\nowner = true\n", "unknown key approvals.rules.owner"},
		{"wrong type", "paths = \"docs/**\"\nmin_lgtms = 1\n", "line"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := "[approvals]\nmin_lgtms = 1\n\n[[approvals.rules]]\npaths = [\"ok/**\"]\nmin_lgtms = 0\n\n[[approvals.rules]]\n" + tt.rule
			if tt.name == "no paths" {
				body = "[approvals]\nmin_lgtms = 1\n\n[[approvals.rules]]\n" + tt.rule
			}
			f, err := FileFromBodies([]byte(body), nil, unlinkedRepo)
			if err != nil {
				t.Fatal(err)
			}
			if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), tt.wantErr) {
				t.Fatalf("Invalid = %v; want it to mention %q", f.Invalid, tt.wantErr)
			}
			if f.ApprovalRules != nil || f.Approvals != DefaultApprovals() {
				t.Fatalf("invalid policy kept rules: %+v", f)
			}
			if HasPathRules([]byte(body)) {
				t.Fatal("HasPathRules = true for an invalid file")
			}
		})
	}
}

func TestLoadFileLanding(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.OnRed != OnRedRevert || f.HasLanding {
		t.Fatalf("no policy.toml: on_red = %q (has %v), %v; want revert by default", f.OnRed, f.HasLanding, err)
	}
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 1\n")
	if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.OnRed != OnRedRevert || f.HasLanding {
		t.Fatalf("no [landing] table: on_red = %q (has %v); want revert", f.OnRed, f.HasLanding)
	}
	commitFile(t, bare, PolicyPath, "[landing]\n")
	if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid != nil || f.OnRed != OnRedRevert || f.HasLanding {
		t.Fatalf("empty [landing] table: on_red = %q (has %v), invalid %v; want the default", f.OnRed, f.HasLanding, f.Invalid)
	}
	for _, v := range []OnRed{OnRedRevert, OnRedNotify} {
		commitFile(t, bare, PolicyPath, "[landing]\non_red = \""+string(v)+"\"\n")
		if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid != nil || f.OnRed != v || !f.HasLanding {
			t.Fatalf("on_red = %q: got %q (has %v), invalid %v", v, f.OnRed, f.HasLanding, f.Invalid)
		}
	}
}

// [mirror] pull_requests defaults to import, so a repo closes pull requests
// on its mirror only when its owner asks; a bad value or any other mistake
// in the file reads as import too.
func TestLoadFilePullRequests(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.PullRequests != PullRequestsImport || f.HasPullRequests {
		t.Fatalf("no policy.toml: pull_requests = %q (has %v), %v; want import", f.PullRequests, f.HasPullRequests, err)
	}
	commitFile(t, bare, PolicyPath, "[mirror]\ngithub_managed = [\"production\"]\n")
	if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid != nil || f.PullRequests != PullRequestsImport || f.HasPullRequests {
		t.Fatalf("[mirror] without pull_requests: got %q (has %v), invalid %v; want import", f.PullRequests, f.HasPullRequests, f.Invalid)
	}
	for _, v := range []PullRequests{PullRequestsImport, PullRequestsClose} {
		commitFile(t, bare, PolicyPath, "[mirror]\npull_requests = \""+string(v)+"\"\n")
		if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid != nil || f.PullRequests != v || !f.HasPullRequests {
			t.Fatalf("pull_requests = %q: got %q (has %v), invalid %v", v, f.PullRequests, f.HasPullRequests, f.Invalid)
		}
	}
	commitFile(t, bare, PolicyPath, "[mirror]\npull_requests = \"redirect\"\n")
	if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid == nil || f.PullRequests != PullRequestsImport {
		t.Fatalf("pull_requests = redirect: got %q, invalid %v; want invalid, read as import", f.PullRequests, f.Invalid)
	}
	commitFile(t, bare, PolicyPath, "[mirror]\npull_requests = \"close\"\n\n[approvals]\nmin_lgtms = 99\n")
	if f, _ = LoadFile(context.Background(), bare, linkedRepo); f.Invalid == nil || f.PullRequests != PullRequestsImport {
		t.Fatalf("close in an invalid file: got %q, invalid %v; want import", f.PullRequests, f.Invalid)
	}
}

// [ci] names the branch pushes and tags that start builds; the default
// branch never matches, and a bad glob makes the file invalid.
func TestLoadFileCI(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[ci]\nbranches = [\"release/*\", \"main\"]\ntags = [\"v*\"]\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("LoadFile = %+v, %v", f, err)
	}
	for branch, want := range map[string]bool{"release/1.2": true, "release/1/hot": false, "main": false, "feature": false} {
		if got := f.CIBuildsBranch(branch); got != want {
			t.Errorf("CIBuildsBranch(%q) = %v, want %v", branch, got, want)
		}
	}
	if !f.CIBuildsTag("v1.2.0") || f.CIBuildsTag("nightly") {
		t.Error("CIBuildsTag does not follow tags")
	}
	commitFile(t, bare, PolicyPath, "[ci]\ntags = [\"[\"]\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.Invalid == nil || !strings.Contains(f.Invalid.Error(), "ci.tags") {
		t.Fatalf("Invalid = %v, want a ci.tags error", f.Invalid)
	}
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 0\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.CIBuildsBranch("release/1") || f.CIBuildsTag("v1") {
		t.Fatal("no [ci] table still builds pushes")
	}
}

// [issues] require_fixes reads as RequireFixes, off by default, an
// unknown key in the table makes the file invalid, and Render writes it
// back.
func TestRequireFixes(t *testing.T) {
	rec := &registry.Repo{Namespace: "acme", Name: "web", DefaultBranch: "main"}
	for body, want := range map[string]bool{
		"":                                  false,
		"[issues]\n":                        false,
		"[issues]\nrequire_fixes = false\n": false,
		"[issues]\nrequire_fixes = true\n":  true,
	} {
		var b []byte
		if body != "" {
			b = []byte(body)
		}
		f, err := FileFromBodies(b, nil, rec)
		if err != nil || f.Invalid != nil || f.RequireFixes != want {
			t.Errorf("%q: RequireFixes %v, invalid %v, err %v; want %v", body, f.RequireFixes, f.Invalid, err, want)
		}
	}
	if f, _ := FileFromBodies([]byte("[issues]\nrequire = true\n"), nil, rec); f.Invalid == nil {
		t.Error("an unknown [issues] key was accepted")
	}
	out := Render(DefaultApprovals(), nil, nil, Kept{RequireFixes: true})
	f, err := FileFromBodies(out, nil, rec)
	if err != nil || f.Invalid != nil || !f.RequireFixes {
		t.Fatalf("render round trip:\n%s\n%+v %v", out, f.Invalid, err)
	}
	if out := Render(DefaultApprovals(), nil, nil, Kept{}); strings.Contains(string(out), "[issues]") {
		t.Errorf("an [issues] table without require_fixes:\n%s", out)
	}
}
