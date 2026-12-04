package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// configCheckMarker heads every check-config result. A deploy that runs
// an older build's check-config (which has no such command) gets no
// marker back, and so knows the build cannot check its settings.
const configCheckMarker = "gitstack-server check-config v1"

// configCheck is what `gitstack-server check-config --json` prints.
type configCheck struct {
	Check string `json:"check"`
	// OK is true when the server would start with these settings.
	OK bool `json:"ok"`
	// Error is why it would not, naming the variable; never a secret.
	Error string `json:"error,omitempty"`
	// Storage is nil when the settings did not parse as far as storage.
	Storage *storageCheck `json:"storage,omitempty"`
	// AppDB is nil when the settings did not parse that far.
	AppDB *appDBCheck `json:"app_db,omitempty"`
	// ClientIP is nil when the settings did not parse that far.
	ClientIP *clientIPCheck `json:"client_ip,omitempty"`
	// ClientFloor is nil when the settings did not parse that far.
	ClientFloor *clientFloorCheck `json:"client_floor,omitempty"`
	// Hosted is nil when the settings did not parse that far.
	Hosted *hostedCheck `json:"hosted,omitempty"`
	// Signup is nil when the settings did not parse that far.
	Signup *signupCheck `json:"signup,omitempty"`
	// SignIn is nil when the settings did not parse that far.
	SignIn *signInCheck `json:"sign_in,omitempty"`
	// LogLevel is the lowest level the server would log
	// (GITSTACK_LOG_LEVEL); empty when the settings did not parse.
	LogLevel string `json:"log_level,omitempty"`
	// NotChecked names the settings the check cannot judge away from the
	// server: files on its disk.
	NotChecked []string `json:"not_checked,omitempty"`
	// Maintenance is true when GITSTACK_MAINTENANCE makes serve idle: it
	// would start, serve nothing but its health check, and run no job.
	Maintenance bool `json:"maintenance,omitempty"`
}

// storageCheck is how the server would run the storage core, its only
// storage.
type storageCheck struct {
	// Core is true when the storage core would run: every setting it
	// needs is set and usable.
	Core    bool `json:"core,omitempty"`
	Deletes bool `json:"deletes"`
	// CacheBudget is the core's cache budget
	// (GITSTACK_STORAGE_CACHE_BUDGET): a size, or a share of the scratch
	// disk, which the core reads at start. "" when the core would not run.
	CacheBudget string `json:"cache_budget,omitempty"`
	// Error is a storage setting the server cannot use
	// (config.StorageConfig.ConfigError): it would not start.
	Error string `json:"error,omitempty"`
	// Warning names settings it would ignore (the crash drill without dev
	// auth), and on Railway a cache budget given as a share of the disk.
	Warning string `json:"warning,omitempty"`
}

// appDBCheck is whether the server could reach its app tables and its
// review data.
type appDBCheck struct {
	// Error is a setting the database cannot use
	// (config.AppDBConfig.ConfigError). The server would start, but answer
	// 503 to every request and refuse review data on every repo, so it
	// fails the check.
	Error string `json:"error,omitempty"`
}

// clientIPCheck is which proxies the server would read a request's client
// IP and scheme from (GITSTACK_TRUSTED_PROXIES).
type clientIPCheck struct {
	// TrustedProxies is the setting as the server reads it; empty when it
	// is unset.
	TrustedProxies []string `json:"trusted_proxies,omitempty"`
	// CloudflareOriginSecret is how many values
	// GITSTACK_CLOUDFLARE_ORIGIN_SECRET holds: 0 unset, 2 while rotating.
	// Never a value.
	CloudflareOriginSecret int `json:"cloudflare_origin_secret"`
	// Warning is clientip's Proxies.Warning: set while
	// GITSTACK_TRUSTED_PROXIES is unset.
	Warning string `json:"warning,omitempty"`
}

// clientFloorCheck is the oldest gs the server would serve.
type clientFloorCheck struct {
	// MinClient is the higher of the build's floor and
	// GITSTACK_MIN_CLIENT_VERSION.
	MinClient string `json:"min_client"`
	// Warning says why GITSTACK_MIN_CLIENT_VERSION is ignored: it is below
	// the build's floor, or not a version.
	Warning string `json:"warning,omitempty"`
}

