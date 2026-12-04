package config

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadRuntimeReadsDotEnvConfig(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	t.Chdir(dir)

	dataDir := filepath.Join(dir, "data")
	envBody := strings.Join([]string{
		"GITSTACK_STORAGE_SCRATCH=" + dataDir,
		"GITSTACK_SECRET_KEY=test-dotenv-key",
		"PORT=19090",
		"GITSTACK_PUBLIC_URL=https://gitstack.test",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNUP_MODE=allowlist",
		"GITSTACK_AUTH_ALLOWLIST=alice,bob",
		"GITSTACK_SIGNUP_HOURLY_CAP=120",
		"GITSTACK_HOSTED=true",
		"GITSTACK_PASSKEY_SIGNUP=true",
		"GITSTACK_GH_CLIENT_ID=Iv1.test",
		"GITSTACK_GH_CLIENT_SECRET=oauth-secret",
		"GITSTACK_GH_APP_MODE=local",
		"GITSTACK_GH_APP_ID=",
		"GITSTACK_GH_APP_CLIENT_ID=Iv1.app",
		"GITSTACK_GH_APP_CLIENT_SECRET=app-secret",
		"GITSTACK_GH_APP_LOCAL_REPO_ROOT=" + filepath.Join(dir, "github"),
		"GITSTACK_SERVER_COMMIT_AUTHOR_NAME=GitStack Bot",
		"GITSTACK_SERVER_COMMIT_AUTHOR_EMAIL=bot@example.com",
		"GITSTACK_SERVER_COMMITTER_NAME=GitStack Committer",
		"GITSTACK_SERVER_COMMITTER_EMAIL=committer@example.com",
		"GITSTACK_SIGN_COMMITS=true",
		"GITSTACK_SIGNING_KEY=" + filepath.Join(dir, "signing_key.pub"),
		"GITSTACK_SIGNING_FORMAT=ssh",
		"GITSTACK_SIGNING_PROGRAM=/usr/bin/ssh-keygen",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.EnvFile != filepath.Join(dir, ".env") {
		t.Fatalf("EnvFile = %q; want .env path", rt.EnvFile)
	}
	cfg := rt.Config
	if cfg.Listen != "0.0.0.0:19090" {
		t.Errorf("Listen = %q", cfg.Listen)
	}
	if cfg.RepoRoot != filepath.Join(dataDir, "core", "repos") {
		t.Errorf("RepoRoot = %q", cfg.RepoRoot)
	}
	if fi, err := os.Stat(cfg.RepoRoot); err != nil || !fi.IsDir() {
		t.Errorf("the repo root is not made: %v", err)
	}
	if cfg.Socket != "/tmp/gitstack.sock" {
		t.Errorf("Socket = %q", cfg.Socket)
	}
	if rt.Token != "test-dotenv-key" {
		t.Fatalf("Token = %q; want test-dotenv-key", rt.Token)
	}
	if cfg.GitHubOAuth.ClientID != "Iv1.test" || cfg.GitHubOAuth.ClientSecret != "oauth-secret" {
		t.Errorf("GitHubOAuth = %+v", cfg.GitHubOAuth)
	}
	if cfg.GitHubOAuth.CallbackURL != "https://gitstack.test/auth/github/callback" {
		t.Errorf("CallbackURL = %q", cfg.GitHubOAuth.CallbackURL)
	}
	if cfg.GitHubApp.Mode != "local" || cfg.GitHubApp.LocalRepoRoot != filepath.Join(dir, "github") {
		t.Errorf("GitHubApp = %+v", cfg.GitHubApp)
	}
	if cfg.GitHubApp.ClientID != "Iv1.app" || cfg.GitHubApp.ClientSecret != "app-secret" {
		t.Errorf("GitHubApp client = %+v", cfg.GitHubApp)
	}
	if cfg.GitHubApp.UserCallbackURL != "https://gitstack.test/github/app/user/callback" {
		t.Errorf("GitHubApp.UserCallbackURL = %q", cfg.GitHubApp.UserCallbackURL)
	}
	if !cfg.Auth.Hosted || !cfg.Auth.PasskeySignup {
		t.Errorf("Auth hosted %v, passkey signup %v; want both on", cfg.Auth.Hosted, cfg.Auth.PasskeySignup)
	}
	if !cfg.Auth.DevAuth || cfg.Auth.SignupMode != "allowlist" {
		t.Errorf("Auth = %+v", cfg.Auth)
	}
	if len(cfg.Auth.Allowlist) != 2 || cfg.Auth.Allowlist[0] != "alice" || cfg.Auth.Allowlist[1] != "bob" {
		t.Errorf("Allowlist = %#v", cfg.Auth.Allowlist)
	}
	if cfg.Auth.SignupHourlyCap != 120 {
		t.Errorf("SignupHourlyCap = %d; want 120", cfg.Auth.SignupHourlyCap)
	}
	if cfg.Commit.AuthorName != "GitStack Bot" || cfg.Commit.AuthorEmail != "bot@example.com" {
		t.Errorf("Commit author = %+v", cfg.Commit)
	}
	if cfg.Commit.CommitterName != "GitStack Committer" || cfg.Commit.CommitterEmail != "committer@example.com" {
		t.Errorf("Commit committer = %+v", cfg.Commit)
	}
	if !cfg.Commit.Signing.Enabled || cfg.Commit.Signing.Format != "ssh" {
		t.Errorf("Commit signing = %+v", cfg.Commit.Signing)
	}
	if cfg.Commit.Signing.Key != filepath.Join(dir, "signing_key.pub") || cfg.Commit.Signing.Program != "/usr/bin/ssh-keygen" {
		t.Errorf("Commit signing key/program = %+v", cfg.Commit.Signing)
	}
	if cfg.CanonicalPublicURL != "https://gitstack.test" {
		t.Errorf("CanonicalPublicURL = %q", cfg.CanonicalPublicURL)
	}
}

func TestRuntimePublicURLProvenance(t *testing.T) {
	tests := []struct {
		name          string
		publicURL     string
		railwayDomain string
		wantEffective string
		wantCanonical string
	}{
		{
			name:          "explicit environment",
			publicURL:     "https://gitstack.example///",
			wantEffective: "https://gitstack.example",
			wantCanonical: "https://gitstack.example",
		},
		{
			name:          "explicit localhost remains canonical",
			publicURL:     "http://localhost:19090/",
			wantEffective: "http://localhost:19090",
			wantCanonical: "http://localhost:19090",
		},
		{
			name:          "Railway domain only",
			railwayDomain: "gitstack-production.up.railway.app/",
			wantEffective: "https://gitstack-production.up.railway.app",
			wantCanonical: "https://gitstack-production.up.railway.app",
		},
		{
			name:          "synthesized localhost fallback",
			wantEffective: "http://localhost:18080",
			wantCanonical: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt, err := runtimeFromEnv(envRuntime{
				PublicURL:           tt.publicURL,
				RailwayPublicDomain: tt.railwayDomain,
				StorageScratch:      t.TempDir(),
				Port:                "18080",
				SecretKey:           "test-public-url-provenance-key",
			}, "")
			if err != nil {
				t.Fatalf("runtimeFromEnv: %v", err)
			}
			if got := rt.Config.PublicURL; got != tt.wantEffective {
				t.Errorf("PublicURL = %q; want %q", got, tt.wantEffective)
			}
			if got := rt.Config.CanonicalPublicURL; got != tt.wantCanonical {
				t.Errorf("CanonicalPublicURL = %q; want %q", got, tt.wantCanonical)
			}
		})
	}
}

// TestLoadRuntimeSignupHourlyCapDefaults pins the fail-safe default: an
// operator who never heard of the knob still gets a bounded open-mode
// signup rate (#201). Explicit 0 is the documented opt-out.
func TestLoadRuntimeSignupHourlyCapDefaults(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(dir, "data"))
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", "test-signup-cap-key")

	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Auth.SignupHourlyCap != 60 {
		t.Errorf("SignupHourlyCap = %d; want default 60", rt.Config.Auth.SignupHourlyCap)
	}

	t.Setenv("GITSTACK_SIGNUP_HOURLY_CAP", "0")
	rt, err = LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime with cap=0: %v", err)
	}
	if rt.Config.Auth.SignupHourlyCap != 0 {
		t.Errorf("SignupHourlyCap = %d; want explicit 0", rt.Config.Auth.SignupHourlyCap)
	}
}

