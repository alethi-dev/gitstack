package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/protocol"
)

// history is a repo whose main is c1-c2-c3, with a side branch s1 off c1.
type history struct {
	dir            string
	c1, c2, c3, s1 string
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func newHistory(t *testing.T) history {
	t.Helper()
	// Keep the developer's own git config out of the fixture.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	h := history{dir: t.TempDir()}
	gitT(t, h.dir, "init", "--quiet", "--initial-branch=main")
	commit := func(msg string) string {
		gitT(t, h.dir, "commit", "--quiet", "--allow-empty", "-m", msg)
		return gitT(t, h.dir, "rev-parse", "HEAD")
	}
	h.c1 = commit("c1")
	gitT(t, h.dir, "switch", "--quiet", "-c", "side")
	h.s1 = commit("s1")
	gitT(t, h.dir, "switch", "--quiet", "main")
	h.c2 = commit("c2")
	h.c3 = commit("c3")
	return h
}

// gitIn runs git in dir, as execGit does in the release checkout.
func gitIn(dir string) Git {
	return func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
}

func TestHosted(t *testing.T) {
	h := newHistory(t)
	git := gitIn(h.dir)
	stamp := func(sha string) string { return "0.12.0+2026.11.01." + sha[:7] }
	for _, c := range []struct {
		name, build, commit, want string // want "" for no refusal
	}{
		{"equal", stamp(h.c2), h.c2, ""},
		{"hosted runs a descendant", stamp(h.c3), h.c2, ""},
		{"hosted is behind", stamp(h.c1), h.c2, "which is behind " + h.c2[:12] + ": run `mage deploy`"},
		{"old build ID, equal", "2026.10.18-" + h.c2[:7], h.c2, ""},
		{"old build ID, behind", "2026.10.18-" + h.c1[:7], h.c3, "which is behind"},
		{"hosted runs another branch", stamp(h.s1), h.c2, "which is neither " + h.c2[:12] + " nor after it"},
		{"unknown commit", "0.12.0+2026.11.01.abcdef0", h.c2, "which this checkout does not have"},
		{"dev build", "dev", h.c2, `build "dev", which names no commit`},
		{"no commit in the metadata", "0.12.0+2026.11.01", h.c2, "names no commit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bumped, err := Hosted(context.Background(), git, "https://gitstack.sh", c.build, c.commit)
			if bumped {
				t.Errorf("Hosted(%s, %s) reports a version-only child", c.build, c.commit[:7])
			}
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("Hosted(%s, %s) = %v; want nil", c.build, c.commit[:7], err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("Hosted(%s, %s) = %v; want an error containing %q", c.build, c.commit[:7], err, c.want)
			}
		})
	}
}

// releaseGo is internal/buildinfo/release.go with the given release and
// floors.
func releaseGo(release, minClient, minServer string) string {
	return "package buildinfo\n\n// Release is the release line.\nconst (\n" +
		"\tRelease = \"" + release + "\"\n" +
		"\t// MinClient is the oldest gs this server serves.\n" +
		"\tMinClient = \"" + minClient + "\"\n" +
		"\t// MinServer is the oldest server this gs talks to.\n" +
		"\tMinServer = \"" + minServer + "\"\n)\n"
}

