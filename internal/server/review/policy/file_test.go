package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var (
	unlinkedRepo = &registry.Repo{DefaultBranch: "main"}
	linkedRepo   = &registry.Repo{DefaultBranch: "main", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "demo", InstallationID: 1, MirrorEnabled: true}}
)

// A repo with no policy files gets the defaults: no script, so no LGTM
// and no required check, and owners land past the policy.
func TestLoadFileNoFilesIsDefault(t *testing.T) {
	bare := initBare(t)
	// Unborn base branch.
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatalf("LoadFile unborn: %v", err)
	}
	if f.Checks.Enabled || f.PolicyExists || f.Invalid != nil || f.HasScript() {
		t.Fatalf("unborn branch policy = %+v; want defaults", f)
	}
	commitFile(t, bare, "README.md", "hi\n")
	f, err = LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.Checks.Enabled || f.PolicyExists || f.HasScript() {
		t.Fatalf("no files = %+v, %v; want defaults", f, err)
	}
	if c := f.ScriptChecks(nil); c.Enabled || len(c.Required) != 0 {
		t.Fatalf("default checks = %+v; want none", c)
	}
	if !Bypasses(f, approvalsRepo, &Approver{ULID: "owner"}, nil) {
		t.Fatal("default policy: the owner does not bypass")
	}
}

// .gitstack/checks.toml is retired: a branch with one has an invalid
// policy, whatever it says, until the file is deleted.
func TestLoadFileChecksTomlIsRetired(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, ChecksTomlPath, "required = [\"build\", \"test\"]\n")
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = true\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	want := ".gitstack/checks.toml is retired; move its checks into check() in .gitstack/policy.star and delete the file"
	if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), want) {
		t.Fatalf("Invalid = %v; want %q", f.Invalid, want)
	}
	if strings.ContainsRune(f.Invalid.Error(), '—') {
		t.Errorf("em dash in %q", f.Invalid)
	}
}

// Each retired gate key makes policy.toml invalid, and the message names
// the policy.star spelling that replaces it.
func TestLoadFileRetiredKeys(t *testing.T) {
	for _, tt := range []struct{ name, body, want string }{
		{"min_lgtms", "[approvals]\nmin_lgtms = 1\n",
			".gitstack/policy.toml: approvals.min_lgtms is retired; write lgtms(n) in .gitstack/policy.star"},
		{"path rules", "[[approvals.rules]]\npaths = [\"src/**\"]\nmin_lgtms = 2\n",
			".gitstack/policy.toml: approvals.rules is retired; write if r.touches(...) in .gitstack/policy.star"},
		{"require_requested_reviewers", "[approvals]\nrequire_requested_reviewers = true\n",
			".gitstack/policy.toml: approvals.require_requested_reviewers is retired; write reviewers() in .gitstack/policy.star"},
		{"owners_bypass", "[approvals]\nowners_bypass = false\n",
			".gitstack/policy.toml: approvals.owners_bypass is retired; write OWNERS_BYPASS = False in .gitstack/policy.star"},
		{"empty approvals table", "[approvals]\n",
			".gitstack/policy.toml: [approvals] is retired; write lgtms(n) in .gitstack/policy.star"},
		{"cla", "cla = \"CLA.md\"\n",
			".gitstack/policy.toml: cla is retired; write signed(path) in .gitstack/policy.star"},
		{"required checks", "[checks]\nenabled = true\nrequired = [\"build\"]\n",
			".gitstack/policy.toml: checks.required is retired; write check(name) in .gitstack/policy.star"},
		{"several", "cla = \"CLA.md\"\n[approvals]\nmin_lgtms = 1\n[[approvals.rules]]\npaths = [\"deploy/**\"]\nowner_lgtm = true\n",
			".gitstack/policy.toml: these keys are retired; write them in .gitstack/policy.star: approvals.min_lgtms as lgtms(n), approvals.rules as if r.touches(...), approvals.rules.owner_lgtm as lgtms(1, by = OWNERS), cla as signed(path)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, script := range []string{"", scriptOf("lgtms(1)")} {
				bodies := map[string][]byte{PolicyPath: []byte(tt.body)}
				if script != "" {
					bodies[policyscript.Path] = []byte(script)
				}
				f := FileFromConfig(bodies, unlinkedRepo)
				if f.Invalid == nil || f.Invalid.Error() != tt.want {
					t.Fatalf("script %v: Invalid = %v; want %q", script != "", f.Invalid, tt.want)
				}
				if strings.ContainsRune(f.Invalid.Error(), '—') {
					t.Errorf("em dash in %q", f.Invalid)
				}
			}
		})
	}
}