// TestLoadRuntimeTrustedProxies: unset is the older rule, a list is
// parsed, and an entry the server cannot read refuses to start, naming
// the variable.
func TestLoadRuntimeTrustedProxies(t *testing.T) {
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", "test-trusted-proxies-key")

	rt, err := CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime unset: %v", err)
	}
	if rt.Config.TrustedProxies.Set() {
		t.Errorf("TrustedProxies set with GITSTACK_TRUSTED_PROXIES unset: %q", rt.Config.TrustedProxies.Entries())
	}

	t.Setenv("GITSTACK_TRUSTED_PROXIES", "100.64.0.0/10, cloudflare")
	rt, err = CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime set: %v", err)
	}
	if got, want := rt.Config.TrustedProxies.Entries(), []string{"100.64.0.0/10", "cloudflare"}; !slices.Equal(got, want) {
		t.Errorf("TrustedProxies = %q; want %q", got, want)
	}

	t.Setenv("GITSTACK_TRUSTED_PROXIES", "private,railway")
	if _, err := CheckRuntime(); err == nil || !strings.Contains(err.Error(), "GITSTACK_TRUSTED_PROXIES") {
		t.Errorf("CheckRuntime with a bad entry = %v; want an error naming GITSTACK_TRUSTED_PROXIES", err)
	}
}

