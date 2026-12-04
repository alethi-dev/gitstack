package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/skill"
)

func runGS(t *testing.T, args ...string) (string, error) {
	t.Helper()
	// Installs record their path under ~/.config/gs; keep that out of the
	// real home directory.
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &out
	err := cmd.Run(context.Background(), append([]string{"gs"}, args...))
	return out.String(), err
}

func TestSkillInstallStdout(t *testing.T) {
	out, err := runGS(t, "skill", "install")
	if err != nil {
		t.Fatalf("skill install: %v", err)
	}
	if !strings.HasPrefix(out, "---\n") {
		t.Fatalf("stdout should start with frontmatter, got:\n%.40q", out)
	}
	if !strings.Contains(out, "name: gitstack") {
		t.Fatalf("stdout missing 'name: gitstack':\n%.80q", out)
	}
	if out != string(skill.Content()) {
		t.Fatal("stdout does not match embedded skill content verbatim")
	}
}

func TestSkillInstallToFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "nested", "gitstack.md")

	if _, err := runGS(t, "skill", "install", dest); err != nil {
		t.Fatalf("skill install %s: %v", dest, err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read installed file: %v", err)
	}
	if !bytes.Equal(got, skill.Stamped(buildinfo.Version)) {
		t.Fatal("installed file is not the stamped embedded skill")
	}
	if in := skill.Inspect(got); !in.Stamped || !in.Current || in.Edited {
		t.Fatalf("installed file inspects as %+v; want stamped, current, unedited", in)
	}
}

func TestSkillInstallToDirectory(t *testing.T) {
	dir := t.TempDir() // exists as a directory
	if _, err := runGS(t, "skill", "install", dir); err != nil {
		t.Fatalf("skill install %s: %v", dir, err)
	}
	want := filepath.Join(dir, "gitstack", "SKILL.md")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected skill at %s: %v", want, err)
	}
}

func TestSkillInstallTrailingSeparatorIsDirectory(t *testing.T) {
	// A path that ends in a separator is treated as a directory even though it
	// does not exist yet.
	base := filepath.Join(t.TempDir(), "skills") + string(os.PathSeparator)
	if _, err := runGS(t, "skill", "install", base); err != nil {
		t.Fatalf("skill install %s: %v", base, err)
	}
	want := filepath.Join(base, "gitstack", "SKILL.md")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected skill at %s: %v", want, err)
	}
}

func TestSkillInstallExistingFileNeedsForce(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(dest, []byte("old content"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	_, err := runGS(t, "skill", "install", dest)
	if err == nil {
		t.Fatal("install over existing file should error without --force")
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Fatalf("error should mention --force, got: %v", err)
	}
	// File untouched.
	if got, _ := os.ReadFile(dest); string(got) != "old content" {
		t.Fatal("existing file was overwritten without --force")
	}

	if _, err := runGS(t, "skill", "install", "--force", dest); err != nil {
		t.Fatalf("install --force: %v", err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, skill.Stamped(buildinfo.Version)) {
		t.Fatal("--force did not overwrite with skill content")
	}
}

// A copy gs installed and nobody edited is replaced without --force; once
// edited, --force is required again.
func TestSkillInstallOverOwnCopyNeedsNoForce(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "SKILL.md")
	if _, err := runGS(t, "skill", "install", dest); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if _, err := runGS(t, "skill", "install", dest); err != nil {
		t.Fatalf("reinstall over gs's own copy should not need --force: %v", err)
	}
	f, err := os.OpenFile(dest, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\nmy local note\n")
	_ = f.Close()
	if _, err := runGS(t, "skill", "install", dest); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("reinstall over an edited copy should require --force; got %v", err)
	}
}

func TestSkillInstallPathResolution(t *testing.T) {
	existingDir := t.TempDir()
	cases := []struct {
		name string
		arg  string
		want string
	}{
		{"plain file", filepath.Join("a", "b.md"), filepath.Join("a", "b.md")},
		{"trailing sep", "skills" + string(os.PathSeparator), filepath.Join("skills", "gitstack", "SKILL.md")},
		{"existing dir", existingDir, filepath.Join(existingDir, "gitstack", "SKILL.md")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := skillInstallPath(tc.arg); got != tc.want {
				t.Fatalf("skillInstallPath(%q) = %q, want %q", tc.arg, got, tc.want)
			}
		})
	}
}

// runGSStderr is runGS that also returns what the command wrote to stderr.
func runGSStderr(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var out, errOut bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &out
	cmd.ErrWriter = &errOut
	err = cmd.Run(context.Background(), append([]string{"gs"}, args...))
	return out.String(), errOut.String(), err
}

// An explicit install from a dev build still writes, but says it is a dev copy.
func TestSkillInstallFromDevBuildSaysSo(t *testing.T) {
	defer setBuildInfo(t, "dev", "unknown", "unknown", "source")()
	dest := filepath.Join(t.TempDir(), "SKILL.md")
	_, stderr, err := runGSStderr(t, "skill", "install", dest)
	if err != nil {
		t.Fatalf("skill install: %v", err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, skill.Stamped("dev")) {
		t.Fatal("dev install did not write the dev-stamped skill")
	}
	if !strings.Contains(stderr, "installed a dev copy of the gitstack skill") || !strings.Contains(stderr, "development build") {
		t.Errorf("dev install should say it installed a dev copy; got %q", stderr)
	}

	defer setBuildInfo(t, "0.8.4", "abc", "today", "goreleaser")()
	_, stderr, err = runGSStderr(t, "skill", "install", dest)
	if err != nil {
		t.Fatalf("release install: %v", err)
	}
	if strings.Contains(stderr, "dev copy") || !strings.Contains(stderr, "installed gitstack skill -> ") {
		t.Errorf("release install output = %q; want the plain install line", stderr)
	}
}

// staleSkill is a stamped, unedited skill from an older gs.
func staleSkill(version string) []byte {
	body := "---\nname: gitstack\n---\nold skill text\n"
	sum := sha256.Sum256([]byte(body))
	stamp := fmt.Sprintf("<!-- gs-skill: version=%s sha256=%s -->\n", version, hex.EncodeToString(sum[:]))
	return []byte("---\nname: gitstack\n---\n" + stamp + "old skill text\n")
}

// refreshInstalledSkill runs after every gs command. Only a release build with
// the refresh left on may rewrite the default ~/.claude copy.
func TestRefreshInstalledSkillGuards(t *testing.T) {
	cases := []struct {
		name, version, env string
		wantRewrite        bool
	}{
		{"dev build", "dev", "", false},
		{"unstamped build", "", "", false},
		{"harness opt-out", "0.9.0", "off", false},
		{"release refreshes", "0.9.0", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(skill.EnvRefresh, tc.env)
			defer setBuildInfo(t, tc.version, "unknown", "unknown", "source")()
			path := filepath.Join(home, ".claude", "skills", skill.Name, "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			before := staleSkill("0.8.4")
			if err := os.WriteFile(path, before, 0o644); err != nil {
				t.Fatal(err)
			}
			refreshInstalledSkill()
			got, _ := os.ReadFile(path)
			if rewrote := !bytes.Equal(got, before); rewrote != tc.wantRewrite {
				t.Fatalf("rewrote = %v, want %v", rewrote, tc.wantRewrite)
			}
		})
	}
}