// hostedCheck is what GITSTACK_HOSTED would turn on (config/hosted.go).
type hostedCheck struct {
	// Hosted is GITSTACK_HOSTED: the public site and analytics.
	Hosted bool `json:"hosted"`
	// SeedDemo and PlanEnforce are the effective values, which default to
	// Hosted.
	SeedDemo    bool `json:"seed_demo"`
	PlanEnforce bool `json:"plan_enforce"`
	// Warnings are config.Config.HostedWarnings: settings that contradict
	// Hosted. They do not fail the check.
	Warnings []string `json:"warnings,omitempty"`
}

// signupCheck is how the server would admit new accounts beyond GitHub's
// OAuth app.
type signupCheck struct {
	Mode string `json:"mode"`
	// Hosted is GITSTACK_HOSTED, PasskeySignup GITSTACK_PASSKEY_SIGNUP.
	Hosted        bool `json:"hosted"`
	PasskeySignup bool `json:"passkey_signup"`
	// Warning is config.AuthConfig.PasskeySignupWarning: passkey signup
	// open to anyone. It does not fail the check.
	Warning string `json:"warning,omitempty"`
}

// signInCheck is which sign-in methods the server would offer. None fails
// the check, with an error naming the fixes (no_sign_in_method); GitHub is
// not required.
type signInCheck struct {
	// Methods are the methods the sign-in page would list: passkey,
	// github, oidc, dev.
	Methods []string `json:"methods"`
	// PasskeysOff is why passkeys would not be offered, "" when they
	// would.
	PasskeysOff string `json:"passkeys_off,omitempty"`
	// Warning is signInWarning: no account could be created. It does not
	// fail the check.
	Warning string `json:"warning,omitempty"`
}

// storageRefusal heads the check's error when the storage core could not
// run.
const storageRefusal = "the storage core cannot use a storage setting: "

// appDBRefusal heads the check's error when the app tables have no
// database.
const appDBRefusal = "the server would start, but answer 503 to every request: "

func checkConfigCommand() *cli.Command {
	return &cli.Command{
		Name:  "check-config",
		Usage: "check the server's settings without starting it: exit 0 when it would start, 1 when not",
		Description: `Reads the environment (and $GITSTACK_ENV_FILE or ./.env) exactly as serve
does and runs the startup checks that need no database, network or file:
the same parse, and the sign-in, dev-auth, GitHub OAuth and GitHub App
rules. It lists the sign-in methods the server would offer;
none fails it (GitHub is not required: passkeys on a domain, an OIDC
provider or dev auth is enough). When the environment gives no method, it
reads the app database for a GitHub App connected in Admin > Server, as
serve does; that is the only time it opens the database. It makes no
folder and writes nothing. Errors name the
variable, never a secret's value. A storage setting the core cannot use
(GITSTACK_DATABASE_URL or GITSTACK_OBJSTORE missing, say) fails it: the
storage core is the only storage, so the server would not start.
GITSTACK_DATABASE_URL missing or not a Postgres URL fails it: the server
would start, but with no app tables it answers 503 to every request, and
it would refuse review data on every repo. A
GITSTACK_TRUSTED_PROXIES entry the server cannot read fails the check; the
setting unset is reported as a warning, since the server then ignores
forwarding headers and every client behind a proxy shares the proxy's
address. A GITSTACK_CLOUDFLARE_ORIGIN_SECRET value under 32 characters, or
a third value, fails the check; it reports how many values are set. It
reports what GITSTACK_HOSTED turns on (the public site, analytics, and the
demo seed and plan enforcement defaults), with a warning for each setting a
self-host would ignore or that turns on hosted behaviour. The deploy (cmd/proddeploy) runs it with production's variables before
every deploy, with a placeholder for each variable Railway seals and does
not return, named in GITSTACK_CHECK_SEALED. When GITSTACK_SECRET_KEY is one,
settings stored in Admin > Server cannot be opened: they are reported as
not checked rather than failing it.`,
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "json", Usage: "print the result as JSON"},
			&cli.BoolFlag{Name: "railway", Usage: "check as a server on Railway (where dev auth is refused)"},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			if code := runCheckConfig(os.Stdout, c.Bool("json"), c.Bool("railway")); code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
}

