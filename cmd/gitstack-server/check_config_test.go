package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// checkEnv clears every GITSTACK_ and RAILWAY_ variable and PORT, moves to an
// empty folder (no .env), and sets env: the settings check-config sees.
func checkEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "GITSTACK_") || strings.HasPrefix(k, "RAILWAY_") || k == "PORT" {
			t.Setenv(k, "")
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Chdir(t.TempDir())
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// prodLike is a minimal production-shaped environment that starts. Like
// production it sets no GITSTACK_STORAGE_SCRATCH, so the server's folders
// are under the system's temp dir, which TMPDIR moves into the test's.
func prodLike(t *testing.T) map[string]string {
	return map[string]string{
		"TMPDIR":                    t.TempDir(),
		"GITSTACK_SECRET_KEY":       "s3cr3t-key-value",
		"GITSTACK_GH_CLIENT_ID":     "Iv1.client",
		"GITSTACK_GH_CLIENT_SECRET": "oauth-client-secret",
		"GITSTACK_PUBLIC_URL":       "https://gitstack.example",
		"GITSTACK_DATABASE_URL":     "postgres://u:dbpassword@db/x",
		"GITSTACK_OBJSTORE":         "s3://bucket/prefix/",
		// A size, as production sets it: a share of the disk warns on
		// Railway.
		"GITSTACK_STORAGE_CACHE_BUDGET": "3GiB",
	}
}

func runCheck(t *testing.T, onRailway bool) (int, configCheck, string) {
	t.Helper()
	var js, text bytes.Buffer
	code := runCheckConfig(&js, true, onRailway)
	var res configCheck
	if err := json.Unmarshal(js.Bytes(), &res); err != nil {
		t.Fatalf("check-config --json printed %q: %v", js.String(), err)
	}
	if textCode := runCheckConfig(&text, false, onRailway); textCode != code {
		t.Fatalf("exit %d with --json, %d without", code, textCode)
	}
	return code, res, text.String()
}

// The storage core is the only storage: it is reported with its cache
// budget, and a setting it cannot use fails the check, since the server
// would not start.
func TestCheckConfigStorageCore(t *testing.T) {
	env := prodLike(t)
	delete(env, "GITSTACK_STORAGE_CACHE_BUDGET")
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || !res.OK || res.Check != configCheckMarker || res.Storage == nil || !res.Storage.Core ||
		!strings.Contains(text, "storage: core (Postgres and the bucket are the truth)") {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
	if _, err := os.Stat(filepath.Join(env["TMPDIR"], "gitstack-storage")); !os.IsNotExist(err) {
		t.Fatalf("the check made the scratch folder: %v", err)
	}
	if os.Getenv("GITSTACK_SOCKET") != "" {
		t.Fatal("the check stamped resolved paths into the environment")
	}
	if res.Storage.CacheBudget != "50% of the scratch disk" || !strings.Contains(text, "cache budget 50% of the scratch disk") {
		t.Fatalf("the core's default cache budget: %+v\n%s", res.Storage, text)
	}
	// On Railway a share of the scratch disk warns: the overlay may report
	// the host's size. The check still passes; off Railway it does not warn.
	const railwayWarning = "on Railway the scratch disk's reported size can be the host's"
	if !strings.Contains(text, "warning: ") || !strings.Contains(res.Storage.Warning, railwayWarning) ||
		!strings.Contains(res.Storage.Warning, "set an explicit size") {
		t.Fatalf("no Railway warning for a share of the disk: %+v\n%s", res.Storage, text)
	}
	if code, res, _ := runCheck(t, false); code != 0 || strings.Contains(res.Storage.Warning, railwayWarning) {
		t.Fatalf("off Railway: exit %d, %+v", code, res.Storage)
	}
	env["GITSTACK_STORAGE_CACHE_BUDGET"] = "20GiB"
	checkEnv(t, env)
	if code, res, text = runCheck(t, true); code != 0 || res.Storage == nil || res.Storage.CacheBudget != "20 GiB" || !strings.Contains(text, "cache budget 20 GiB") ||
		strings.Contains(res.Storage.Warning, railwayWarning) {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
	env["GITSTACK_STORAGE_CACHE_BUDGET"] = "0"
	checkEnv(t, env)
	if code, res, text = runCheck(t, true); code != 1 || res.OK || !strings.Contains(res.Error, "GITSTACK_STORAGE_CACHE_BUDGET is not a size") ||
		!strings.Contains(text, "error: the server would not start: the storage core cannot use a storage setting") {
		t.Fatalf("a zero cache budget: exit %d, %+v\n%s", code, res, text)
	}
	delete(env, "GITSTACK_STORAGE_CACHE_BUDGET")

	env["GITSTACK_OBJSTORE"] = ""
	checkEnv(t, env)
	code, res, text = runCheck(t, true)
	if code != 1 || res.OK || res.Storage == nil || res.Storage.Core || !strings.Contains(res.Error, "GITSTACK_OBJSTORE is not set") ||
		!strings.Contains(text, "storage: core NOT USABLE") ||
		!strings.Contains(text, "error: the server would not start: the storage core cannot use a storage setting") {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
	if strings.Contains(text, "dbpassword") {
		t.Fatalf("the check printed the database password:\n%s", text)
	}
}

// A storage setting the core cannot use prints as the core, never the
// shadow, whatever error the check met first: the core is the only
// storage, and its failing stops the server.
func TestCheckConfigStorageCoreBehindAnotherError(t *testing.T) {
	env := prodLike(t)
	delete(env, "GITSTACK_GH_CLIENT_ID")
	env["GITSTACK_PUBLIC_URL"] = "http://10.0.0.5:3000" // no sign-in method, checked before storage
	env["GITSTACK_DATABASE_URL"] = ""
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 1 || res.OK || !strings.Contains(res.Error, "no_sign_in_method") || res.Storage == nil || res.Storage.Error == "" {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
	if strings.Contains(text, "shadow") || !strings.Contains(text, "storage: core NOT USABLE: ") {
		t.Fatalf("the storage line does not name the core:\n%s", text)
	}
}

// Settings the build cannot start with fail the check, naming the
// variable and never printing a value.
func TestCheckConfigRefuses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		edit      func(map[string]string)
		railway   bool
		wantError string
		secret    string
	}{
		{name: "no secret key", edit: func(e map[string]string) { delete(e, "GITSTACK_SECRET_KEY") }, wantError: "GITSTACK_SECRET_KEY is required"},
		{name: "no sign-in method", edit: func(e map[string]string) {
			delete(e, "GITSTACK_GH_CLIENT_ID")
			e["GITSTACK_PUBLIC_URL"] = "http://10.0.0.5:3000"
		}, wantError: "no_sign_in_method"},
		{name: "dev auth on Railway", edit: func(e map[string]string) { e["GITSTACK_DEV_AUTH"] = "true" }, railway: true, wantError: "not allowed on Railway"},
		{name: "dev auth at a public URL", edit: func(e map[string]string) { e["GITSTACK_DEV_AUTH"] = "true" }, wantError: "GITSTACK_DEV_AUTH=true needs GITSTACK_PUBLIC_URL on this machine"},
		{name: "dev auth listening on the network", edit: func(e map[string]string) {
			e["GITSTACK_DEV_AUTH"], e["GITSTACK_PUBLIC_URL"] = "true", "http://127.0.0.1:8080"
		}, wantError: "GITSTACK_DEV_AUTH=true needs GITSTACK_LISTEN on a loopback address"},
		{name: "a value envconfig cannot read", edit: func(e map[string]string) { e["GITSTACK_SIGNUP_HOURLY_CAP"] = "many" },
			wantError: "GITSTACK_SIGNUP_HOURLY_CAP"},
		{name: "a bad byte size", edit: func(e map[string]string) { e["GITSTACK_MAX_PACK_BYTES"] = "lots-of-bytes" }, wantError: "GITSTACK_MAX_PACK_BYTES"},
		{name: "a secret envconfig cannot read", edit: func(e map[string]string) {
			e["GITSTACK_SIGN_COMMITS"] = "sure"
			e["GITSTACK_SIGNING_KEY"] = "sk-signing"
		},
			wantError: "GITSTACK_SIGN_COMMITS"},
		{name: "a listen address with no port", edit: func(e map[string]string) { e["GITSTACK_LISTEN"] = "0.0.0.0" }, wantError: "GITSTACK_LISTEN"},
		{name: "a PORT that is no number", edit: func(e map[string]string) { e["PORT"] = "http" }, wantError: "GITSTACK_LISTEN (or PORT)"},
		{name: "a socket path too long", edit: func(e map[string]string) { e["GITSTACK_SOCKET"] = "/" + strings.Repeat("s", 120) }, wantError: "GITSTACK_SOCKET is longer"},
		{name: "a GitHub App key file without the app's id", edit: func(e map[string]string) {
			e["GITSTACK_GH_APP_MODE"], e["GITSTACK_GH_APP_SLUG"], e["GITSTACK_GH_APP_PRIVATE_KEY_FILE"] = "github", "gs", "/keys/app.pem"
		}, wantError: "GITSTACK_GH_APP_ID is required"},
		{name: "a GitHub App without its key", edit: func(e map[string]string) {
			e["GITSTACK_GH_APP_MODE"] = "github"
			e["GITSTACK_GH_APP_ID"] = "1"
			e["GITSTACK_GH_APP_SLUG"] = "gs"
		},
			wantError: "GITSTACK_GH_APP_PRIVATE_KEY"},
		{name: "a GitHub App key that does not parse", edit: func(e map[string]string) {
			e["GITSTACK_GH_APP_MODE"], e["GITSTACK_GH_APP_ID"], e["GITSTACK_GH_APP_SLUG"] = "github", "1", "gs"
			e["GITSTACK_GH_APP_PRIVATE_KEY"] = "not-a-pem-private-key"
		}, wantError: "", secret: "not-a-pem-private-key"},
		{name: "a bad signup mode", edit: func(e map[string]string) { e["GITSTACK_SIGNUP_MODE"] = "everyone" }, wantError: "GITSTACK_SIGNUP_MODE"},
		{name: "a bad log level", edit: func(e map[string]string) { e["GITSTACK_LOG_LEVEL"] = "verbose" },
			wantError: `GITSTACK_LOG_LEVEL is "verbose", not debug, info, warn or error`},
		{name: "a trusted proxy that is no address", edit: func(e map[string]string) { e["GITSTACK_TRUSTED_PROXIES"] = "private,railway" },
			wantError: `GITSTACK_TRUSTED_PROXIES: "railway" is not a CIDR`},
		{name: "a Cloudflare origin secret too short", edit: func(e map[string]string) {
			e["GITSTACK_CLOUDFLARE_ORIGIN_SECRET"] = "short-origin-secret-value"
		}, wantError: "GITSTACK_CLOUDFLARE_ORIGIN_SECRET: value 1 is shorter than 32 characters", secret: "short-origin-secret-value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := prodLike(t)
			tc.edit(env)
			checkEnv(t, env)
			code, res, text := runCheck(t, tc.railway)
			if code != 1 || res.OK || !strings.Contains(res.Error, tc.wantError) || !strings.Contains(text, "error: the server would not start") {
				t.Fatalf("exit %d, %+v\n%s", code, res, text)
			}
			for _, v := range []string{tc.secret, "s3cr3t-key-value", "oauth-client-secret", "sk-signing"} {
				if v != "" && (strings.Contains(res.Error, v) || strings.Contains(text, v)) {
					t.Fatalf("the result prints the value %q: %+v\n%s", v, res, text)
				}
			}
		})
	}
}

// Only secrets are redacted: a plain setting a message quotes stays
// readable.
func TestCheckConfigRedactsOnlySecrets(t *testing.T) {
	res := redactCheck(configCheck{Error: "GITSTACK_STORAGE=shadow in production, key the-secret-key-value"},
		[]string{"GITSTACK_STORAGE=shadow", "RAILWAY_ENVIRONMENT_NAME=production", "GITSTACK_SECRET_KEY=the-secret-key-value"})
	if res.Error != "GITSTACK_STORAGE=shadow in production, key <GITSTACK_SECRET_KEY>" {
		t.Fatalf("redacted %q", res.Error)
	}
}

// Production's Stripe secrets are sealed on Railway, so the deploy check
// never sees them (proddeploy's sealedVars stands in for them). A config
// with the price IDs and no Stripe secrets must start, billing off: a
// startup rule that needs them would block every deploy.
func TestCheckConfigPassesWithoutTheStripeSecrets(t *testing.T) {
	env := prodLike(t)
	env["GITSTACK_STRIPE_PRICE_PRO_MONTHLY"] = "price_monthly"
	env["GITSTACK_STRIPE_PRICE_PRO_ANNUAL"] = "price_annual"
	checkEnv(t, env)
	if code, res, _ := runCheck(t, true); code != 0 || !res.OK {
		t.Fatalf("no Stripe secrets: exit %d, %+v", code, res)
	}
}

// The app tables and the review data need GITSTACK_DATABASE_URL: with
// one the check passes; with none, or a URL of another kind, it fails
// (the server would start, but answer 503 to every request and refuse
// review data on every repo), naming the variable and never the URL's
// password.
func TestCheckConfigDatabaseURL(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "a URL", env: map[string]string{}},
		{name: "no URL", env: map[string]string{"GITSTACK_DATABASE_URL": ""},
			wantErr: "GITSTACK_DATABASE_URL is not set"},
		{name: "a URL of another kind", env: map[string]string{"GITSTACK_DATABASE_URL": "mysql://u:dbpassword@db/x"},
			wantErr: "GITSTACK_DATABASE_URL is not a postgres:// URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := prodLike(t)
			for k, v := range tc.env {
				if v == "" {
					delete(env, k)
					continue
				}
				env[k] = v
			}
			checkEnv(t, env)
			code, res, text := runCheck(t, true)
			if res.AppDB == nil {
				t.Fatalf("no app_db block\n%s", text)
			}
			if strings.Contains(text, "dbpassword") || strings.Contains(res.Error, "dbpassword") || strings.Contains(res.AppDB.Error, "dbpassword") {
				t.Fatalf("the result prints the database password: %+v\n%s", res, text)
			}
			if tc.wantErr == "" {
				if code != 0 || !res.OK || res.AppDB.Error != "" || strings.Contains(text, "app tables:") {
					t.Fatalf("exit %d, %+v\n%s", code, res, text)
				}
				return
			}
			if code != 1 || res.OK || !strings.Contains(res.AppDB.Error, tc.wantErr) || !strings.HasPrefix(res.Error, appDBRefusal) ||
				!strings.Contains(text, "error: the server would start, but answer 503 to every request") ||
				!strings.Contains(text, "app tables: 503 ON EVERY REQUEST, review data refused on every repo") {
				t.Fatalf("exit %d, %+v\n%s", code, res, text)
			}
		})
	}
}

