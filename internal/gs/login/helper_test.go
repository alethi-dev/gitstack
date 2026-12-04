package login

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// helperShells are the POSIX shells on this machine to run the helper
// under: sh always, plus dash and bash in POSIX mode when present, so a
// bash-ism that sh happens to accept still fails a test.
func helperShells(t *testing.T) [][]string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("sh not available: %v", err)
	}
	shells := [][]string{{sh}}
	if dash, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, []string{dash})
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		shells = append(shells, []string{bash, "--posix"})
	}
	return shells
}

// runHelperIn runs the installed helper under shell with HOME=home, the
// given GS_PROFILE ("" unset) and the request on stdin.
func runHelperIn(t *testing.T, shell []string, home, profile, request string) string {
	t.Helper()
	args := append(append([]string{}, shell[1:]...), helperScriptPath(home), "get")
	cmd := exec.Command(shell[0], args...)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	if profile != "" {
		cmd.Env = append(cmd.Env, "GS_PROFILE="+profile)
	}
	cmd.Stdin = strings.NewReader(request)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v helper (GS_PROFILE=%q): %v\n%s", shell, profile, err, out)
	}
	return string(out)
}

func request(protocol, host string) string {
	return "protocol=" + protocol + "\nhost=" + host + "\n\n"
}

func answerFor(token string) string { return "username=gs\npassword=" + token + "\n" }

// TestCredentialHelperAnswersOnlyItsServer is the core property: each login
// adds a helper entry for its server to the global git config, and old
// entries stay, so git runs the helper for servers the answering profile
// was never signed in to. The helper must answer only for the profile's own
// server.
func TestCredentialHelperAnswersOnlyItsServer(t *testing.T) {
	home := t.TempDir()
	if err := PersistProfileAt(home, "", "https://new.example", "tok-new", "", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "work", "https://work.example:8443/forge/", "tok-work", "", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "sandbox-1-dev", "http://127.0.0.1:20001", "tok-dev", "", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "sandbox-1-dev2", "http://127.0.0.1:20001", "tok-dev2", "", true); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, profile, req, want string
	}{
		{"default answers its own server", "", request("https", "new.example"), answerFor("tok-new")},
		{"default port is the same server", "", request("https", "new.example:443"), answerFor("tok-new")},
		{"host case is ignored", "", request("HTTPS", "New.Example"), answerFor("tok-new")},
		{"another server gets nothing", "", request("https", "old.example"), ""},
		{"same host over http gets nothing", "", request("http", "new.example"), ""},
		{"same host on another port gets nothing", "", request("https", "new.example:8443"), ""},
		{"a lookalike host gets nothing", "", request("https", "new.example.evil"), ""},
		{"raw git finds the one profile for a host", "", request("https", "work.example:8443"), answerFor("tok-work")},
		{"raw git refuses to pick between two profiles", "", request("http", "127.0.0.1:20001"), ""},
		{"GS_PROFILE answers its own server", "sandbox-1-dev2", request("http", "127.0.0.1:20001"), answerFor("tok-dev2")},
		{"GS_PROFILE never answers another server", "work", request("https", "new.example"), ""},
		{"GS_PROFILE=default is the default profile", "default", request("https", "new.example"), answerFor("tok-new")},
		{"GS_PROFILE=default never answers another server", "default", request("https", "work.example:8443"), ""},
		{"no host in the request gets nothing", "", "protocol=https\n\n", ""},
		{"empty request gets nothing", "", "", ""},
	}
	for _, shell := range helperShells(t) {
		for _, tc := range cases {
			t.Run(filepath.Base(shell[0])+"/"+tc.name, func(t *testing.T) {
				if got := runHelperIn(t, shell, home, tc.profile, tc.req); got != tc.want {
					t.Errorf("answer = %q; want %q", got, tc.want)
				}
			})
		}
	}
}

// TestCredentialHelperSkipsSignedOutProfiles: a profile without a token does
// not answer, and does not make the host ambiguous either.
func TestCredentialHelperSkipsSignedOutProfiles(t *testing.T) {
	home := t.TempDir()
	if err := PersistProfileAt(home, "a", "https://srv.example", "tok-a", "", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "b", "https://srv.example", "tok-b", "", true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, ".config", "gs", "profiles", "b", "token")); err != nil {
		t.Fatal(err)
	}
	for _, shell := range helperShells(t) {
		if got := runHelperIn(t, shell, home, "", request("https", "srv.example")); got != answerFor("tok-a") {
			t.Errorf("%v: answer = %q; want profile a's", shell, got)
		}
		if got := runHelperIn(t, shell, home, "b", request("https", "srv.example")); got != "" {
			t.Errorf("%v: signed-out profile b answered %q", shell, got)
		}
	}
}