// runCheckConfig checks the process's settings, prints the result to w
// and returns the exit code: 0 when the server would start, 1 when not.
func runCheckConfig(w io.Writer, asJSON, onRailway bool) int {
	res := redactCheck(checkConfig(onRailway), os.Environ())
	if asJSON {
		_ = json.NewEncoder(w).Encode(res)
	} else {
		printCheck(w, res)
	}
	if !res.OK {
		return 1
	}
	return 0
}

// checkConfig runs the startup's config checks.
func checkConfig(onRailway bool) configCheck {
	res := configCheck{Check: configCheckMarker}
	rt, err := config.CheckRuntime()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	cfg := rt.Config
	res.LogLevel = cfg.LogLevel
	st := cfg.Storage
	res.Storage = &storageCheck{Core: st.ConfigError == "", Deletes: st.Deletes, Error: st.ConfigError, Warning: st.Warning}
	if res.Storage.Core {
		res.Storage.CacheBudget = st.CacheBudget()
		if w := st.RailwayCacheBudgetWarning(); w != "" && (onRailway || runningOnRailway()) {
			res.Storage.Warning = strings.TrimPrefix(res.Storage.Warning+"; "+w, "; ")
		}
	}
	res.AppDB = &appDBCheck{Error: cfg.AppDB.ConfigError}
	res.ClientIP = &clientIPCheck{
		TrustedProxies:         cfg.TrustedProxies.Entries(),
		CloudflareOriginSecret: cfg.TrustedProxies.OriginSecret().Values(),
		Warning:                cfg.TrustedProxies.Warning(),
	}
	res.ClientFloor = &clientFloorCheck{MinClient: cfg.MinClientVersion, Warning: cfg.MinClientWarning}
	res.Hosted = &hostedCheck{Hosted: cfg.Hosted, SeedDemo: cfg.SeedDemo, PlanEnforce: cfg.Plans.Enforce, Warnings: cfg.HostedWarnings}
	signup, signupNotChecked := signupSettings(cfg, rt.Token)
	res.Signup = &signupCheck{
		Mode: cfg.Auth.SignupMode, Hosted: cfg.Auth.Hosted, PasskeySignup: cfg.Auth.PasskeySignup,
		Warning: cfg.Auth.PasskeySignupWarning(cfg.Auth.SignupMode, false),
	}
	if signup != nil {
		res.Signup.Mode, _ = signup.SignupMode()
		res.Signup.Warning = signup.PasskeySignupWarning(cfg.Auth)
	}
	si := serverSignInMethods(context.Background(), cfg, rt.Token)
	var signInNotChecked []string
	if sealedKeyCannotOpen(si.StoredOff) {
		// The settings Admin > Server stored are sealed under the real
		// key, which the deploy does not have: they hold a GitHub App,
		// assumed usable, as the key is assumed set.
		si = signInMethodsFor(cfg, true)
		signInNotChecked = []string{"the GitHub App connected in Admin > Server (" + sealedKeyNote + ")"}
	}
	res.SignIn = &signInCheck{Methods: si.Names, Warning: signInWarning(cfg, si)}
	if res.SignIn.Methods == nil {
		res.SignIn.Methods = []string{}
	}
	if si.PasskeysOff != nil {
		res.SignIn.PasskeysOff = strings.TrimPrefix(si.PasskeysOff.Error(), "passkeys: ")
	}
	maintenance, err := maintenanceMode()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Maintenance = maintenance
	notChecked, err := startupChecks(cfg, si, onRailway || runningOnRailway())
	res.NotChecked = append(append(notChecked, signupNotChecked...), signInNotChecked...)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if cfg.AppDB.ConfigError != "" {
		res.Error = appDBRefusal + cfg.AppDB.ConfigError
		return res
	}
	if st.ConfigError != "" {
		// After the database checks, whose refusals say more about a
		// missing GITSTACK_DATABASE_URL. The storage node refuses to start a server whose core cannot
		// run: there is no other storage.
		res.Error = storageRefusal + st.ConfigError
		return res
	}
	res.OK = true
	return res
}