// GITSTACK_TRUSTED_PROXIES unset passes with a warning that forwarding
// headers are ignored; set, the check names what the server would trust.
func TestCheckConfigTrustedProxies(t *testing.T) {
	env := prodLike(t)
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || !res.OK || res.ClientIP == nil || len(res.ClientIP.TrustedProxies) != 0 ||
		res.ClientIP.Warning != clientip.UnsetWarning || !strings.Contains(text, "warning: "+clientip.UnsetWarning) ||
		!strings.Contains(text, "client ip: GITSTACK_TRUSTED_PROXIES unset, forwarding headers ignored") {
		t.Fatalf("unset: exit %d, %+v\n%s", code, res, text)
	}
	env["GITSTACK_TRUSTED_PROXIES"] = "100.64.0.0/10,cloudflare"
	checkEnv(t, env)
	code, res, text = runCheck(t, true)
	if code != 0 || !res.OK || res.ClientIP == nil || res.ClientIP.Warning != "" ||
		!strings.Contains(text, "client ip: trusted proxies 100.64.0.0/10, cloudflare") || strings.Contains(text, "warning:") {
		t.Fatalf("set: exit %d, %+v\n%s", code, res, text)
	}
}

// The check names the level the server would log at: info unless
// GITSTACK_LOG_LEVEL says otherwise, in any case.
func TestCheckConfigLogLevel(t *testing.T) {
	for env, want := range map[string]string{"": "info", "DEBUG": "debug", " warn ": "warn", "warning": "warn", "error": "error"} {
		e := prodLike(t)
		if env != "" {
			e["GITSTACK_LOG_LEVEL"] = env
		}
		checkEnv(t, e)
		code, res, text := runCheck(t, true)
		if code != 0 || !res.OK || res.LogLevel != want || !strings.Contains(text, "log level: "+want+"\n") {
			t.Fatalf("%q: exit %d, log level %q; want %q\n%s", env, code, res.LogLevel, want, text)
		}
	}
}