// [checks] keeps enabled and dispatch. dispatch names the workflow
// GitStack starts; a value that is not a bare workflow file name makes
// policy.toml invalid.
func TestLoadFileChecksDispatch(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = true\ndispatch = \"ci.yml\"\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.Invalid != nil || f.Checks.Dispatch != "ci.yml" || f.ChecksEnabledKey() == nil || !*f.ChecksEnabledKey() {
		t.Fatalf("dispatch = %+v; want ci.yml with checks on", f)
	}
	if f.Checks.Enabled {
		t.Fatal("no policy.star: checks on with nothing required")
	}
	if c := f.ScriptChecks([]string{"build"}); c.Enabled || c.Dispatch != "ci.yml" {
		t.Fatalf("ScriptChecks without a script = %+v; want off, dispatch ci.yml", c)
	}
	commitFile(t, bare, policyscript.Path, scriptOf(""))
	f, _ = LoadFile(context.Background(), bare, linkedRepo)
	if c := f.ScriptChecks([]string{"build"}); !c.Enabled || c.Dispatch != "ci.yml" || !reflect.DeepEqual(c.Required, []string{"build"}) {
		t.Fatalf("ScriptChecks beside a script = %+v; want build, enabled, dispatch ci.yml", c)
	}
	commitFile(t, bare, PolicyPath, "[checks]\nenabled = false\n")
	if f, _ := LoadFile(context.Background(), bare, linkedRepo); f.ScriptChecks([]string{"build"}).Enabled {
		t.Fatal("[checks] enabled = false: the script's checks are still enforced")
	}
	commitFile(t, bare, PolicyPath, "[checks]\ndispatch = \".github/workflows/ci.yml\"\n")
	f, err = LoadFile(context.Background(), bare, linkedRepo)
	if err != nil {
		t.Fatal(err)
	}
	if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), "checks.dispatch") {
		t.Fatalf("dispatch path: Invalid = %v; want a checks.dispatch error", f.Invalid)
	}
}