// signupSettings is the settings that decide the signup mode the server
// would enforce: env's, and the mode Admin > Server stored when env does
// not set GITSTACK_SIGNUP_MODE and the mode matters to a warning (passkey
// signup on, no hosted rule). notChecked names the stored mode when the
// app database could not be read for it.
func signupSettings(cfg *config.Config, secretKey string) (st *settings.Store, notChecked []string) {
	st, err := settings.New(nil, secretKey, settings.Options{})
	if err != nil {
		// CheckRuntime refuses an empty GITSTACK_SECRET_KEY first.
		return nil, nil
	}
	if _, src := st.SignupMode(); src == settings.Env || !cfg.Auth.PasskeySignup || cfg.Auth.Hosted {
		return st, nil
	}
	stored, err := readStoredSettings(context.Background(), cfg, secretKey)
	if sealedKeyCannotOpen(err) {
		return st, []string{"the sign-up mode set in Admin > Server (" + sealedKeyNote + ")"}
	}
	if err != nil {
		return st, []string{"the sign-up mode set in Admin > Server (the app database could not be read: " + err.Error() + ")"}
	}
	return stored, nil
}

// checkSealedVar lists, comma-separated, the variables the deploy
// (cmd/proddeploy) set to a placeholder because Railway seals them and
// never returns their values. Only check-config reads it.
const checkSealedVar = "GITSTACK_CHECK_SEALED"

// sealedKeyNote is why the check could not open the stored settings.
const sealedKeyNote = "sealed under GITSTACK_SECRET_KEY, which is sealed on Railway, so the check has only a placeholder"

// sealedKeyCannotOpen reports whether err is the stored settings not
// opening because GITSTACK_SECRET_KEY is the deploy's placeholder
// (checkSealedVar), not the key they were sealed with. That is no fault
// of the settings: the check cannot judge them. A key that is set and
// wrong still fails the check where serve would refuse to start.
func sealedKeyCannotOpen(err error) bool {
	var open *settings.OpenError
	if !errors.As(err, &open) {
		return false
	}
	for _, name := range strings.Split(os.Getenv(checkSealedVar), ",") {
		if strings.TrimSpace(name) == "GITSTACK_SECRET_KEY" {
			return true
		}
	}
	return false
}

// startupChecks are the checks serve and its nodes make of the config
// before they listen, short of opening the database, the network or a
// file, given the server's sign-in methods si. It returns the settings it
// could not judge here.
func startupChecks(cfg *config.Config, si signInMethods, onRailway bool) ([]string, error) {
	var notChecked []string
	if err := requireAuthConfigured(cfg, si); err != nil {
		return nil, err
	}
	if err := devAuthBoundary(cfg, onRailway); err != nil {
		return nil, err
	}
	if err := checkListen(cfg.Listen); err != nil {
		return nil, err
	}
	if cfg.Socket != "" {
		// A unix socket path longer than sun_path fails the listen.
		if len(cfg.Socket) > maxSocketPath {
			return nil, fmt.Errorf("GITSTACK_SOCKET is longer than %d bytes, too long for a unix socket", maxSocketPath)
		}
		notChecked = append(notChecked, "the folder of GITSTACK_SOCKET (on the server)")
	}
	if cfg.TLS.Enabled() {
		notChecked = append(notChecked, "GITSTACK_TLS_CERT_FILE and GITSTACK_TLS_KEY_FILE (files on the server)")
	}
	// The httpapi node's GitHub OAuth checks.
	if cfg.GitHubOAuth.Local() && !cfg.Auth.DevAuth {
		return notChecked, fmt.Errorf("GITSTACK_GH_OAUTH_MODE=local requires GITSTACK_DEV_AUTH=true")
	}
	if cfg.GitHubOAuth.ClientID != "" {
		oauth := githuboauth.Config{
			ClientID:     cfg.GitHubOAuth.ClientID,
			ClientSecret: cfg.GitHubOAuth.ClientSecret,
			CallbackURL:  cfg.GitHubOAuth.CallbackURL,
		}
		if err := oauth.Validate(); err != nil {
			return notChecked, fmt.Errorf("GitHub OAuth (GITSTACK_GH_CLIENT_ID, GITSTACK_GH_CLIENT_SECRET, GITSTACK_GH_CALLBACK_URL): %w", err)
		}
	}
	// The httpapi node's OIDC check; the discovery document is fetched at
	// boot, and a provider that cannot be reached then leaves OIDC sign-in
	// unavailable rather than the server down.
	if cfg.OIDC.Enabled() {
		if _, err := oidc.CheckConfig(oidcConfig(cfg)); err != nil {
			return notChecked, fmt.Errorf("OIDC (GITSTACK_OIDC_ISSUER, GITSTACK_OIDC_CLIENT_ID, GITSTACK_PUBLIC_URL): %w", err)
		}
		notChecked = append(notChecked, "the OIDC provider's discovery document (fetched at boot)")
	}
	// The githubapp node's checks.
	app := cfg.GitHubApp
	if app.Mode == "local" && !cfg.Auth.DevAuth {
		return notChecked, fmt.Errorf("GITSTACK_GH_APP_MODE=local requires GITSTACK_DEV_AUTH=true")
	}
	if app.Mode == "github" && app.PrivateKey == "" && app.PrivateKeyFile != "" {
		// NewProvider would read the file; make its other checks here.
		if app.AppID == 0 {
			return notChecked, fmt.Errorf("GITSTACK_GH_APP_ID is required when GITSTACK_GH_APP_MODE=github")
		}
		if app.Slug == "" {
			return notChecked, fmt.Errorf("GITSTACK_GH_APP_SLUG is required when GITSTACK_GH_APP_MODE=github")
		}
		notChecked = append(notChecked, "GITSTACK_GH_APP_PRIVATE_KEY_FILE (a file on the server)")
	} else if _, err := githubapp.NewProvider(app); err != nil {
		return notChecked, err
	}
	return notChecked, nil
}