// The check names the server's floor on gs: the build's, unless
// GITSTACK_MIN_CLIENT_VERSION raises it. A lower value passes with a
// warning that it is ignored.
func TestCheckConfigClientFloor(t *testing.T) {
	for _, tc := range []struct {
		env, want, warn string
	}{
		{"", buildinfo.MinClient, ""},
		{"99.0.0", "99.0.0", ""},
		{"0.0.1", buildinfo.MinClient, "is below this build's floor"},
	} {
		env := prodLike(t)
		if tc.env != "" {
			env["GITSTACK_MIN_CLIENT_VERSION"] = tc.env
		}
		checkEnv(t, env)
		code, res, text := runCheck(t, true)
		if code != 0 || !res.OK || res.ClientFloor == nil || res.ClientFloor.MinClient != tc.want ||
			!strings.Contains(text, "gs floor: refuses gs older than "+tc.want) {
			t.Fatalf("%q: exit %d, %+v\n%s", tc.env, code, res.ClientFloor, text)
		}
		if tc.warn == "" && res.ClientFloor.Warning != "" ||
			tc.warn != "" && (!strings.Contains(res.ClientFloor.Warning, tc.warn) || !strings.Contains(text, "warning: "+res.ClientFloor.Warning)) {
			t.Fatalf("%q: warning %q; want one containing %q\n%s", tc.env, res.ClientFloor.Warning, tc.warn, text)
		}
	}
}

