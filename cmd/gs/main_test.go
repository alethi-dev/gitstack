package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/urfave/cli/v3"
)

func TestVersionFlagUsesBuildInfoVersion(t *testing.T) {
	restore := setBuildInfo(t, "v1.2.3", "abc123", "2026-06-06T00:00:00Z", "test")
	defer restore()

	var out bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &out

	if err := cmd.Run(context.Background(), []string{"gs", "--version"}); err != nil {
		t.Fatalf("Run(--version): %v", err)
	}
	if got, want := strings.TrimSpace(out.String()), "gs version v1.2.3"; got != want {
		t.Fatalf("version output = %q, want %q", got, want)
	}
}

func TestVersionCommandPrintsBuildMetadata(t *testing.T) {
	restore := setBuildInfo(t, "v1.2.3", "abc123", "2026-06-06T00:00:00Z", "test")
	defer restore()
	setupFreezeTest(t) // no login: the server line must not reach the network

	var out bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &out

	if err := cmd.Run(context.Background(), []string{"gs", "version"}); err != nil {
		t.Fatalf("Run(version): %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"gs v1.2.3",
		"commit: abc123",
		"built: 2026-06-06T00:00:00Z",
		"built-by: test",
		"go: " + runtime.Version(),
		"platform: " + runtime.GOOS + "/" + runtime.GOARCH,
		"server: not configured",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("version output missing %q:\n%s", want, got)
		}
	}
}