func TestLoadFilePruneKeep(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[landing]\non_red = \"notify\"\n")
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.PruneKeep != nil || f.PruneKeeps("staging") {
		t.Fatalf("no [prune] table = %+v, %v; want nothing kept", f, err)
	}
	commitFile(t, bare, PolicyPath, "[prune]\nkeep = [\"staging\", \"release/*\"]\n")
	f, err = LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.Invalid != nil || strings.Join(f.PruneKeep, ",") != "staging,release/*" {
		t.Fatalf("[prune] table = %+v, %v", f, err)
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
		{"toml syntax", "[landing\non_red = \"notify\"\n", "line 1"},
		{"wrong type", "[landing]\non_red = 2\n", PolicyPath},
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
			commitFile(t, bare, PolicyPath, tt.body)
			f, err := LoadFile(context.Background(), bare, unlinkedRepo)
			if err != nil {
				t.Fatalf("LoadFile: %v; an invalid policy.toml is reported in File.Invalid", err)
			}
			if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), tt.wantErr) || !strings.Contains(f.Invalid.Error(), PolicyPath) {
				t.Fatalf("Invalid = %v; want it to name %s and mention %q", f.Invalid, PolicyPath, tt.wantErr)
			}
			if f.PruneKeep != nil {
				t.Fatalf("invalid policy = %+v; want no prune globs", f)
			}
			if f.OnRed != OnRedNotify || f.HasLanding {
				t.Fatalf("invalid policy on_red = %q (has %v); want notify, so nothing is reverted on a rule nobody can read", f.OnRed, f.HasLanding)
			}
		})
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
	for _, p := range []string{ChecksTomlPath, PolicyPath} {
		if err := os.WriteFile(filepath.Join(cwd, p), []byte("[checks]\nenabled = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(cwd)
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil {
		t.Fatalf("LoadFile with config in cwd but not in rev: %v", err)
	}
	if f.Checks.Enabled || f.PolicyExists || f.Invalid != nil {
		t.Fatalf("policy leaked from on-disk file: %+v", f)
	}
}

// The landing policy files are owner-controlled: policy.toml and
// policy.star. owners.toml no longer is, since grants are database rows,
// and neither is the retired checks.toml, which only makes the policy
// invalid.
func TestReviewTouchesOwnersFileCoversPolicyToml(t *testing.T) {
	controlled := map[string]bool{}
	for _, q := range OwnerControlledPaths {
		controlled[q] = true
	}
	for _, p := range []string{PolicyPath, policyscript.Path} {
		if !controlled[p] {
			t.Errorf("OwnerControlledPaths is missing %s", p)
		}
	}
	for _, p := range []string{LegacyOwnersPath, ChecksTomlPath} {
		if controlled[p] {
			t.Errorf("OwnerControlledPaths still holds %s", p)
		}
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
	commitFile(t, bare, PolicyPath, "[landing]\non_red = \"notify\"\n")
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
			commitFile(t, bare, PolicyPath, "[landing]\non_red = \"revert\"\n"+tt.body)
			f, err := LoadFile(context.Background(), bare, unlinkedRepo)
			if err != nil {
				t.Fatal(err)
			}
			if f.Invalid == nil || !strings.Contains(f.Invalid.Error(), tt.wantErr) {
				t.Fatalf("Invalid = %v; want it to mention %q", f.Invalid, tt.wantErr)
			}
			if f.HasLanding {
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
		{"retired key elsewhere", "[approvals]\nmin_lgtms = 1\n\n[mirror]\ngithub_managed = [\"production\"]\n", true},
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

func TestLoadFileLanding(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	f, err := LoadFile(context.Background(), bare, linkedRepo)
	if err != nil || f.OnRed != OnRedRevert || f.HasLanding {
		t.Fatalf("no policy.toml: on_red = %q (has %v), %v; want revert by default", f.OnRed, f.HasLanding, err)
	}
	commitFile(t, bare, PolicyPath, "[prune]\nkeep = [\"staging\"]\n")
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
	commitFile(t, bare, PolicyPath, "[mirror]\npull_requests = \"close\"\n\n[approvals]\nmin_lgtms = 1\n")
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
	commitFile(t, bare, PolicyPath, "[landing]\non_red = \"notify\"\n")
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
		f := FileFromBodies(b, nil, rec)
		if f.Invalid != nil || f.RequireFixes != want {
			t.Errorf("%q: RequireFixes %v, invalid %v; want %v", body, f.RequireFixes, f.Invalid, want)
		}
	}
	if f := FileFromBodies([]byte("[issues]\nrequire = true\n"), nil, rec); f.Invalid == nil {
		t.Error("an unknown [issues] key was accepted")
	}
	out := Render(Kept{RequireFixes: true})
	if f := FileFromBodies(out, nil, rec); f.Invalid != nil || !f.RequireFixes {
		t.Fatalf("render round trip:\n%s\n%+v", out, f.Invalid)
	}
	if out := Render(Kept{}); strings.Contains(string(out), "[issues]") {
		t.Errorf("an [issues] table without require_fixes:\n%s", out)
	}
}