// GITSTACK_CLOUDFLARE_ORIGIN_SECRET: unset says so; set, the check counts
// its values and never prints one, and the trusted proxies warning drops
// Cf-Connecting-Ip.
func TestCheckConfigCloudflareOriginSecret(t *testing.T) {
	const a = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const b = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	env := prodLike(t)
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || res.ClientIP == nil || res.ClientIP.CloudflareOriginSecret != 0 ||
		!strings.Contains(text, "client ip: GITSTACK_CLOUDFLARE_ORIGIN_SECRET unset") {
		t.Fatalf("unset: exit %d, %+v\n%s", code, res, text)
	}
	for value, want := range map[string]string{
		a:           "client ip: Cloudflare origin secret set (1 value), Cf-Connecting-Ip read only with it",
		a + "," + b: "client ip: Cloudflare origin secret set (2 values), Cf-Connecting-Ip read only with it",
	} {
		env["GITSTACK_CLOUDFLARE_ORIGIN_SECRET"] = value
		checkEnv(t, env)
		var js bytes.Buffer
		code, res, text = runCheck(t, true)
		runCheckConfig(&js, true, true)
		if code != 0 || !res.OK || res.ClientIP == nil || res.ClientIP.Warning != clientip.UnsetWithSecretWarning ||
			!strings.Contains(text, want) || !strings.Contains(text, "warning: "+clientip.UnsetWithSecretWarning) {
			t.Fatalf("set: exit %d, %+v\n%s", code, res, text)
		}
		if strings.Contains(text+js.String(), a[:16]) || strings.Contains(text+js.String(), b[:16]) {
			t.Fatalf("check-config printed the secret:\n%s\n%s", text, js.String())
		}
	}
}