// maxSocketPath is the longest unix socket path both Linux (108 bytes
// of sun_path) and macOS (104) accept, with the closing NUL.
const maxSocketPath = 103

// checkListen checks the listen address serve passes to net.Listen
// (GITSTACK_LISTEN, or 0.0.0.0:$PORT).
func checkListen(listen string) error {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return errors.New("GITSTACK_LISTEN (or PORT) is not a host:port address")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return errors.New("GITSTACK_LISTEN (or PORT) has no port number from 0 to 65535")
	}
	return nil
}

// redactCheck replaces the value of every secret variable in environ
// (redact.SecretVar: names with KEY, SECRET, TOKEN, PASSWORD and the
// like, URLs with credentials) in the result's messages with the
// variable's name, so a message that quotes a setting never prints a
// secret. Plain settings (shadow, production, a port) stay readable.
func redactCheck(res configCheck, environ []string) configCheck {
	vars := redact.Environ(environ)
	res.Error = redact.Values(res.Error, vars)
	if res.Storage != nil {
		st := *res.Storage
		st.Error, st.Warning = redact.Values(st.Error, vars), redact.Values(st.Warning, vars)
		res.Storage = &st
	}
	if res.AppDB != nil {
		db := *res.AppDB
		db.Error = redact.Values(db.Error, vars)
		res.AppDB = &db
	}
	if res.ClientIP != nil {
		ci := *res.ClientIP
		ci.Warning = redact.Values(ci.Warning, vars)
		res.ClientIP = &ci
	}
	if res.ClientFloor != nil {
		cf := *res.ClientFloor
		cf.Warning = redact.Values(cf.Warning, vars)
		res.ClientFloor = &cf
	}
	if res.SignIn != nil {
		si := *res.SignIn
		si.PasskeysOff = redact.Values(si.PasskeysOff, vars)
		res.SignIn = &si
	}
	for i, n := range res.NotChecked {
		res.NotChecked[i] = redact.Values(n, vars)
	}
	return res
}