// TestVersionCommandServerLine covers the server line: the configured
// server's host and the build its X-GS-Server-Version header names, and
// "unreachable" (still exit 0) when the server does not answer.
func TestVersionCommandServerLine(t *testing.T) {
	home := setupFreezeTest(t)
	var gotClient string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			t.Errorf("probe path = %s, want /api/v1/health", r.URL.Path)
		}
		gotClient = r.Header.Get(protocol.HeaderClient)
		w.Header().Set(protocol.HeaderServer, "2026.10.02-01ad601")
	}))
	writeConfig := func(server string) {
		t.Helper()
		dir := filepath.Join(home, ".config", "gs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \""+server+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func() string {
		t.Helper()
		var out bytes.Buffer
		cmd := newCommand()
		cmd.Writer = &out
		if err := cmd.Run(context.Background(), []string{"gs", "version"}); err != nil {
			t.Fatalf("Run(version): %v", err)
		}
		return out.String()
	}

	writeConfig(srv.URL)
	host := strings.TrimPrefix(srv.URL, "http://")
	if got, want := run(), "server: "+host+" build 2026.10.02-01ad601\n"; !strings.HasSuffix(got, want) {
		t.Errorf("version output = %q, want it to end with %q", got, want)
	}
	if gotClient != buildinfo.Version {
		t.Errorf("probe sent client version %q, want %q", gotClient, buildinfo.Version)
	}

	srv.Close()
	if got := run(); !strings.HasSuffix(got, "server: unreachable\n") {
		t.Errorf("version output with the server down = %q, want a server: unreachable line", got)
	}
}

func TestUnknownCommandDoesNotRunStackAndSuggests(t *testing.T) {
	cmd := newCommand()

	err := cmd.Run(context.Background(), []string{"gs", "comit"})
	if err == nil {
		t.Fatal("Run(comit) succeeded, want unknown command error")
	}
	got := err.Error()
	for _, want := range []string{
		`unknown command "comit"`,
		`Did you mean "commit"?`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("unknown command error missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "could not infer repo from origin") {
		t.Fatalf("unknown command fell through to stack:\n%s", got)
	}
}

func TestBlockedGitGuessTeachesGitStackVerb(t *testing.T) {
	cmd := newCommand()

	err := cmd.Run(context.Background(), []string{"gs", "pull"})
	if err == nil {
		t.Fatal("Run(pull) succeeded, want guidance error")
	}
	if got, want := err.Error(), "use `gs sync`"; !strings.Contains(got, want) {
		t.Fatalf("pull guidance missing %q:\n%s", want, got)
	}
}

func TestAllowedRemoteArgs(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"-v"}, true},
		{[]string{"get-url", "origin"}, true},
		{[]string{"show"}, true},
		{[]string{"show", "origin"}, true},
		{[]string{"set-url", "origin", "https://gitstack.example/acme/web-archive.git"}, true},
		{[]string{"set-url", "--push", "origin", "x"}, false},
		{[]string{"set-url", "--add", "origin", "x"}, false},
		{[]string{"set-url", "origin"}, false},
		{[]string{"add", "origin", "x"}, false},
		{[]string{"-v", "extra"}, false},
	}
	for _, tc := range cases {
		if got := allowedRemoteArgs(tc.args); got != tc.want {
			t.Fatalf("allowedRemoteArgs(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestRedesignedCommandSurfaceFirstSlice(t *testing.T) {
	cmd := newCommand()

	for _, name := range []string{"submit", "top", "branch", "review", "diff", "log", "show", "blame", "grep", "fetch", "remote"} {
		if findCommand(cmd.Commands, name, true) == nil {
			t.Fatalf("missing root command %q", name)
		}
	}
	for _, name := range []string{"branches", "reviews", "return"} {
		if findCommand(cmd.Commands, name, false) != nil {
			t.Fatalf("old public root command %q is still present", name)
		}
	}

	// `auth` was removed in the first redesign slice and deliberately
	// reintroduced for auth profiles (issue #245) with list/use only.
	authCmd := findCommand(cmd.Commands, "auth", true)
	if authCmd == nil {
		t.Fatal("missing auth command")
	}
	for _, name := range []string{"list", "use"} {
		if findCommand(authCmd.Commands, name, true) == nil {
			t.Fatalf("missing auth subcommand %q", name)
		}
	}

	reviewCmd := findCommand(cmd.Commands, "review", true)
	if reviewCmd == nil {
		t.Fatal("missing review command")
	}
	for _, name := range []string{"list", "create", "fold", "approve", "unapprove", "reviewers"} {
		if findCommand(reviewCmd.Commands, name, true) == nil {
			t.Fatalf("missing review subcommand %q", name)
		}
	}
	for _, name := range []string{"submit", "merge", "no-lgtm", "add-reviewer", "remove-reviewer"} {
		if findCommand(reviewCmd.Commands, name, false) != nil {
			t.Fatalf("old public review subcommand %q is still present", name)
		}
	}
	if findCommand(reviewCmd.Commands, "lgtm", true) != nil {
		t.Fatalf("review lgtm is still registered; approve replaced it")
	}
}

func TestProfileFromArgs(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"absent", []string{"stack"}, ""},
		{"root position", []string{"--profile", "work", "stack"}, "work"},
		{"subcommand position", []string{"stack", "--profile", "work"}, "work"},
		{"double-dash equals", []string{"--profile=work", "stack"}, "work"},
		{"single-dash equals", []string{"-profile=work", "stack"}, "work"},
		{"single-dash space", []string{"-profile", "work", "stack"}, "work"},
		{"missing value at end", []string{"stack", "--profile"}, ""},
		{"dash value discarded", []string{"--profile", "--json", "stack"}, ""},
		{"flag-value repro discards next flag", []string{"review", "comment", "r1", "-m", "--profile", "--file", "f", "--line", "3"}, ""},
		{"stops at bare double dash", []string{"log", "--", "--profile", "work"}, ""},
		{"repeated flag last wins", []string{"--profile", "a", "stack", "--profile", "b"}, "b"},
		{"repeated equals form last wins", []string{"--profile=a", "stack", "--profile=b"}, "b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := profileFromArgs(tc.args); got != tc.want {
				t.Errorf("profileFromArgs(%v) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

// setupFreezeTest isolates profile resolution: temp HOME, cwd outside any
// git repo, no override, no frozen resolution left behind.
func setupFreezeTest(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(config.TokenEnv, "")
	t.Setenv(config.ServerEnv, "")
	t.Chdir(t.TempDir())
	config.SetProfileOverride("")
	config.UnfreezeProfile()
	t.Cleanup(func() {
		config.SetProfileOverride("")
		config.UnfreezeProfile()
	})
	return home
}

func writeNamedProfile(t *testing.T, home, name string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "gs", "profiles", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \"http://x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFreezeProfileEnv(t *testing.T) {
	// Regression for the mixed-identity hole: a stale inherited GS_PROFILE
	// must not survive when the invocation resolves to the default profile
	// (e.g. `GS_PROFILE=work gs --profile default push`), or spawned git
	// authenticates as a different identity than the HTTP API.
	t.Run("stale env overwritten when default wins", func(t *testing.T) {
		home := setupFreezeTest(t)
		writeNamedProfile(t, home, "work")
		t.Setenv(config.ProfileEnv, "work")
		config.SetProfileOverride(config.DefaultProfileName)

		freezeProfileEnv()
		if got := os.Getenv(config.ProfileEnv); got != config.DefaultProfileName {
			t.Errorf("GS_PROFILE = %q after default-profile resolution; want %q", got, config.DefaultProfileName)
		}
	})
	t.Run("named profile exported", func(t *testing.T) {
		home := setupFreezeTest(t)
		writeNamedProfile(t, home, "work")
		t.Setenv(config.ProfileEnv, "work")

		freezeProfileEnv()
		if got := os.Getenv(config.ProfileEnv); got != "work" {
			t.Errorf("GS_PROFILE = %q; want work", got)
		}
	})
	t.Run("plain default keeps env clean", func(t *testing.T) {
		setupFreezeTest(t)
		t.Setenv(config.ProfileEnv, "") // registers cleanup; empty == unset for resolution

		freezeProfileEnv()
		if got := os.Getenv(config.ProfileEnv); got != "" {
			t.Errorf("GS_PROFILE = %q; plain invocations must keep a clean env", got)
		}
	})
}

func TestFreezeProfileEnvAppliesProfileCAFile(t *testing.T) {
	stubCA := func(t *testing.T) *[]string {
		t.Helper()
		var calls []string
		orig := useCAFile
		useCAFile = func(f string) { calls = append(calls, f) }
		t.Cleanup(func() { useCAFile = orig })
		for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1"} {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
		return &calls
	}
	writeProfile := func(t *testing.T, home, body string) {
		t.Helper()
		dir := filepath.Join(home, ".config", "gs", "profiles", "sandbox-1-dev")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("ca_file pins the client and git", func(t *testing.T) {
		calls := stubCA(t)
		home := setupFreezeTest(t)
		writeProfile(t, home, "server = \"https://127.0.0.1:1\"\nca_file = \"/ca/rootCA.pem\"\n")
		t.Setenv(config.ProfileEnv, "sandbox-1-dev")
		// An entry the caller already set must survive.
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "core.fsync")
		t.Setenv("GIT_CONFIG_VALUE_0", "none")

		freezeProfileEnv()
		if len(*calls) != 1 || (*calls)[0] != "/ca/rootCA.pem" {
			t.Errorf("useCAFile calls = %v, want [/ca/rootCA.pem]", *calls)
		}
		want := map[string]string{
			"GIT_CONFIG_COUNT":   "2",
			"GIT_CONFIG_KEY_0":   "core.fsync",
			"GIT_CONFIG_KEY_1":   "http.https://127.0.0.1:1/.sslCAInfo",
			"GIT_CONFIG_VALUE_1": "/ca/rootCA.pem",
		}
		for k, v := range want {
			if got := os.Getenv(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
	})
	t.Run("no ca_file leaves the default client and git alone", func(t *testing.T) {
		calls := stubCA(t)
		home := setupFreezeTest(t)
		writeProfile(t, home, "server = \"https://gitstack.sh\"\n")
		t.Setenv(config.ProfileEnv, "sandbox-1-dev")

		freezeProfileEnv()
		if len(*calls) != 0 {
			t.Errorf("useCAFile called %v for a profile without ca_file", *calls)
		}
		if got := os.Getenv("GIT_CONFIG_COUNT"); got != "" {
			t.Errorf("GIT_CONFIG_COUNT = %q, want unset", got)
		}
	})
}

func findCommand(commands []*cli.Command, name string, includeHidden bool) *cli.Command {
	for _, command := range commands {
		if command.Name == name {
			if command.Hidden && !includeHidden {
				return nil
			}
			return command
		}
		for _, alias := range command.Aliases {
			if alias == name {
				if command.Hidden && !includeHidden {
					return nil
				}
				return command
			}
		}
	}
	return nil
}

func setBuildInfo(t *testing.T, version, commit, date, builtBy string) func() {
	t.Helper()
	oldVersion := buildinfo.Version
	oldCommit := buildinfo.Commit
	oldDate := buildinfo.Date
	oldBuiltBy := buildinfo.BuiltBy
	buildinfo.Version = version
	buildinfo.Commit = commit
	buildinfo.Date = date
	buildinfo.BuiltBy = builtBy
	return func() {
		buildinfo.Version = oldVersion
		buildinfo.Commit = oldCommit
		buildinfo.Date = oldDate
		buildinfo.BuiltBy = oldBuiltBy
	}
}