// GITSTACK_MAINTENANCE=1 passes and says the server would idle; a value
// serve would refuse to start with fails the check.
func TestCheckConfigMaintenance(t *testing.T) {
	env := prodLike(t)
	env["GITSTACK_MAINTENANCE"] = "1"
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || !res.OK || !res.Maintenance || !strings.Contains(text, "maintenance: on") {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
	env["GITSTACK_MAINTENANCE"] = "yes"
	checkEnv(t, env)
	code, res, text = runCheck(t, true)
	if code != 1 || res.OK || !strings.Contains(res.Error, "GITSTACK_MAINTENANCE") {
		t.Fatalf("a bad value: exit %d, %+v\n%s", code, res, text)
	}
}

// Passkey signup open to anyone (on, open mode, no hosted rule) is a
// warning, never a refusal; the hosted rule or another mode quiets it.
func TestCheckConfigPasskeySignup(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		warn bool
	}{
		{"off", map[string]string{"GITSTACK_SIGNUP_MODE": "open", "GITSTACK_PASSKEY_SIGNUP": "false"}, false},
		{"on by default on a self-host", map[string]string{"GITSTACK_SIGNUP_MODE": "open"}, true},
		{"open, not hosted", map[string]string{"GITSTACK_SIGNUP_MODE": "open", "GITSTACK_PASSKEY_SIGNUP": "true"}, true},
		{"open, hosted", map[string]string{"GITSTACK_SIGNUP_MODE": "open", "GITSTACK_PASSKEY_SIGNUP": "true", "GITSTACK_HOSTED": "true"}, false},
		{"closed", map[string]string{"GITSTACK_SIGNUP_MODE": "closed", "GITSTACK_PASSKEY_SIGNUP": "true"}, false},
	} {
		env := prodLike(t)
		for k, v := range tc.env {
			env[k] = v
		}
		checkEnv(t, env)
		code, res, text := runCheck(t, true)
		if code != 0 || !res.OK || res.Signup == nil {
			t.Fatalf("%s: exit %d, %+v\n%s", tc.name, code, res, text)
		}
		got := res.Signup.Warning != "" && strings.Contains(text, "warning: "+res.Signup.Warning)
		if got != tc.warn {
			t.Errorf("%s: warning %q; want one %v\n%s", tc.name, res.Signup.Warning, tc.warn, text)
		}
		if !strings.Contains(text, "signup: mode "+env["GITSTACK_SIGNUP_MODE"]) {
			t.Errorf("%s: no signup line\n%s", tc.name, text)
		}
	}
}