// A release commit whose only change over what hosted runs is the Release
// line passes with hosted on its parent; anything more needs a deploy.
func TestHostedVersionOnlyChild(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	gitT(t, dir, "init", "--quiet", "--initial-branch=main")
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string, files map[string]string) string {
		t.Helper()
		for path, content := range files {
			write(path, content)
		}
		gitT(t, dir, "add", "-A")
		gitT(t, dir, "commit", "--quiet", "--allow-empty", "-m", msg)
		return gitT(t, dir, "rev-parse", "HEAD")
	}
	branch := func(name, from string) {
		gitT(t, dir, "switch", "--quiet", "-c", name, from)
	}
	prod := commit("feature", map[string]string{
		releaseFile: releaseGo("0.12.3", "0.9.0", "0.9.0"),
		"main.go":   "package main\n",
	})
	bump := commit("release: 0.12.4", map[string]string{releaseFile: releaseGo("0.12.4", "0.9.0", "0.9.0")})
	twoAhead := commit("release: 0.12.5", map[string]string{releaseFile: releaseGo("0.12.5", "0.9.0", "0.9.0")})
	branch("other-file", prod)
	otherFile := commit("release: 0.12.4 and a fix", map[string]string{
		releaseFile: releaseGo("0.12.4", "0.9.0", "0.9.0"),
		"main.go":   "package main\n\nfunc main() {}\n",
	})
	branch("floor", prod)
	floor := commit("release: 0.12.4 with a floor", map[string]string{releaseFile: releaseGo("0.12.4", "0.10.0", "0.9.0")})
	branch("floor-only", prod)
	floorOnly := commit("floor", map[string]string{releaseFile: releaseGo("0.12.3", "0.10.0", "0.9.0")})
	branch("comment", prod)
	comment := commit("release: 0.12.4 and a comment", map[string]string{
		releaseFile: strings.Replace(releaseGo("0.12.4", "0.9.0", "0.9.0"), "release line", "release", 1),
	})
	branch("empty", prod)
	empty := commit("nothing", nil)
	branch("merge", prod)
	gitT(t, dir, "merge", "--quiet", "--no-ff", "-m", "merge the bump", bump)
	merge := gitT(t, dir, "rev-parse", "HEAD")

	git := gitIn(dir)
	build := "0.12.3+2026.11.21." + prod[:7]
	behind := "which is behind"
	for _, c := range []struct {
		name, commit string
		bumped       bool
		want         string // "" for no refusal
	}{
		{"version-only child", bump, true, ""},
		{"child touching another file", otherFile, false, behind},
		{"child changing a floor too", floor, false, behind},
		{"child changing only a floor", floorOnly, false, behind},
		{"child changing a comment too", comment, false, behind},
		{"empty child", empty, false, behind},
		{"merge of the bump", merge, false, behind},
		{"two commits ahead", twoAhead, false, behind},
	} {
		t.Run(c.name, func(t *testing.T) {
			bumped, err := Hosted(context.Background(), git, "https://gitstack.sh", build, c.commit)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("Hosted = %v; want nil", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("Hosted = %v; want an error containing %q", err, c.want)
			case bumped != c.bumped:
				t.Fatalf("Hosted reports bumped %v; want %v", bumped, c.bumped)
			}
		})
	}
}

// hosted reads the build from the health check's header and runs the rule.
func TestRunHosted(t *testing.T) {
	h := newHistory(t)
	build := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		if build != "" {
			w.Header().Set(protocol.HeaderServer, build)
		}
		w.WriteHeader(http.StatusServiceUnavailable) // a server still waiting on its database runs its build all the same
	}))
	t.Cleanup(srv.Close)
	hosted := func(commit string) (int, string) {
		var out, errw bytes.Buffer
		code := runHosted([]string{"-commit", commit, "-site", srv.URL}, &out, &errw, gitIn(h.dir), srv.Client())
		return code, out.String() + errw.String()
	}

	build = "0.12.0+2026.11.01." + h.c3[:7]
	if code, out := hosted(h.c2); code != 0 || !strings.Contains(out, "includes "+h.c2) {
		t.Fatalf("hosted(c2) with c3 deployed = %d, %q; want 0", code, out)
	}
	build = "0.12.0+2026.11.01." + h.c1[:7]
	if code, out := hosted(h.c2); code != 1 || !strings.Contains(out, "refusing to release") || !strings.Contains(out, "mage deploy") {
		t.Fatalf("hosted(c2) with c1 deployed = %d, %q; want a refusal", code, out)
	}
	build = ""
	if code, out := hosted(h.c2); code != 1 || !strings.Contains(out, "without a "+protocol.HeaderServer+" header") {
		t.Fatalf("hosted with no header = %d, %q; want a refusal", code, out)
	}
	if code, _ := hosted(h.c2[:7]); code != 2 {
		t.Fatalf("hosted with a short commit = %d; want 2", code)
	}
}
