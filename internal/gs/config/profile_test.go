package config

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// setupProfileTest gives the test a clean identity world: temp HOME, no
// GS_PROFILE, GS_TOKEN or GS_SERVER, no --profile override, and a cwd outside any git repository
// so no repo pin interferes.
func setupProfileTest(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(ProfileEnv, "")
	t.Setenv(TokenEnv, "")
	t.Setenv(ServerEnv, "")
	SetProfileOverride("")
	t.Cleanup(func() { SetProfileOverride("") })
	t.Chdir(t.TempDir())
	return home
}

func writeProfile(t *testing.T, home, name, server string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "gs")
	if name != DefaultProfileName {
		dir = filepath.Join(dir, "profiles", name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "server = \"" + server + "\"\ntoken = \"tok-" + name + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyConfigReadsAsDefaultProfile(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "http://legacy")

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved: %v", err)
	}
	if p.Name != DefaultProfileName || p.Source != SourceDefault {
		t.Errorf("resolved %+v; want default profile from default source", p)
	}
	if cfg.Server != "http://legacy" || cfg.Token != "tok-default" {
		t.Errorf("cfg = %+v; want the legacy top-level config", cfg)
	}
}

func TestResolutionOrderFlagBeatsEnv(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, "flagged", "http://flagged")
	writeProfile(t, home, "enved", "http://enved")
	t.Setenv(ProfileEnv, "enved")
	SetProfileOverride("flagged")

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved: %v", err)
	}
	if p.Name != "flagged" || p.Source != SourceFlag {
		t.Errorf("resolved %+v; want flagged via flag", p)
	}
	if cfg.Server != "http://flagged" {
		t.Errorf("cfg.Server = %q", cfg.Server)
	}
}

func TestResolutionOrderEnvBeatsDefault(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "http://legacy")
	writeProfile(t, home, "enved", "http://enved")
	t.Setenv(ProfileEnv, "enved")

	_, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved: %v", err)
	}
	if p.Name != "enved" || p.Source != SourceEnv {
		t.Errorf("resolved %+v; want enved via env", p)
	}
}

func TestResolutionOrderEnvBeatsRepoPin(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, "pinned", "http://pinned")
	writeProfile(t, home, "enved", "http://enved")
	repo := initGitRepo(t)
	if err := WriteRepoPin(repo, "pinned"); err != nil {
		t.Fatalf("WriteRepoPin: %v", err)
	}
	t.Setenv(ProfileEnv, "enved")
	t.Chdir(repo)

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved: %v", err)
	}
	if p.Name != "enved" || p.Source != SourceEnv {
		t.Errorf("resolved %+v; want enved via env over the repo pin", p)
	}
	if cfg.Server != "http://enved" {
		t.Errorf("cfg.Server = %q", cfg.Server)
	}
}

func TestGlobalDefaultProfileSelectsNamedProfile(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, "work", "http://work")
	global := "default_profile = \"work\"\n"
	if err := os.WriteFile(filepath.Join(home, ".config", "gs", "config.toml"), []byte(global), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved: %v", err)
	}
	if p.Name != "work" || p.Source != SourceDefault {
		t.Errorf("resolved %+v; want work via default", p)
	}
	if cfg.Server != "http://work" {
		t.Errorf("cfg.Server = %q", cfg.Server)
	}
}

// The safety property: a selector naming a nonexistent profile is a hard
// error and must never fall through to the default identity — and it must
// not read as "logged out" either (whoami/logout swallow fs.ErrNotExist).
func TestNonexistentProfileIsHardError(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "http://legacy")

	cases := []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"env", func(t *testing.T) { t.Setenv(ProfileEnv, "ghost") }},
		{"flag", func(t *testing.T) {
			SetProfileOverride("ghost")
			t.Cleanup(func() { SetProfileOverride("") })
		}},
		{"global default", func(t *testing.T) {
			p := filepath.Join(home, ".config", "gs", "config.toml")
			if err := os.WriteFile(p, []byte("default_profile = \"ghost\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				writeProfile(t, home, DefaultProfileName, "http://legacy")
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t)
			_, err := Load()
			if err == nil {
				t.Fatal("Load succeeded; want hard error for nonexistent profile")
			}
			if !strings.Contains(err.Error(), "ghost") {
				t.Errorf("error %q does not name the missing profile", err)
			}
			if errors.Is(err, fs.ErrNotExist) {
				t.Errorf("error unwraps to fs.ErrNotExist; callers would treat it as merely logged out: %v", err)
			}
			// The repin remediation is specific to the repo-pin source;
			// none of these selectors should suggest it.
			if strings.Contains(err.Error(), "gs auth use") {
				t.Errorf("non-pin source carries the repin hint: %v", err)
			}
		})
	}
}