// check-config lists the sign-in methods. GitHub is not required: any one
// method passes, and none fails with the fixes named.
func TestCheckConfigSignIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    func(map[string]string)
		methods string
		off     string
		warn    bool
	}{
		{name: "production", edit: func(map[string]string) {}, methods: "passkey, github"},
		{name: "no GitHub, passkeys, signup off", edit: func(e map[string]string) {
			delete(e, "GITSTACK_GH_CLIENT_ID")
			e["GITSTACK_PASSKEY_SIGNUP"] = "false"
		}, methods: "passkey", warn: true},
		// A self-host's passkey signup is on unless set off.
		{name: "no GitHub, passkeys", edit: func(e map[string]string) { delete(e, "GITSTACK_GH_CLIENT_ID") }, methods: "passkey"},
		{name: "no GitHub, passkey signup", edit: func(e map[string]string) {
			delete(e, "GITSTACK_GH_CLIENT_ID")
			e["GITSTACK_PASSKEY_SIGNUP"], e["GITSTACK_SIGNUP_MODE"] = "true", "closed"
		}, methods: "passkey"},
		{name: "no GitHub, OIDC on an IP address", edit: func(e map[string]string) {
			delete(e, "GITSTACK_GH_CLIENT_ID")
			e["GITSTACK_PUBLIC_URL"] = "https://10.0.0.5"
			e["GITSTACK_OIDC_ISSUER"], e["GITSTACK_OIDC_CLIENT_ID"] = "https://sso.example", "gitstack"
		}, methods: "oidc", off: "public URL host is an IP address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := prodLike(t)
			tc.edit(env)
			checkEnv(t, env)
			code, res, text := runCheck(t, true)
			if code != 0 || !res.OK || res.SignIn == nil {
				t.Fatalf("exit %d, %+v\n%s", code, res, text)
			}
			if got := strings.Join(res.SignIn.Methods, ", "); got != tc.methods || !strings.Contains(text, "sign-in: "+tc.methods+"\n") {
				t.Errorf("methods %q; want %q\n%s", got, tc.methods, text)
			}
			if res.SignIn.PasskeysOff != tc.off || (tc.off != "" && !strings.Contains(text, "passkeys off ("+tc.off+")")) {
				t.Errorf("passkeys off %q; want %q\n%s", res.SignIn.PasskeysOff, tc.off, text)
			}
			if got := res.SignIn.Warning != "" && strings.Contains(text, "warning: "+res.SignIn.Warning); got != tc.warn {
				t.Errorf("warning %q; want one %v\n%s", res.SignIn.Warning, tc.warn, text)
			}
		})
	}
	// None: the check fails, names the fixes, and reports the method list
	// as empty.
	env := prodLike(t)
	delete(env, "GITSTACK_GH_CLIENT_ID")
	env["GITSTACK_PUBLIC_URL"] = "http://10.0.0.5:3000"
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 1 || res.OK || !strings.Contains(res.Error, "no_sign_in_method") || res.SignIn == nil || len(res.SignIn.Methods) != 0 ||
		!strings.Contains(text, "sign-in: NO USABLE METHOD") || !strings.Contains(text, "GITSTACK_OIDC_ISSUER") {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
}