func printCheck(w io.Writer, res configCheck) {
	switch {
	case res.OK:
		fmt.Fprintln(w, "ok: the server would start with these settings")
	case strings.HasPrefix(res.Error, appDBRefusal):
		fmt.Fprintf(w, "error: %s\n", res.Error)
	default:
		fmt.Fprintf(w, "error: the server would not start: %s\n", res.Error)
	}
	if res.LogLevel != "" {
		fmt.Fprintf(w, "log level: %s\n", res.LogLevel)
	}
	switch st := res.Storage; {
	case st == nil:
	case st.Error != "":
		fmt.Fprintf(w, "storage: core NOT USABLE: %s\n", st.Error)
	default:
		fmt.Fprintf(w, "storage: core (Postgres and the bucket are the truth), deletes %s, cache budget %s\n", onOff(st.Deletes), st.CacheBudget)
	}
	if res.Storage != nil && res.Storage.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", res.Storage.Warning)
	}
	if db := res.AppDB; db != nil && db.Error != "" {
		fmt.Fprintf(w, "app tables: 503 ON EVERY REQUEST, review data refused on every repo: %s\n", db.Error)
	}
	switch ci := res.ClientIP; {
	case ci == nil:
	case len(ci.TrustedProxies) == 0:
		fmt.Fprintln(w, "client ip: GITSTACK_TRUSTED_PROXIES unset, forwarding headers ignored")
	default:
		fmt.Fprintf(w, "client ip: trusted proxies %s\n", strings.Join(ci.TrustedProxies, ", "))
	}
	switch ci := res.ClientIP; {
	case ci == nil:
	case ci.CloudflareOriginSecret == 0:
		fmt.Fprintln(w, "client ip: GITSTACK_CLOUDFLARE_ORIGIN_SECRET unset")
	default:
		values := "1 value"
		if ci.CloudflareOriginSecret > 1 {
			values = fmt.Sprintf("%d values", ci.CloudflareOriginSecret)
		}
		fmt.Fprintf(w, "client ip: Cloudflare origin secret set (%s), Cf-Connecting-Ip read only with it\n", values)
	}
	if res.ClientIP != nil && res.ClientIP.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", res.ClientIP.Warning)
	}
	if cf := res.ClientFloor; cf != nil {
		fmt.Fprintf(w, "gs floor: refuses gs older than %s\n", cf.MinClient)
		if cf.Warning != "" {
			fmt.Fprintf(w, "warning: %s\n", cf.Warning)
		}
	}
	if h := res.Hosted; h != nil {
		if h.Hosted {
			fmt.Fprintf(w, "hosted: on (public site and analytics served), demo seed %s, plan enforcement %s\n", onOff(h.SeedDemo), onOff(h.PlanEnforce))
		} else {
			fmt.Fprintf(w, "hosted: off (self-host: no public site or analytics), demo seed %s, plan enforcement %s\n", onOff(h.SeedDemo), onOff(h.PlanEnforce))
		}
		for _, warn := range h.Warnings {
			fmt.Fprintf(w, "warning: %s\n", warn)
		}
	}
	if su := res.Signup; su != nil {
		fmt.Fprintf(w, "signup: mode %s, passkey signup %s, hosted rule %s\n", su.Mode, onOff(su.PasskeySignup), onOff(su.Hosted))
		if su.Warning != "" {
			fmt.Fprintf(w, "warning: %s\n", su.Warning)
		}
	}
	if si := res.SignIn; si != nil {
		switch {
		case len(si.Methods) == 0:
			fmt.Fprintln(w, "sign-in: NO USABLE METHOD")
		default:
			fmt.Fprintf(w, "sign-in: %s\n", strings.Join(si.Methods, ", "))
		}
		if si.PasskeysOff != "" {
			fmt.Fprintf(w, "sign-in: passkeys off (%s)\n", si.PasskeysOff)
		}
		if si.Warning != "" {
			fmt.Fprintf(w, "warning: %s\n", si.Warning)
		}
	}
	if res.Maintenance {
		fmt.Fprintln(w, "maintenance: on (GITSTACK_MAINTENANCE): serve would idle, answering only its health check")
	}
	for _, n := range res.NotChecked {
		fmt.Fprintf(w, "not checked: %s\n", n)
	}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// oidcConfig is the OIDC provider's settings as the httpapi node reads
// them: the redirect URI is on the operator's public URL.
func oidcConfig(cfg *config.Config) oidc.Config {
	return oidc.Config{
		Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
		Name: cfg.OIDC.Name, Scopes: cfg.OIDC.Scopes, PublicURL: cfg.CanonicalPublicURL,
	}
}
