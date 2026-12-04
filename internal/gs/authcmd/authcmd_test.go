package authcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

func setup(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(config.ProfileEnv, "")
	t.Setenv(config.TokenEnv, "")
	t.Setenv(config.ServerEnv, "")
	config.SetProfileOverride("")
	t.Cleanup(func() { config.SetProfileOverride("") })
	t.Chdir(t.TempDir())
	return home
}

func writeProfile(t *testing.T, home, name, server, handle string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "gs")
	if name != config.DefaultProfileName {
		dir = filepath.Join(dir, "profiles", name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "server = \"" + server + "\"\ntoken = \"tok-" + name + "\"\n"
	if handle != "" {
		body += "handle = \"" + handle + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "-C", dir, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

func TestListShowsProfilesDefaultAndAnswering(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "http://legacy", "joel")
	writeProfile(t, home, "testacct", "http://sandbox", "alice")
	t.Setenv(config.ProfileEnv, "testacct")

	var out bytes.Buffer
	if err := List(&out, "."); err != nil {
		t.Fatalf("List: %v", err)
	}
	body := out.String()
	for _, want := range []string{"default", "http://legacy", "joel", "testacct", "http://sandbox", "alice", "answers here via GS_PROFILE"} {
		if !strings.Contains(body, want) {
			t.Errorf("list output missing %q:\n%s", want, body)
		}
	}
	// The legacy profile is the default; the env-selected one answers.
	if !strings.Contains(body, "(default)") {
		t.Errorf("no default marker:\n%s", body)
	}
	if !strings.Contains(body, "> testacct") {
		t.Errorf("no answering marker on testacct:\n%s", body)
	}
}

func TestListReportsGhostSelectorInsteadOfFailing(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "http://legacy", "joel")
	t.Setenv(config.ProfileEnv, "ghost")

	var out bytes.Buffer
	if err := List(&out, "."); err != nil {
		t.Fatalf("List: %v", err)
	}
	if !strings.Contains(out.String(), "ghost") {
		t.Errorf("list does not surface the broken selector:\n%s", out.String())
	}
}

func TestUseSetsGlobalDefault(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, "work", "http://work", "w")

	var out bytes.Buffer
	if err := Use(&out, ".", "work", false); err != nil {
		t.Fatalf("Use: %v", err)
	}
	global, err := config.LoadFrom(filepath.Join(home, ".config", "gs"))
	if err != nil {
		t.Fatal(err)
	}
	if global.DefaultProfile != "work" {
		t.Errorf("default_profile = %q; want work", global.DefaultProfile)
	}

	// Switching back to "default" clears the pointer.
	writeProfile(t, home, config.DefaultProfileName, "http://legacy", "joel")
	if err := Use(&out, ".", config.DefaultProfileName, false); err != nil {
		t.Fatalf("Use(default): %v", err)
	}
	global, err = config.LoadFrom(filepath.Join(home, ".config", "gs"))
	if err != nil {
		t.Fatal(err)
	}
	if global.DefaultProfile != "" {
		t.Errorf("default_profile = %q; want empty after use default", global.DefaultProfile)
	}
	if global.Server != "http://legacy" {
		t.Errorf("use default clobbered the legacy config: %+v", global)
	}
}

func TestUsePreservesLegacyFieldsInGlobal(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "http://legacy", "joel")
	writeProfile(t, home, "work", "http://work", "w")

	var out bytes.Buffer
	if err := Use(&out, ".", "work", false); err != nil {
		t.Fatalf("Use: %v", err)
	}
	global, err := config.LoadFrom(filepath.Join(home, ".config", "gs"))
	if err != nil {
		t.Fatal(err)
	}
	if global.Server != "http://legacy" || global.Token != "tok-default" {
		t.Errorf("global default set eating the legacy credentials: %+v", global)
	}
}

func TestUseRepoPinWritesCommonDirAndResolves(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "http://legacy", "joel")
	writeProfile(t, home, "work", "http://work", "w")
	repo := initGitRepo(t)

	var out bytes.Buffer
	if err := Use(&out, repo, "work", true); err != nil {
		t.Fatalf("Use --repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", config.RepoPinFile)); err != nil {
		t.Fatalf("pin file missing: %v", err)
	}
	t.Chdir(repo)
	_, p, err := config.LoadResolved()
	if err != nil {
		t.Fatalf("LoadResolved in pinned repo: %v", err)
	}
	if p.Name != "work" || p.Source != config.SourceRepoPin {
		t.Errorf("resolved %+v; want work via repo pin", p)
	}
}

func TestUseRejectsNonexistentProfile(t *testing.T) {
	setup(t)
	var out bytes.Buffer
	err := Use(&out, ".", "ghost", false)
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("Use(ghost) = %v; want error naming the profile", err)
	}
}

func TestUseRepoPinOutsideRepoErrors(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, "work", "http://work", "w")
	var out bytes.Buffer
	if err := Use(&out, t.TempDir(), "work", true); err == nil {
		t.Fatal("Use --repo outside a git repo succeeded; want error")
	}
}

func TestTokenPrintsResolvedProfileToken(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "https://gitstack.sh", "joel")
	writeProfile(t, home, "work", "https://work.example", "jw")
	t.Setenv(config.ProfileEnv, "work")

	var out bytes.Buffer
	if err := Token(&out, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "tok-work\n" {
		t.Errorf("token output = %q; want the work profile's token and a newline", got)
	}

	out.Reset()
	if err := Token(&out, true); err != nil {
		t.Fatal(err)
	}
	var got tokenJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	want := tokenJSON{Token: "tok-work", Server: "https://work.example", Profile: "work", Source: "GS_PROFILE"}
	if got != want {
		t.Errorf("json = %+v; want %+v", got, want)
	}
}

func TestTokenPrefersEnvToken(t *testing.T) {
	home := setup(t)
	writeProfile(t, home, config.DefaultProfileName, "https://gitstack.sh", "joel")
	t.Setenv(config.TokenEnv, "env-tok")

	var out bytes.Buffer
	if err := Token(&out, true); err != nil {
		t.Fatal(err)
	}
	var got tokenJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := tokenJSON{Token: "env-tok", Server: "https://gitstack.sh", Profile: "default", Source: "GS_TOKEN"}
	if got != want {
		t.Errorf("json = %+v; want %+v", got, want)
	}
}

func TestTokenSignedOutErrors(t *testing.T) {
	setup(t)
	var out bytes.Buffer
	err := Token(&out, false)
	if err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("err = %v; want not signed in", err)
	}
	if code := clierr.Code(err); code != clierr.CodeNotSignedIn {
		t.Errorf("code = %q; want %q", code, clierr.CodeNotSignedIn)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q while signed out", out.String())
	}

	// A default profile logged out with other profiles around keeps its
	// config.toml with the credentials cleared: still signed out.
	home := setup(t)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("default_profile = \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Token(&out, false); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("cleared default profile: err = %v; want not signed in", err)
	}
}