// GitHub sign-in against the sandbox's stand-in (GITSTACK_GH_OAUTH_MODE=
// local) signs anyone in as any GitHub account, so it runs only beside dev
// login, which itself never runs on Railway.
func TestCheckConfigLocalGitHubOAuth(t *testing.T) {
	for _, tc := range []struct {
		name      string
		edit      func(map[string]string)
		railway   bool
		wantError string
	}{
		{name: "without dev login", edit: func(e map[string]string) {}, wantError: "GITSTACK_GH_OAUTH_MODE=local requires GITSTACK_DEV_AUTH=true"},
		{name: "dev login turned off", edit: func(e map[string]string) { e["GITSTACK_DEV_AUTH"] = "false" },
			wantError: "GITSTACK_GH_OAUTH_MODE=local requires GITSTACK_DEV_AUTH=true"},
		{name: "on Railway", edit: func(e map[string]string) { e["GITSTACK_DEV_AUTH"] = "true" }, railway: true, wantError: "not allowed on Railway"},
		{name: "a mode it does not know", edit: func(e map[string]string) {
			e["GITSTACK_DEV_AUTH"], e["GITSTACK_GH_OAUTH_MODE"] = "true", "fake"
		}, wantError: `GITSTACK_GH_OAUTH_MODE must be empty or "local"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := prodLike(t)
			env["GITSTACK_GH_OAUTH_MODE"] = "local"
			tc.edit(env)
			checkEnv(t, env)
			code, res, text := runCheck(t, tc.railway)
			if code != 1 || res.OK || !strings.Contains(res.Error, tc.wantError) {
				t.Fatalf("exit %d, %+v\n%s", code, res, text)
			}
		})
	}

	// With dev login, off Railway: GitHub sign-in is on with no OAuth app
	// of its own.
	env := prodLike(t)
	delete(env, "GITSTACK_GH_CLIENT_ID")
	delete(env, "GITSTACK_GH_CLIENT_SECRET")
	env["GITSTACK_GH_OAUTH_MODE"], env["GITSTACK_DEV_AUTH"] = "local", "true"
	env["GITSTACK_PUBLIC_URL"], env["GITSTACK_LISTEN"] = "http://localhost:8080", "127.0.0.1:8080"
	checkEnv(t, env)
	code, res, text := runCheck(t, false)
	if code != 0 || !res.OK || res.SignIn == nil || strings.Join(res.SignIn.Methods, ", ") != "passkey, github, dev" {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
}