// TestCredentialHelperReadsHandEditedConfig: the server line may use either
// TOML quote style, spacing, and a trailing comment; a [table] below the top
// keys ends the search.
func TestCredentialHelperReadsHandEditedConfig(t *testing.T) {
	home := t.TempDir()
	if err := PersistProfileAt(home, "", "https://srv.example", "tok", "", true); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, ".config", "gs", "config.toml")
	for _, body := range []string{
		"server = \"https://srv.example\"\ntoken = \"tok\"\n",
		"  server='HTTPS://SRV.EXAMPLE:443/'   # mine\n",
		"# a comment = here\nserver = 'https://srv.example'",
	} {
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, shell := range helperShells(t) {
			if got := runHelperIn(t, shell, home, "", request("https", "srv.example")); got != answerFor("tok") {
				t.Errorf("%v config %q: answer = %q; want the token", shell, body, got)
			}
		}
	}
	// A server key under a table is not the profile's server.
	if err := os.WriteFile(cfgPath, []byte("[update]\nserver = 'https://srv.example'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, shell := range helperShells(t) {
		if got := runHelperIn(t, shell, home, "", request("https", "srv.example")); got != "" {
			t.Errorf("%v: a table's server key answered %q", shell, got)
		}
	}
}

// TestCredentialHelperThroughGit runs the lookup git does for a fetch from
// a server the user signed in to long ago: the stale credential.<old>.helper
// entry still runs the helper, which must answer nothing there and still
// answer for the current server.
func TestCredentialHelperThroughGit(t *testing.T) {
	home := isolatedGitGlobal(t)
	t.Setenv("GS_PROFILE", "")
	// An older login to old.example, then a login to new.example over the
	// default profile: the old entry stays in the global git config.
	if err := PersistAt(home, "https://old.example", "tok-old", false); err != nil {
		t.Fatal(err)
	}
	if err := PersistAt(home, "https://new.example", "tok-new", false); err != nil {
		t.Fatal(err)
	}
	if len(helperValues(t, "https://old.example")) == 0 {
		t.Fatal("setup: the old server's helper entry is gone")
	}
	fill := func(host string) string {
		t.Helper()
		cmd := exec.Command("git", "credential", "fill")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=" + host + "\npath=x.git\n\n")
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if got := fill("new.example"); !strings.Contains(got, "password=tok-new\n") {
		t.Errorf("fill for the current server = %q; want its token", got)
	}
	if got := fill("old.example"); strings.Contains(got, "tok-new") || strings.Contains(got, "password=") {
		t.Errorf("fill for the old server = %q; want no credential", got)
	}
}

func TestUpgradeHelperScript(t *testing.T) {
	home := t.TempDir()
	path := helperScriptPath(home)

	// No helper: nothing is created.
	if changed, err := UpgradeHelperScript(home); err != nil || changed {
		t.Fatalf("no helper: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("UpgradeHelperScript created a helper: %v", err)
	}

	// The helper an older gs wrote (no format line) is replaced.
	old := "#!/bin/sh\n# gs credential helper. gs exports GS_PROFILE ...\n[ \"$1\" = \"get\" ] || exit 0\necho username=gs\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if changed, err := UpgradeHelperScript(home); err != nil || !changed {
		t.Fatalf("old helper: changed=%v err=%v", changed, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != helperScript {
		t.Fatalf("upgraded helper is not the current one (err %v)", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("upgraded helper mode = %v, %v; want 0700", fi.Mode().Perm(), err)
	}

	// The current helper is left alone.
	if changed, err := UpgradeHelperScript(home); err != nil || changed {
		t.Errorf("current helper: changed=%v err=%v", changed, err)
	}

	// A newer gs's helper is never downgraded.
	newer := "#!/bin/sh\n" + helperFormatPrefix + "99\nexit 0\n"
	if err := os.WriteFile(path, []byte(newer), 0o700); err != nil {
		t.Fatal(err)
	}
	if changed, err := UpgradeHelperScript(home); err != nil || changed {
		t.Errorf("newer helper: changed=%v err=%v", changed, err)
	}
	if body, _ := os.ReadFile(path); string(body) != newer {
		t.Error("UpgradeHelperScript replaced a newer helper")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".credential-helper-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestLoginKeepsNewerHelper: a login with this gs leaves a helper of a
// higher format alone, and still replaces one of an older format.
func TestLoginKeepsNewerHelper(t *testing.T) {
	home := t.TempDir()
	path := helperScriptPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	newer := "#!/bin/sh\n" + helperFormatPrefix + "3\nexit 0\n"
	if err := os.WriteFile(path, []byte(newer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "", "https://srv.example", "tok", "", true); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != newer {
		t.Fatalf("login replaced a format-3 helper (err %v):\n%s", err, body)
	}

	old := "#!/bin/sh\n# gs credential helper\n[ \"$1\" = \"get\" ] || exit 0\necho username=gs\n"
	if err := os.WriteFile(path, []byte(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "", "https://srv.example", "tok", "", true); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != helperScript {
		t.Fatalf("login left a format-1 helper in place (err %v)", err)
	}
}