// TestLoadRuntimePublicURLMakesRequestsSecure: an https public URL marks
// every request secure (cookies carry Secure, URLs say https), whatever
// the proxy settings; an http one leaves it to the request.
func TestLoadRuntimePublicURLMakesRequestsSecure(t *testing.T) {
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_SECRET_KEY", "test-public-url-secure-key")
	t.Setenv("GITSTACK_PUBLIC_URL", "https://git.example.com")
	rt, err := CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "http://git.example.com/", nil)
	if !rt.Config.TrustedProxies.Secure(r) {
		t.Error("an https public URL: a plain request is not secure")
	}
	t.Setenv("GITSTACK_PUBLIC_URL", "http://localhost:8080")
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	if rt, err = CheckRuntime(); err != nil {
		t.Fatalf("CheckRuntime: %v", err)
	}
	if rt.Config.TrustedProxies.Secure(r) {
		t.Error("an http public URL: a plain request is secure")
	}
}

// TestLoadRuntimeCloudflareOriginSecret: unset is off, one or two values
// are read, and a value too short or a third value refuses to start,
// naming the variable and never the value.
func TestLoadRuntimeCloudflareOriginSecret(t *testing.T) {
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", "test-origin-secret-key")
	const a = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const b = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

	rt, err := CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime unset: %v", err)
	}
	if rt.Config.TrustedProxies.OriginSecret().Set() {
		t.Error("origin secret set with GITSTACK_CLOUDFLARE_ORIGIN_SECRET unset")
	}

	for value, want := range map[string]int{a: 1, a + ", " + b: 2} {
		t.Setenv("GITSTACK_CLOUDFLARE_ORIGIN_SECRET", value)
		rt, err = CheckRuntime()
		if err != nil {
			t.Fatalf("CheckRuntime with %d values: %v", want, err)
		}
		if got := rt.Config.TrustedProxies.OriginSecret().Values(); got != want {
			t.Errorf("origin secret values = %d; want %d", got, want)
		}
		if rt.Config.TrustedProxies.Set() {
			t.Error("the origin secret set GITSTACK_TRUSTED_PROXIES")
		}
	}

	t.Setenv("GITSTACK_TRUSTED_PROXIES", "private")
	t.Setenv("GITSTACK_CLOUDFLARE_ORIGIN_SECRET", a)
	rt, err = CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime with both: %v", err)
	}
	if !rt.Config.TrustedProxies.Set() || rt.Config.TrustedProxies.OriginSecret().Values() != 1 {
		t.Error("both settings set: want trusted proxies and the origin secret")
	}

	for _, bad := range []string{a[:31], a + "," + b + "," + a} {
		t.Setenv("GITSTACK_CLOUDFLARE_ORIGIN_SECRET", bad)
		_, err := CheckRuntime()
		if err == nil || !strings.HasPrefix(err.Error(), "GITSTACK_CLOUDFLARE_ORIGIN_SECRET: ") || strings.Contains(err.Error(), a[:31]) {
			t.Errorf("CheckRuntime with a bad secret = %v; want an error naming the variable, not the value", err)
		}
	}
}