func TestValidateProfileName(t *testing.T) {
	for _, ok := range []string{"default", "work", "sandbox-dev2", "a.b_c"} {
		if err := ValidateProfileName(ok); err != nil {
			t.Errorf("ValidateProfileName(%q) = %v; want nil", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", "../x", "-flag", ".hidden", "sp ace"} {
		if err := ValidateProfileName(bad); err == nil {
			t.Errorf("ValidateProfileName(%q) = nil; want error", bad)
		}
	}
}

func TestResolveProfileTargetSkipsExistenceCheck(t *testing.T) {
	setupProfileTest(t)
	t.Setenv(ProfileEnv, "brand-new")
	p, err := ResolveProfileTarget(".")
	if err != nil {
		t.Fatalf("ResolveProfileTarget: %v", err)
	}
	if p.Name != "brand-new" || p.Source != SourceEnv {
		t.Errorf("target %+v; want brand-new via env", p)
	}
	if !strings.HasSuffix(p.Dir, filepath.Join("profiles", "brand-new")) {
		t.Errorf("target dir %q; want profiles/brand-new", p.Dir)
	}
}

// initGitRepo creates a real git repo (plus optionally a linked worktree)
// so the repo-pin path can be exercised against actual git-common-dir
// semantics. Raw git is fine here: this is a throwaway test repository,
// not a gitstack-backed checkout.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "seed"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestRepoPinRoundTripAndWorktreeSharing(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, "pinned", "http://pinned")
	repo := initGitRepo(t)

	if err := WriteRepoPin(repo, "pinned"); err != nil {
		t.Fatalf("WriteRepoPin: %v", err)
	}
	got, err := ReadRepoPin(repo)
	if err != nil || got != "pinned" {
		t.Fatalf("ReadRepoPin = %q, %v; want pinned", got, err)
	}
	// The pin file lives in the common git dir, never the working tree.
	if _, err := os.Stat(filepath.Join(repo, ".git", RepoPinFile)); err != nil {
		t.Errorf("pin file not at .git/%s: %v", RepoPinFile, err)
	}

	// A linked worktree of the same repository shares the pin: the pin is
	// per-repository (git-common-dir), not per-worktree.
	wt := filepath.Join(t.TempDir(), "wt")
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "side", wt)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	got, err = ReadRepoPin(wt)
	if err != nil || got != "pinned" {
		t.Fatalf("ReadRepoPin(worktree) = %q, %v; want pinned", got, err)
	}

	// Resolution honors the pin from inside the repo...
	t.Chdir(repo)
	_, p, err := LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved in pinned repo: %v", err)
	}
	if p.Name != "pinned" || p.Source != SourceRepoPin {
		t.Errorf("resolved %+v; want pinned via repo pin", p)
	}

	// ...and clearing it restores the default.
	if err := ClearRepoPin(repo); err != nil {
		t.Fatalf("ClearRepoPin: %v", err)
	}
	writeProfile(t, home, DefaultProfileName, "http://legacy")
	_, p, err = LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved after clear: %v", err)
	}
	if p.Name != DefaultProfileName {
		t.Errorf("resolved %+v; want default after clearing pin", p)
	}
}

func TestPinnedGhostProfileIsHardError(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "http://legacy")
	repo := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".git", RepoPinFile), []byte("ghost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("Load = %v; want hard error naming the pinned ghost profile", err)
	}
	// The pin source names the remediation that still works in this state:
	// `gs auth use <name> --repo` repins without resolving the broken pin.
	if !strings.Contains(err.Error(), "gs auth use <name> --repo") {
		t.Errorf("pinned-ghost error lacks the repin hint: %v", err)
	}
}

func TestListProfiles(t *testing.T) {
	home := setupProfileTest(t)
	if names, err := ListProfiles(); err != nil || len(names) != 0 {
		t.Fatalf("ListProfiles on empty home = %v, %v", names, err)
	}
	writeProfile(t, home, "alpha", "http://a")
	writeProfile(t, home, "beta", "http://b")
	// A stray dir without config.toml is not a profile.
	if err := os.MkdirAll(filepath.Join(home, ".config", "gs", "profiles", "junk"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A hand-made profiles/default dir (even with a config.toml) is skipped:
	// the reserved name always means the top-level layout, and resolution
	// can never select this directory.
	ghost := filepath.Join(home, ".config", "gs", "profiles", "default")
	if err := os.MkdirAll(ghost, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ghost, "config.toml"), []byte("server = \"http://ghost\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
		t.Errorf("ListProfiles = %v; want [alpha beta]", names)
	}
}
