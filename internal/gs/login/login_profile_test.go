package login

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
)

func TestPersistProfileAtWritesIsolatedProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	gsDir := filepath.Join(home, ".config", "gs")

	// Seed a default-profile login first (legacy layout).
	if err := PersistAt(home, "http://one.example", "tok-default", true); err != nil {
		t.Fatalf("PersistAt: %v", err)
	}
	// Add a named profile without disturbing the default.
	if err := PersistProfileAt(home, "testacct", "http://two.example", "tok-test", "alice", true); err != nil {
		t.Fatalf("PersistProfileAt: %v", err)
	}

	// Named profile: own config.toml + token sidecar.
	profDir := filepath.Join(gsDir, "profiles", "testacct")
	cfg, err := clientconfig.LoadFrom(profDir)
	if err != nil {
		t.Fatalf("LoadFrom(profile): %v", err)
	}
	if cfg.Server != "http://two.example" || cfg.Token != "tok-test" || cfg.Handle != "alice" {
		t.Errorf("profile cfg = %+v", cfg)
	}
	tok, err := os.ReadFile(filepath.Join(profDir, "token"))
	if err != nil || string(tok) != "tok-test" {
		t.Errorf("profile token = %q, %v", tok, err)
	}

	// Default profile untouched.
	def, err := clientconfig.LoadFrom(gsDir)
	if err != nil {
		t.Fatalf("LoadFrom(default): %v", err)
	}
	if def.Server != "http://one.example" || def.Token != "tok-default" {
		t.Errorf("default cfg mutated by profile login: %+v", def)
	}
	defTok, err := os.ReadFile(filepath.Join(gsDir, "token"))
	if err != nil || string(defTok) != "tok-default" {
		t.Errorf("default token mutated: %q, %v", defTok, err)
	}

	// The shared dispatcher helper resolves via GS_PROFILE.
	helper, err := os.ReadFile(filepath.Join(gsDir, "credential-helper.sh"))
	if err != nil {
		t.Fatalf("read helper: %v", err)
	}
	for _, want := range []string{"GS_PROFILE", "profiles/$GS_PROFILE", "protocol=*"} {
		if !strings.Contains(string(helper), want) {
			t.Errorf("dispatcher helper missing %q:\n%s", want, helper)
		}
	}
}

// runHelper executes the dispatcher script the way git would (`sh <script>
// get`, the request on stdin) with a controlled HOME and GS_PROFILE,
// returning stdout and stderr.
func runHelper(t *testing.T, sh, home, profile, request string) (string, string) {
	t.Helper()
	cmd := exec.Command(sh, filepath.Join(home, ".config", "gs", "credential-helper.sh"), "get")
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	if profile != "" {
		cmd.Env = append(cmd.Env, "GS_PROFILE="+profile)
	}
	cmd.Stdin = strings.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper (GS_PROFILE=%q): %v\nstderr: %s", profile, err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

// TestCredentialHelperScript execs the written dispatcher with a real sh.
// The helper is the one entry point that sees a raw user-exported
// GS_PROFILE, so it must enforce the ValidateProfileName rule itself and
// fail closed (no output) on anything else.
func TestCredentialHelperScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("sh not available: %v", err)
	}
	home := t.TempDir()
	// Tokens with spaces, glob, and quote-hostile characters must
	// round-trip byte-exact (the pre-fix unquoted echo split and globbed).
	defaultToken := "tok default *  ?  [a-z] end"
	workToken := "tok-work $(nope) 'quoted' * end"
	if err := PersistProfileAt(home, "", "http://srv.example", defaultToken, "", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "work", "http://srv.example", workToken, "alice", true); err != nil {
		t.Fatal(err)
	}
	// Nothing in gs ever writes token-cache; a stray one (external tooling,
	// old experiments) must not shadow the real token.
	gsDir := filepath.Join(home, ".config", "gs")
	for _, p := range []string{
		filepath.Join(gsDir, "token-cache"),
		filepath.Join(gsDir, "profiles", "work", "token-cache"),
	} {
		if err := os.WriteFile(p, []byte("stale-cache"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name       string
		profile    string
		wantStdout string
	}{
		{"unset env answers default token", "", "username=gs\npassword=" + defaultToken + "\n"},
		{"literal default answers default token", "default", "username=gs\npassword=" + defaultToken + "\n"},
		{"named profile answers its own token", "work", "username=gs\npassword=" + workToken + "\n"},
		{"ghost profile fails closed", "ghost", ""},
		{"dot-dot traversal rejected", "..", ""},
		{"path traversal rejected", "../../../etc", ""},
		{"slash rejected", "a/b", ""},
		{"dash lead rejected", "-flag", ""},
		{"dotfile lead rejected", ".hidden", ""},
		{"space rejected", "sp ace", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runHelper(t, sh, home, tc.profile, "protocol=http\nhost=srv.example\n\n")
			if stdout != tc.wantStdout {
				t.Errorf("stdout = %q; want %q", stdout, tc.wantStdout)
			}
			if stderr != "" {
				t.Errorf("stderr = %q; want empty (no leaks)", stderr)
			}
		})
	}
}

func TestPersistProfileAtRejectsBadNames(t *testing.T) {
	home := t.TempDir()
	for _, bad := range []string{"../up", "a/b", ".."} {
		if err := PersistProfileAt(home, bad, "http://x", "t", "", true); err == nil {
			t.Errorf("PersistProfileAt(%q) = nil; want error", bad)
		}
	}
}

func TestPersistDefaultKeepsGlobalFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	gsDir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(gsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seed := "default_profile = \"work\"\n\n[update]\nnudge = \"24h\"\n"
	if err := os.WriteFile(filepath.Join(gsDir, "config.toml"), []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PersistAt(home, "http://x.example", "tok", true); err != nil {
		t.Fatalf("PersistAt: %v", err)
	}
	cfg, err := clientconfig.LoadFrom(gsDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultProfile != "work" {
		t.Errorf("default_profile = %q; login ate the global pointer", cfg.DefaultProfile)
	}
	if cfg.Update == nil || cfg.Update.Nudge != "24h" {
		t.Errorf("update prefs lost: %+v", cfg.Update)
	}
}

// revokeServer is an httptest server that accepts the full logout flow and
// records which tokens revoked devices.
func revokeServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"ulid": "u1", "handle": "t"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/devices":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"ulid": "01J0X", "name": "d"}})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLogoutNamedProfileRemovesOnlyThatProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(clientconfig.ProfileEnv, "")
	t.Chdir(t.TempDir())
	srv := revokeServer(t)

	if err := PersistAt(home, srv.URL, "tok-default", true); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "testacct", srv.URL, "tok-test", "alice", true); err != nil {
		t.Fatal(err)
	}
	// Point the global default at the profile being removed; logout must
	// clear the pointer so bare gs falls back instead of hard-erroring.
	gsDir := filepath.Join(home, ".config", "gs")
	global, err := clientconfig.LoadFrom(gsDir)
	if err != nil {
		t.Fatal(err)
	}
	global.DefaultProfile = "testacct"
	if err := clientconfig.SaveAt(gsDir, global); err != nil {
		t.Fatal(err)
	}

	if err := Logout("testacct"); err != nil {
		t.Fatalf("Logout(testacct): %v", err)
	}
	if _, err := os.Stat(filepath.Join(gsDir, "profiles", "testacct")); !os.IsNotExist(err) {
		t.Errorf("profile dir survives logout; err=%v", err)
	}
	// Default profile untouched.
	if _, err := os.Stat(filepath.Join(gsDir, "token")); err != nil {
		t.Errorf("default token removed by profile logout: %v", err)
	}
	def, err := clientconfig.LoadFrom(gsDir)
	if err != nil || def.Token != "tok-default" {
		t.Errorf("default config damaged: %+v, %v", def, err)
	}
	if def.DefaultProfile != "" {
		t.Errorf("default_profile still %q; want cleared", def.DefaultProfile)
	}
}

func TestLogoutNamedProfileIdempotentWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Logout("ghost"); err != nil {
		t.Errorf("Logout(ghost) = %v; want nil (idempotent)", err)
	}
}

func TestLogoutBareErrorsOnGhostEnvProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	if err := PersistAt(home, "http://x.example", "tok", true); err != nil {
		t.Fatal(err)
	}
	t.Setenv(clientconfig.ProfileEnv, "ghost")
	err := Logout("")
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("Logout with ghost GS_PROFILE = %v; want hard error, not a default logout", err)
	}
	// The default profile must be untouched.
	if _, statErr := os.Stat(filepath.Join(home, ".config", "gs", "token")); statErr != nil {
		t.Errorf("default token removed despite resolution error: %v", statErr)
	}
}

func TestStatusNamesTheAnsweringProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"ulid": "u2", "handle": "alice"})
		case "/api/v1/devices":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		}
	}))
	defer srv.Close()
	if err := PersistProfileAt(home, "testacct", srv.URL, "tok-test", "alice", true); err != nil {
		t.Fatal(err)
	}
	t.Setenv(clientconfig.ProfileEnv, "testacct")

	var out bytes.Buffer
	if err := Status(&out, false); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !strings.Contains(out.String(), "testacct (via GS_PROFILE)") {
		t.Errorf("status output does not name the answering profile:\n%s", out.String())
	}
}

func TestSetProfileCAFileAndReloginKeepsIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	profDir := filepath.Join(home, ".config", "gs", "profiles", "sandbox-1-dev")
	caFile := filepath.Join(t.TempDir(), "rootCA.pem")
	caOf := func() string {
		t.Helper()
		cfg, err := clientconfig.LoadFrom(profDir)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.CAFile
	}

	if err := SetProfileCAFile(home, "sandbox-1-dev", caFile); err == nil {
		t.Fatal("SetProfileCAFile on a missing profile = nil; want error")
	}
	if err := PersistProfileAt(home, "sandbox-1-dev", "https://127.0.0.1:1", "tok", "dev", true); err != nil {
		t.Fatal(err)
	}
	if err := SetProfileCAFile(home, "sandbox-1-dev", caFile); err != nil {
		t.Fatal(err)
	}
	if got := caOf(); got != caFile {
		t.Fatalf("ca_file = %q, want %q", got, caFile)
	}

	// Re-login to the same server keeps the CA; another server drops it.
	if err := PersistProfileAt(home, "sandbox-1-dev", "https://127.0.0.1:1/", "tok2", "dev", true); err != nil {
		t.Fatal(err)
	}
	if got := caOf(); got != caFile {
		t.Errorf("same-server re-login: ca_file = %q, want %q", got, caFile)
	}
	if err := PersistProfileAt(home, "sandbox-1-dev", "https://127.0.0.1:2", "tok3", "dev", true); err != nil {
		t.Fatal(err)
	}
	if got := caOf(); got != "" {
		t.Errorf("other-server re-login: ca_file = %q, want it dropped", got)
	}

	if err := SetProfileCAFile(home, "sandbox-1-dev", caFile); err != nil {
		t.Fatal(err)
	}
	if err := SetProfileCAFile(home, "sandbox-1-dev", ""); err != nil {
		t.Fatal(err)
	}
	if got := caOf(); got != "" {
		t.Errorf("cleared ca_file = %q", got)
	}
}