// TestLoadRuntimeAdminAccounts: both kinds of entry reach the auth
// config, and a malformed one refuses to start, naming the variable.
func TestLoadRuntimeAdminAccounts(t *testing.T) {
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", "test-admin-accounts-key")
	t.Setenv("GITSTACK_ADMIN_ACCOUNTS", "github:42, user:01arz3ndektsv4rrffq69g5fav")

	rt, err := CheckRuntime()
	if err != nil {
		t.Fatalf("CheckRuntime: %v", err)
	}
	if got := rt.Config.Auth.AdminGitHubIDs; !slices.Equal(got, []int64{42}) {
		t.Errorf("AdminGitHubIDs = %v; want [42]", got)
	}
	if got, want := rt.Config.Auth.AdminULIDs, []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}; !slices.Equal(got, want) {
		t.Errorf("AdminULIDs = %v; want %v", got, want)
	}

	t.Setenv("GITSTACK_ADMIN_ACCOUNTS", "github:42,user:joel")
	if _, err := CheckRuntime(); err == nil || !strings.Contains(err.Error(), "GITSTACK_ADMIN_ACCOUNTS") {
		t.Errorf("CheckRuntime with a bad entry = %v; want an error naming GITSTACK_ADMIN_ACCOUNTS", err)
	}
}

func TestLoadRuntimeUsesExplicitEnvFile(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "state")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		"GITSTACK_STORAGE_SCRATCH=" + base,
		"GITSTACK_SECRET_KEY=test-explicit-env-key",
		"GITSTACK_LISTEN=127.0.0.1:10000",
		"GITSTACK_SOCKET=" + filepath.Join(base, "server.sock"),
		"GITSTACK_DEV_AUTH=true",
	}, "\n")
	envFile := filepath.Join(dir, "sandbox.env")
	if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSTACK_ENV_FILE", envFile)

	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.EnvFile != envFile {
		t.Fatalf("EnvFile = %q; want explicit env file", rt.EnvFile)
	}
	if rt.Token != "test-explicit-env-key" {
		t.Fatalf("Token = %q; want test-explicit-env-key", rt.Token)
	}
	if rt.Config.Listen != "127.0.0.1:10000" {
		t.Errorf("Listen = %q", rt.Config.Listen)
	}
	if rt.Config.RepoRoot != filepath.Join(base, "core", "repos") {
		t.Errorf("RepoRoot = %q", rt.Config.RepoRoot)
	}
}

func TestLoadRuntimeRejectsInvalidSigningFormat(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "state")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		"GITSTACK_STORAGE_SCRATCH=" + base,
		"GITSTACK_SECRET_KEY=test-signing-format-key",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNING_FORMAT=minisign",
	}, "\n")
	envFile := filepath.Join(dir, "server.env")
	if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSTACK_ENV_FILE", envFile)

	_, err := LoadRuntime()
	if err == nil {
		t.Fatal("LoadRuntime succeeded; want invalid signing format error")
	}
	if !strings.Contains(err.Error(), "GITSTACK_SIGNING_FORMAT") {
		t.Fatalf("LoadRuntime error = %v; want GITSTACK_SIGNING_FORMAT", err)
	}
}

// TestLoadRuntimeRejectsUnknownSignupMode: a typo in GITSTACK_SIGNUP_MODE
// refuses to boot even with GitHub sign-in unconfigured, so it never
// silently leaves passkey or OIDC signups in a mode nobody chose.
func TestLoadRuntimeRejectsUnknownSignupMode(t *testing.T) {
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", "test-signup-mode-key")
	t.Setenv("GITSTACK_SIGNUP_MODE", "everyone")

	_, err := LoadRuntime()
	if err == nil {
		t.Fatal("LoadRuntime succeeded; want unknown signup mode error")
	}
	if !strings.Contains(err.Error(), "GITSTACK_SIGNUP_MODE") {
		t.Fatalf("LoadRuntime error = %v; want GITSTACK_SIGNUP_MODE", err)
	}
}

// A GITSTACK_SETUP_TOKEN an operator chose too short to stand against
// guessing does not stop a self-host from starting: the setup wizard
// refuses it instead (setup.NewToken), and on a server already set up it is
// never read. The hosted service has no setup wizard at all.
func TestLoadRuntimeStartsWithAShortSetupToken(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		clearRuntimeEnv(t)
		t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
		t.Setenv("GITSTACK_DEV_AUTH", "true")
		t.Setenv("GITSTACK_SECRET_KEY", "test-setup-token-key")
		t.Setenv("GITSTACK_SETUP_TOKEN", "letmein")
		if hosted {
			t.Setenv("GITSTACK_HOSTED", "true")
		}
		if _, err := LoadRuntime(); err != nil {
			t.Errorf("hosted %v, a short token: %v; want the server to start", hosted, err)
		}
	}
}

func TestSecretKeyUsedAsToken(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const wantKey = "my-super-secret-key-for-testing"
	t.Setenv("GITSTACK_STORAGE_SCRATCH", dataDir)
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	t.Setenv("GITSTACK_SECRET_KEY", wantKey)

	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Token != wantKey {
		t.Errorf("Token = %q; want %q", rt.Token, wantKey)
	}
	// No token file should exist — nothing auto-mints key material.
	tokenFile := filepath.Join(dataDir, "token")
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Errorf("token file was created despite GITSTACK_SECRET_KEY being set (stat err: %v)", err)
	}
}

func TestLoadRuntimeRequiresSecretKey(t *testing.T) {
	clearRuntimeEnv(t)
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSTACK_STORAGE_SCRATCH", dataDir)
	t.Setenv("GITSTACK_DEV_AUTH", "true")
	// GITSTACK_SECRET_KEY intentionally not set.

	_, err := LoadRuntime()
	if err == nil {
		t.Fatal("LoadRuntime succeeded; want error when GITSTACK_SECRET_KEY is unset")
	}
	if !strings.Contains(err.Error(), "GITSTACK_SECRET_KEY") {
		t.Fatalf("LoadRuntime error = %v; want mention of GITSTACK_SECRET_KEY", err)
	}
}

func clearRuntimeEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"GITSTACK_ENV_FILE",
		"GITSTACK_PUBLIC_URL",
		"RAILWAY_PUBLIC_DOMAIN",
		"GITSTACK_STORAGE_SCRATCH",
		"PORT",
		"GITSTACK_LISTEN",
		"GITSTACK_SOCKET",
		"GITSTACK_SECRET_KEY",
		"GITSTACK_SIGNUP_MODE",
		"GITSTACK_AUTH_ALLOWLIST",
		"GITSTACK_SIGNUP_HOURLY_CAP",
		"GITSTACK_TRUSTED_PROXIES",
		"GITSTACK_CLOUDFLARE_ORIGIN_SECRET",
		"GITSTACK_SETUP_TOKEN",
		"GITSTACK_HOSTED",
		"GITSTACK_DEV_AUTH",
		"GITSTACK_MAX_PACK_BYTES",
		"GITSTACK_MAX_REPO_BYTES",
		"GITSTACK_MIN_FREE_BYTES",
		"GITSTACK_LANE_MAX_BYTES",
		"GITSTACK_LANE_MAX_PUSH_BYTES",
		"GITSTACK_LANE_MAX_STACKS",
		"GITSTACK_NEW_ACCOUNT_DAILY_PUSHES",
		"GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS",
		"GITSTACK_GH_CLIENT_ID",
		"GITSTACK_GH_CLIENT_SECRET",
		"GITSTACK_GH_CALLBACK_URL",
		"GITSTACK_GH_APP_MODE",
		"GITSTACK_GH_APP_ID",
		"GITSTACK_GH_APP_SLUG",
		"GITSTACK_GH_APP_CLIENT_ID",
		"GITSTACK_GH_APP_CLIENT_SECRET",
		"GITSTACK_GH_APP_PRIVATE_KEY",
		"GITSTACK_GH_APP_PRIVATE_KEY_FILE",
		"GITSTACK_GH_APP_SETUP_URL",
		"GITSTACK_GH_APP_USER_CALLBACK_URL",
		"GITSTACK_GH_APP_API_BASE_URL",
		"GITSTACK_GH_APP_GIT_BASE_URL",
		"GITSTACK_GH_APP_LOCAL_REPO_ROOT",
		"GITSTACK_SERVER_COMMIT_AUTHOR_NAME",
		"GITSTACK_SERVER_COMMIT_AUTHOR_EMAIL",
		"GITSTACK_SERVER_COMMITTER_NAME",
		"GITSTACK_SERVER_COMMITTER_EMAIL",
		"GITSTACK_SIGN_COMMITS",
		"GITSTACK_SIGNING_KEY",
		"GITSTACK_SIGNING_FORMAT",
		"GITSTACK_SIGNING_PROGRAM",
	} {
		old, ok := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}
