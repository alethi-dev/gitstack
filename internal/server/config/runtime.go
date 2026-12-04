package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
)

const (
	defaultEnvFile = ".env"

	// defaultEmailFrom mirrors the GITSTACK_EMAIL_FROM envconfig default tag;
	// runtimeFromEnv falls back to it when the variable is set but empty.
	defaultEmailFrom = "GitStack <notifications@gitstack.sh>"

	// DefaultUsagePingURL is the collector Alethi runs for the usage ping
	// (usageping.DefaultURL); GITSTACK_USAGE_PING_URL replaces it.
	DefaultUsagePingURL = "https://usage.alethi.dev/v1/ping/gitstack"

	// defaultMinFreeBytes is the default low-disk read-only threshold (#198):
	// refuse writes while the data volume has less than 512 MiB free.
	defaultMinFreeBytes = 512 << 20
	// The lane caps' defaults (LimitsConfig).
	defaultLaneMaxBytes     = 50 << 20
	defaultLaneMaxPushBytes = 10 << 20
	defaultLaneMaxStacks    = 10
	// The new-account daily caps' defaults (LimitsConfig).
	defaultNewAccountDaily = 20
)

// Runtime is the resolved server startup configuration. Config is the
// existing GitStack config model; Token is the signing/encryption key
// sourced exclusively from GITSTACK_SECRET_KEY — the server refuses to
// start if that variable is absent.
type Runtime struct {
	Config  *Config
	Token   string
	EnvFile string
}

type envRuntime struct {
	PublicURL           string `envconfig:"GITSTACK_PUBLIC_URL"`
	RailwayPublicDomain string `envconfig:"RAILWAY_PUBLIC_DOMAIN"`
	Port                string `envconfig:"PORT" default:"8080"`
	Listen              string `envconfig:"GITSTACK_LISTEN"`
	Socket              string `envconfig:"GITSTACK_SOCKET" default:"/tmp/gitstack.sock"`
	SecretKey           string `envconfig:"GITSTACK_SECRET_KEY"`

	// TLSCertFile and TLSKeyFile make the main listener serve HTTPS; both
	// or neither. See config.TLSConfig.
	TLSCertFile string `envconfig:"GITSTACK_TLS_CERT_FILE"`
	TLSKeyFile  string `envconfig:"GITSTACK_TLS_KEY_FILE"`

	// TrustedProxies is parsed by clientip.ParseProxies; see
	// Config.TrustedProxies.
	TrustedProxies []string `envconfig:"GITSTACK_TRUSTED_PROXIES"`
	// CloudflareOriginSecret is parsed by clientip.ParseOriginSecret and
	// kept only as digests; see Config.TrustedProxies.
	CloudflareOriginSecret []string `envconfig:"GITSTACK_CLOUDFLARE_ORIGIN_SECRET"`

	SignupMode string   `envconfig:"GITSTACK_SIGNUP_MODE" default:"closed"`
	Allowlist  []string `envconfig:"GITSTACK_AUTH_ALLOWLIST"`
	DevAuth    bool     `envconfig:"GITSTACK_DEV_AUTH" default:"false"`
	// Hosted is the hosted service; see Config.Hosted.
	Hosted bool `envconfig:"GITSTACK_HOSTED" default:"false"`
	// SetupToken is the setup wizard's token; see Config.SetupToken.
	SetupToken string `envconfig:"GITSTACK_SETUP_TOKEN"`
	// PasskeySignup lets new accounts sign up with a passkey; see
	// config.AuthConfig.
	// It defaults to !Hosted (hostedFromEnv), so it is read as a string.
	PasskeySignup string `envconfig:"GITSTACK_PASSKEY_SIGNUP"`
	// AdminAccounts is the bootstrap-admin set: see config.AuthConfig.
	AdminAccounts []string `envconfig:"GITSTACK_ADMIN_ACCOUNTS"`
	// LegacyAdminHandles is read only to warn that it is ignored.
	LegacyAdminHandles string `envconfig:"GITSTACK_ADMIN_HANDLES"`
	// SignupHourlyCap bounds account creation in open signup mode (#201).
	// 0 disables the cap; see config.AuthConfig.SignupHourlyCap.
	SignupHourlyCap int `envconfig:"GITSTACK_SIGNUP_HOURLY_CAP" default:"60"`
	// SignupUserCap closes signup once the server holds this many user
	// accounts (#249). 0 disables; see config.AuthConfig.SignupUserCap.
	SignupUserCap int `envconfig:"GITSTACK_SIGNUP_USER_CAP" default:"0"`
	// SeedDemo and PlanEnforce default to Hosted (hostedFromEnv), so they
	// are read as strings: unset has to be told apart from false.
	SeedDemo    string `envconfig:"GITSTACK_SEED_DEMO"`
	PlanEnforce string `envconfig:"GITSTACK_PLAN_ENFORCE"`

	// EntityCache is the kill switch for the cache of app entities: off
	// (or false, or 0) turns it off at startup; anything else leaves it on.
	EntityCache string `envconfig:"GITSTACK_ENTITY_CACHE"`

	// Data-volume limits (#197, #198). Parsed as byte sizes ("1073741824",
	// "1GiB", "512M"; binary units) so operators aren't forced to count
	// zeros. Kept as strings here because envconfig's int64 parsing does
	// not accept unit suffixes; MinFreeBytes additionally needs unset
	// (default applies) distinguished from an explicit 0 (disabled).
	MaxPackBytes string `envconfig:"GITSTACK_MAX_PACK_BYTES"`
	MaxRepoBytes string `envconfig:"GITSTACK_MAX_REPO_BYTES"`
	MinFreeBytes string `envconfig:"GITSTACK_MIN_FREE_BYTES"`
	// The lane caps default on; unset means the default, 0 turns one off.
	LaneMaxBytes     string `envconfig:"GITSTACK_LANE_MAX_BYTES"`
	LaneMaxPushBytes string `envconfig:"GITSTACK_LANE_MAX_PUSH_BYTES"`
	LaneMaxStacks    string `envconfig:"GITSTACK_LANE_MAX_STACKS"`
	// The new-account daily caps default on; 0 turns one off.
	NewAccountDailyPushes   string `envconfig:"GITSTACK_NEW_ACCOUNT_DAILY_PUSHES"`
	NewAccountDailyComments string `envconfig:"GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS"`

	// OIDC is the one OpenID Connect provider; see config.OIDCConfig.
	OIDCIssuer       string `envconfig:"GITSTACK_OIDC_ISSUER"`
	OIDCClientID     string `envconfig:"GITSTACK_OIDC_CLIENT_ID"`
	OIDCClientSecret string `envconfig:"GITSTACK_OIDC_CLIENT_SECRET"`
	OIDCName         string `envconfig:"GITSTACK_OIDC_NAME"`
	OIDCScopes       string `envconfig:"GITSTACK_OIDC_SCOPES"`
	OIDCTrustEmails  bool   `envconfig:"GITSTACK_OIDC_TRUST_EMAILS" default:"false"`

	GitHubClientID         string `envconfig:"GITSTACK_GH_CLIENT_ID"`
	GitHubClientSecret     string `envconfig:"GITSTACK_GH_CLIENT_SECRET"`
	GitHubOAuthCallback    string `envconfig:"GITSTACK_GH_CALLBACK_URL"`
	GitHubOAuthMode        string `envconfig:"GITSTACK_GH_OAUTH_MODE"`
	BuildkiteMode          string `envconfig:"GITSTACK_BUILDKITE_MODE"`
	CIPollInterval         string `envconfig:"GITSTACK_CI_POLL_INTERVAL"`
	CIWebhookAllowPrivate  bool   `envconfig:"GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE" default:"false"`
	GitHubAppMode          string `envconfig:"GITSTACK_GH_APP_MODE"`
	GitHubAppID            string `envconfig:"GITSTACK_GH_APP_ID"`
	GitHubAppSlug          string `envconfig:"GITSTACK_GH_APP_SLUG"`
	GitHubAppClientID      string `envconfig:"GITSTACK_GH_APP_CLIENT_ID"`
	GitHubAppClientSecret  string `envconfig:"GITSTACK_GH_APP_CLIENT_SECRET"`
	GitHubAppPrivateKey    string `envconfig:"GITSTACK_GH_APP_PRIVATE_KEY"`
	GitHubAppKeyFile       string `envconfig:"GITSTACK_GH_APP_PRIVATE_KEY_FILE"`
	GitHubAppSetupURL      string `envconfig:"GITSTACK_GH_APP_SETUP_URL"`
	GitHubAppUserCallback  string `envconfig:"GITSTACK_GH_APP_USER_CALLBACK_URL"`
	GitHubAppAPIBaseURL    string `envconfig:"GITSTACK_GH_APP_API_BASE_URL"`
	GitHubAppGitBaseURL    string `envconfig:"GITSTACK_GH_APP_GIT_BASE_URL"`
	GitHubAppLocalRepoDir  string `envconfig:"GITSTACK_GH_APP_LOCAL_REPO_ROOT"`
	GitHubAppWebhookSecret string `envconfig:"GITSTACK_GH_APP_WEBHOOK_SECRET"`
	GitHubAppWebhookSync   bool   `envconfig:"GITSTACK_GH_WEBHOOK_SYNC" default:"false"`

	CommitAuthorName     string `envconfig:"GITSTACK_SERVER_COMMIT_AUTHOR_NAME"`
	CommitAuthorEmail    string `envconfig:"GITSTACK_SERVER_COMMIT_AUTHOR_EMAIL"`
	CommitterName        string `envconfig:"GITSTACK_SERVER_COMMITTER_NAME"`
	CommitterEmail       string `envconfig:"GITSTACK_SERVER_COMMITTER_EMAIL"`
	SignCommits          bool   `envconfig:"GITSTACK_SIGN_COMMITS" default:"false"`
	CommitSigningKey     string `envconfig:"GITSTACK_SIGNING_KEY"`
	CommitSigningFormat  string `envconfig:"GITSTACK_SIGNING_FORMAT"`
	CommitSigningProgram string `envconfig:"GITSTACK_SIGNING_PROGRAM"`

	// MinClientVersion raises the server's floor on gs above the built-in
	// buildinfo.MinClient; a lower value is ignored (clientFloor).
	MinClientVersion string `envconfig:"GITSTACK_MIN_CLIENT_VERSION" default:""`

	UpdateCheckDisable  bool          `envconfig:"GITSTACK_UPDATE_CHECK_DISABLE" default:"false"`
	UpdateCheckInterval time.Duration `envconfig:"GITSTACK_UPDATE_CHECK_INTERVAL" default:"1h"`
	UpdateCheckRepo     string        `envconfig:"GITSTACK_UPDATE_CHECK_REPO" default:"alethi-dev/gitstack-releases"`

	// UsagePingURL is where the usage ping goes; see Config.UsagePingURL.
	UsagePingURL string `envconfig:"GITSTACK_USAGE_PING_URL"`

	PostHogAPIKey     string `envconfig:"GITSTACK_POSTHOG_API_KEY"`
	PostHogHost       string `envconfig:"GITSTACK_POSTHOG_HOST" default:"https://us.i.posthog.com"`
	PostHogProjectURL string `envconfig:"GITSTACK_POSTHOG_PROJECT_URL"`

	AhrefsAnalyticsKey string `envconfig:"GITSTACK_AHREFS_ANALYTICS_KEY"`

	LogLevel string `envconfig:"GITSTACK_LOG_LEVEL"`

	TelemetryEnabled  bool    `envconfig:"GITSTACK_TELEMETRY_ENABLED" default:"false"`
	TelemetryEndpoint string  `envconfig:"GITSTACK_TELEMETRY_OTLP_ENDPOINT"`
	TelemetrySample   float64 `envconfig:"GITSTACK_TELEMETRY_SAMPLE_RATE" default:"1"`
	TelemetryLogLevel string  `envconfig:"GITSTACK_TELEMETRY_LOG_LEVEL" default:"warn"`

	// ResendAPIKey enables outbound email via Resend. Empty (the default)
	// means log-only dev mode: rendered emails are logged, never sent.
	ResendAPIKey string `envconfig:"GITSTACK_RESEND_API_KEY"`
	EmailFrom    string `envconfig:"GITSTACK_EMAIL_FROM" default:"GitStack <notifications@gitstack.sh>"`
	// EmailReplyTo is where replies to GitStack's emails go. Empty (the
	// default) sends no Reply-To, so replies go to EmailFrom.
	EmailReplyTo string `envconfig:"GITSTACK_EMAIL_REPLY_TO"`
	// SupportEmail is the address emails name for help ("email
	// support@..."), and the Reply-To when EmailReplyTo is empty. Empty
	// (the default) names none.
	SupportEmail string `envconfig:"GITSTACK_SUPPORT_EMAIL"`

	// Stripe billing (optional). Billing is disabled end to end when
	// StripeSecretKey is empty; see StripeConfig.
	StripeSecretKey       string `envconfig:"GITSTACK_STRIPE_SECRET_KEY"`
	StripeWebhookSecret   string `envconfig:"GITSTACK_STRIPE_WEBHOOK_SECRET"`
	StripePriceProMonthly string `envconfig:"GITSTACK_STRIPE_PRICE_PRO_MONTHLY"`
	StripePriceProAnnual  string `envconfig:"GITSTACK_STRIPE_PRICE_PRO_ANNUAL"`

	// The storage core; see config.StorageConfig.
	StorageDatabaseURL string `envconfig:"GITSTACK_DATABASE_URL"`
	StorageObjStore    string `envconfig:"GITSTACK_OBJSTORE"`
	StorageScratch     string `envconfig:"GITSTACK_STORAGE_SCRATCH"`
	// Read by storageFromEnv, not envconfig, so a bad value is named in
	// the storage's ConfigError.
	StorageDeleteAge        string `envconfig:"GITSTACK_STORAGE_DELETE_AGE"`
	StorageStallAfterUpload string `envconfig:"GITSTACK_STORAGE_STALL_AFTER_UPLOAD"`
	StorageStallAfterCommit string `envconfig:"GITSTACK_STORAGE_STALL_AFTER_COMMIT"`
	StorageDeletes          string `envconfig:"GITSTACK_STORAGE_DELETES"`
	StorageCacheBudget      string `envconfig:"GITSTACK_STORAGE_CACHE_BUDGET"`
}

// LoadDotEnv loads $GITSTACK_ENV_FILE when set, otherwise .env from the
// current directory when present. Existing environment variables keep
// precedence, matching Railway and Docker --env-file behavior.
func LoadDotEnv() (string, error) {
	if explicit := os.Getenv("GITSTACK_ENV_FILE"); explicit != "" {
		return loadDotEnvFile(explicit)
	}
	envFile, err := loadOptionalDotEnvFile(defaultEnvFile)
	if err != nil {
		return "", err
	}
	return envFile, nil
}

// LoadRuntime resolves server config from environment variables, optionally
// loaded from $GITSTACK_ENV_FILE or .env.
func LoadRuntime() (*Runtime, error) {
	return loadRuntime(false)
}

// CheckRuntime reads the server's config exactly as LoadRuntime does, and
// fails where it fails, without its side effects on the machine: it makes
// no data or repo folder, writes no signing key file and stamps no
// resolved path back into the environment. `gitstack-server check-config`
// runs it to check a deploy's settings away from the server.
func CheckRuntime() (*Runtime, error) {
	return loadRuntime(true)
}

func loadRuntime(check bool) (*Runtime, error) {
	envFile, err := LoadDotEnv()
	if err != nil {
		return nil, err
	}
	raw, err := readEnvRuntime()
	if err != nil {
		return nil, err
	}
	return buildRuntime(raw, envFile, check)
}

func loadDotEnvFile(path string) (string, error) {
	if err := godotenv.Load(path); err != nil {
		return "", fmt.Errorf("load %s: %w", path, err)
	}
	envFile, err := absPath(path)
	if err != nil {
		return "", fmt.Errorf("resolve env file: %w", err)
	}
	return envFile, nil
}

func loadOptionalDotEnvFile(path string) (string, error) {
	if err := godotenv.Load(path); err == nil {
		envFile, err := absPath(path)
		if err != nil {
			return "", fmt.Errorf("resolve env file: %w", err)
		}
		return envFile, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("load %s: %w", path, err)
	}
	return "", nil
}

func readEnvRuntime() (envRuntime, error) {
	var raw envRuntime
	if err := envconfig.Process("", &raw); err != nil {
		return envRuntime{}, err
	}
	return raw, nil
}

func runtimeFromEnv(raw envRuntime, envFile string) (*Runtime, error) {
	return buildRuntime(raw, envFile, false)
}

// buildRuntime resolves raw into the Runtime. check skips the side
// effects (CheckRuntime).
func buildRuntime(raw envRuntime, envFile string, check bool) (*Runtime, error) {
	tlsCfg, err := tlsFromEnv(raw.TLSCertFile, raw.TLSKeyFile)
	if err != nil {
		return nil, err
	}
	canonicalPublicURL := strings.TrimRight(raw.PublicURL, "/")
	if canonicalPublicURL == "" && raw.RailwayPublicDomain != "" {
		canonicalPublicURL = "https://" + strings.TrimRight(raw.RailwayPublicDomain, "/")
	}
	publicURL := canonicalPublicURL
	if publicURL == "" {
		scheme := "http"
		if tlsCfg.Enabled() {
			scheme = "https"
		}
		publicURL = scheme + "://localhost:" + raw.Port
	}
	listen := raw.Listen
	if listen == "" {
		listen = "0.0.0.0:" + raw.Port
	}
	socket := raw.Socket
	if socket != "" {
		socket, err = absPath(socket)
		if err != nil {
			return nil, fmt.Errorf("resolve socket: %w", err)
		}
	}
	// Everything the server keeps on disk is in the scratch folder, on the
	// server's own disk (GITSTACK_STORAGE_SCRATCH): the storage core's
	// folder (the repo caches, its lease holder id and the instance lock)
	// and the fake GitHub's folder. The repo root is a name space under the
	// core's folder: each repo's path names it by id, and the core serves
	// it from its cache, so nothing is written there. It exists for the
	// health check.
	storageCfg := storageFromEnv(raw)
	repoRoot := filepath.Join(storageCfg.CoreFolder(), "repos")
	if !check {
		if err := os.MkdirAll(repoRoot, 0o700); err != nil {
			return nil, fmt.Errorf("mkdir the storage core's folder: %w", err)
		}
		// The hook socket's folder (GITSTACK_SOCKET), which was the data
		// dir in older setups that put the socket there.
		if socket != "" {
			if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
				return nil, fmt.Errorf("mkdir the hook socket's folder: %w", err)
			}
		}
	}
	// GITSTACK_SECRET_KEY is required: the server refuses to start without it.
	// Nothing auto-mints key material; use: openssl rand -base64 32
	if raw.SecretKey == "" {
		return nil, fmt.Errorf("GITSTACK_SECRET_KEY is required: set it in the environment or env file (generate one with: openssl rand -base64 32)")
	}
	token := raw.SecretKey
	adminGitHubIDs, adminULIDs, err := ParseAdminAccounts(compactStrings(raw.AdminAccounts))
	if err != nil {
		return nil, fmt.Errorf("GITSTACK_ADMIN_ACCOUNTS: %w", err)
	}
	// GITSTACK_SETUP_TOKEN is not checked here: one too short to use
	// refuses setup, not the server's start (setup.NewToken), and a
	// server that is set up never reads it.
	trustedProxies, err := clientip.ParseProxies(raw.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("GITSTACK_TRUSTED_PROXIES: %w", err)
	}
	originSecret, err := clientip.ParseOriginSecret(raw.CloudflareOriginSecret)
	if err != nil {
		return nil, fmt.Errorf("GITSTACK_CLOUDFLARE_ORIGIN_SECRET: %w", err)
	}
	trustedProxies = trustedProxies.WithOriginSecret(originSecret).
		WithPublicHTTPS(strings.HasPrefix(strings.ToLower(publicURL), "https://")).
		WithRailway(RunningOnRailway(os.Getenv))
	if strings.TrimSpace(raw.LegacyAdminHandles) != "" {
		log.Warn("GITSTACK_ADMIN_HANDLES is ignored: handles can change hands, so list admins by account in GITSTACK_ADMIN_ACCOUNTS (github:<numeric user id> or user:<ulid>)")
	}

	ghClientID := raw.GitHubClientID
	ghCallback := raw.GitHubOAuthCallback
	if ghCallback == "" {
		ghCallback = publicURL + "/auth/github/callback"
	}
	ghMode := strings.TrimSpace(raw.GitHubOAuthMode)
	ghSecret := raw.GitHubClientSecret
	switch ghMode {
	case "":
	case GitHubOAuthLocal:
		// The sandbox's stand-in for GitHub signs people in with its own
		// app; the httpapi node serves it, and only with dev login.
		ghClientID, ghSecret = localGitHubClientID, localGitHubClientSecret
	default:
		return nil, fmt.Errorf("GITSTACK_GH_OAUTH_MODE must be empty or %q, not %q", GitHubOAuthLocal, ghMode)
	}
	appMode := raw.GitHubAppMode
	appID, err := parseOptionalInt64("GITSTACK_GH_APP_ID", raw.GitHubAppID)
	if err != nil {
		return nil, err
	}
	if appMode == "" && (appID != 0 || raw.GitHubAppSlug != "" || raw.GitHubAppPrivateKey != "" || raw.GitHubAppKeyFile != "") {
		appMode = "github"
	}
	appSetupURL := raw.GitHubAppSetupURL
	if appSetupURL == "" {
		appSetupURL = publicURL + "/github/install/callback"
	}
	appUserCallbackURL := raw.GitHubAppUserCallback
	if appUserCallbackURL == "" {
		appUserCallbackURL = publicURL + "/github/app/user/callback"
	}
	localRepoRoot := raw.GitHubAppLocalRepoDir
	if localRepoRoot == "" && appMode == "local" {
		localRepoRoot = filepath.Join(storageCfg.ScratchFolder(), "github")
	}
	if localRepoRoot != "" {
		localRepoRoot, err = absPath(localRepoRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve github app local repo root: %w", err)
		}
	}
	appKeyFile := raw.GitHubAppKeyFile
	if appKeyFile != "" {
		appKeyFile, err = absPath(appKeyFile)
		if err != nil {
			return nil, fmt.Errorf("resolve github app private key file: %w", err)
		}
	}
	logLevel, err := logLevelFromEnv(raw.LogLevel)
	if err != nil {
		return nil, err
	}
	usagePingURL, err := usagePingURLFromEnv(raw.UsagePingURL)
	if err != nil {
		return nil, err
	}
	signingFormat, err := gitcmd.NormalizeSigningFormat(raw.CommitSigningFormat)
	if err != nil {
		return nil, fmt.Errorf("GITSTACK_SIGNING_FORMAT: %w", err)
	}
	maxPackBytes, err := parseByteSize("GITSTACK_MAX_PACK_BYTES", raw.MaxPackBytes)
	if err != nil {
		return nil, err
	}
	maxRepoBytes, err := parseByteSize("GITSTACK_MAX_REPO_BYTES", raw.MaxRepoBytes)
	if err != nil {
		return nil, err
	}
	// The low-disk guard defaults ON: unset (or set-but-empty, matching the
	// EmailFrom convention above) means 512 MiB, and only an explicit 0
	// disables it. A full data volume fails every git write, so this one is
	// not opt-in.
	minFreeBytes := int64(defaultMinFreeBytes)
	if strings.TrimSpace(raw.MinFreeBytes) != "" {
		minFreeBytes, err = parseByteSize("GITSTACK_MIN_FREE_BYTES", raw.MinFreeBytes)
		if err != nil {
			return nil, err
		}
	}
	laneMaxBytes, err := byteSizeOr("GITSTACK_LANE_MAX_BYTES", raw.LaneMaxBytes, defaultLaneMaxBytes)
	if err != nil {
		return nil, err
	}
	laneMaxPushBytes, err := byteSizeOr("GITSTACK_LANE_MAX_PUSH_BYTES", raw.LaneMaxPushBytes, defaultLaneMaxPushBytes)
	if err != nil {
		return nil, err
	}
	laneMaxStacks, err := countOr("GITSTACK_LANE_MAX_STACKS", raw.LaneMaxStacks, defaultLaneMaxStacks)
	if err != nil {
		return nil, err
	}
	newAccountPushes, err := countOr("GITSTACK_NEW_ACCOUNT_DAILY_PUSHES", raw.NewAccountDailyPushes, defaultNewAccountDaily)
	if err != nil {
		return nil, err
	}
	newAccountComments, err := countOr("GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS", raw.NewAccountDailyComments, defaultNewAccountDaily)
	if err != nil {
		return nil, err
	}
	hosted, err := hostedFromEnv(raw)
	if err != nil {
		return nil, err
	}
	posthog := PostHogConfig{
		APIKey:     raw.PostHogAPIKey,
		Host:       strings.TrimRight(raw.PostHogHost, "/"),
		ProjectURL: strings.TrimRight(raw.PostHogProjectURL, "/"),
	}
	ahrefsKey := strings.TrimSpace(raw.AhrefsAnalyticsKey)
	if !hosted.analytics {
		posthog.APIKey, posthog.ProjectURL, ahrefsKey = "", "", ""
	}
	if !check {
		normalizeRuntimeEnv(envFile, socket, token, localRepoRoot)
	}

	minClient, minClientWarning := clientFloor(raw.MinClientVersion, buildinfo.MinClient)
	cfg := &Config{
		Listen:           listen,
		TLS:              tlsCfg,
		RepoRoot:         repoRoot,
		Socket:           socket,
		LogLevel:         logLevel,
		MinClientVersion: minClient,
		MinClientWarning: minClientWarning,
		UpdateCheck: UpdateCheckConfig{
			Disabled: raw.UpdateCheckDisable,
			Interval: raw.UpdateCheckInterval,
			Repo:     raw.UpdateCheckRepo,
		},
		UsagePingURL:       usagePingURL,
		PublicURL:          publicURL,
		CanonicalPublicURL: canonicalPublicURL,
		TrustedProxies:     trustedProxies,
		Hosted:             raw.Hosted,
		SetupToken:         strings.TrimSpace(raw.SetupToken),
		HostedWarnings:     hosted.warnings,
		SeedDemo:           hosted.seedDemo,
		DisableEntityCache: entityCacheOff(raw.EntityCache),
		Plans:              PlanConfig{Enforce: hosted.planEnforce},
		Limits: LimitsConfig{
			MaxPackBytes: maxPackBytes,
			MaxRepoBytes: maxRepoBytes,
			MinFreeBytes: minFreeBytes,

			LaneMaxBytes:     laneMaxBytes,
			LaneMaxPushBytes: laneMaxPushBytes,
			LaneMaxStacks:    laneMaxStacks,

			NewAccountDailyPushes:   newAccountPushes,
			NewAccountDailyComments: newAccountComments,
		},
		Storage:            storageCfg,
		AppDB:              appDBFromEnv(raw),
		PostHog:            posthog,
		AhrefsAnalyticsKey: ahrefsKey,
		Telemetry: TelemetryConfig{
			Enabled:  raw.TelemetryEnabled,
			Endpoint: strings.TrimSpace(raw.TelemetryEndpoint),
			Sample:   raw.TelemetrySample,
			LogLevel: strings.TrimSpace(raw.TelemetryLogLevel),
		},
		Email: EmailConfig{
			ResendAPIKey: strings.TrimSpace(raw.ResendAPIKey),
			From:         strings.TrimSpace(raw.EmailFrom),
			ReplyTo:      strings.TrimSpace(raw.EmailReplyTo),
			Support:      strings.TrimSpace(raw.SupportEmail),
		},
		Stripe: StripeConfig{
			SecretKey:       strings.TrimSpace(raw.StripeSecretKey),
			WebhookSecret:   strings.TrimSpace(raw.StripeWebhookSecret),
			PriceProMonthly: strings.TrimSpace(raw.StripePriceProMonthly),
			PriceProAnnual:  strings.TrimSpace(raw.StripePriceProAnnual),
		},
		GitHubOAuth: GitHubOAuthConfig{
			ClientID:     ghClientID,
			ClientSecret: ghSecret,
			CallbackURL:  ghCallback,
			Mode:         ghMode,
		},
		OIDC: OIDCConfig{
			Issuer:       strings.TrimSpace(raw.OIDCIssuer),
			ClientID:     strings.TrimSpace(raw.OIDCClientID),
			ClientSecret: raw.OIDCClientSecret,
			Name:         strings.TrimSpace(raw.OIDCName),
			Scopes:       strings.FieldsFunc(raw.OIDCScopes, func(r rune) bool { return r == ' ' || r == ',' }),
			TrustEmails:  raw.OIDCTrustEmails,
		},
		GitHubApp: GitHubAppConfig{
			Mode:            appMode,
			AppID:           appID,
			Slug:            raw.GitHubAppSlug,
			ClientID:        raw.GitHubAppClientID,
			ClientSecret:    raw.GitHubAppClientSecret,
			PrivateKey:      raw.GitHubAppPrivateKey,
			PrivateKeyFile:  appKeyFile,
			WebhookSecret:   raw.GitHubAppWebhookSecret,
			WebhookSync:     raw.GitHubAppWebhookSync,
			SetupURL:        appSetupURL,
			UserCallbackURL: appUserCallbackURL,
			APIBaseURL:      raw.GitHubAppAPIBaseURL,
			GitBaseURL:      raw.GitHubAppGitBaseURL,
			LocalRepoRoot:   localRepoRoot,
		},
		Auth: AuthConfig{
			SignupMode:      raw.SignupMode,
			Allowlist:       compactStrings(raw.Allowlist),
			DevAuth:         raw.DevAuth,
			Hosted:          raw.Hosted,
			PasskeySignup:   hosted.passkeySignup,
			AdminGitHubIDs:  adminGitHubIDs,
			AdminULIDs:      adminULIDs,
			SignupHourlyCap: raw.SignupHourlyCap,
			SignupUserCap:   raw.SignupUserCap,
		},
		Commit: CommitConfig{
			AuthorName:     raw.CommitAuthorName,
			AuthorEmail:    raw.CommitAuthorEmail,
			CommitterName:  raw.CommitterName,
			CommitterEmail: raw.CommitterEmail,
			Signing: gitcmd.Signing{
				Enabled: raw.SignCommits,
				Key:     raw.CommitSigningKey,
				Format:  signingFormat,
				Program: raw.CommitSigningProgram,
			},
		},
	}
	if cfg.Auth.SignupMode == "" {
		// Fail safe: an unset signup mode rejects new signups rather than
		// opening the instance to the whole internet. Operators opt in
		// explicitly with GITSTACK_SIGNUP_MODE=open|allowlist.
		cfg.Auth.SignupMode = "closed"
	}
	switch cfg.Auth.SignupMode {
	case "open", "allowlist", "closed":
	default:
		return nil, fmt.Errorf("GITSTACK_SIGNUP_MODE %q is not one of open, allowlist or closed", cfg.Auth.SignupMode)
	}
	if cfg.Email.ReplyTo == "" {
		// One variable for a self-host's help address: replies go to it
		// too unless GITSTACK_EMAIL_REPLY_TO says otherwise.
		cfg.Email.ReplyTo = cfg.Email.Support
	}
	if cfg.Email.From == "" {
		// Like SignupMode above: envconfig only applies the default tag when
		// the variable is truly unset, so a set-but-empty GITSTACK_EMAIL_FROM
		// (e.g. a half-uncommented .env line) would otherwise leave the
		// sender empty and make every real send fail permanently.
		cfg.Email.From = defaultEmailFrom
	}
	if err := cfg.Commit.Validate(); err != nil {
		return nil, err
	}
	if cfg.CI, err = ciFromEnv(raw); err != nil {
		return nil, err
	}
	if cfg.Commit.Signing.Enabled && !check {
		keyPath, err := resolveSigningKey(cfg.Commit.Signing.Key)
		if err != nil {
			return nil, err
		}
		cfg.Commit.Signing.Key = keyPath
	}
	return &Runtime{
		Config:  cfg,
		Token:   token,
		EnvFile: envFile,
	}, nil
}

// logLevelFromEnv reads GITSTACK_LOG_LEVEL: debug, info, warn (or
// warning) or error, in any case. Unset or blank is info. Another value is
// an error, as an unknown GITSTACK_SIGNUP_MODE is, so a typo never leaves
// the server logging at a level nobody chose.
func logLevelFromEnv(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "info", nil
	}
	lv, ok := log.ParseLevelStrict(v)
	if !ok {
		return "", fmt.Errorf("GITSTACK_LOG_LEVEL is %q, not debug, info, warn or error", v)
	}
	return strings.ToLower(lv.String()), nil
}

// storageFromEnv reads the storage core's settings: the core is the only
// storage (Postgres and the bucket are the truth), and it needs both
// GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE. Any setting the server
// cannot use (a missing or malformed URL, a switch, a duration or a
// cache budget it cannot read, a delete age under the minimum) is
// ConfigError, which stops the server and fails check-config: the core
// never runs on settings in doubt. The crash drill without dev auth is
// ignored and named in Warning. Neither message carries a value: they
// name variables only, since a URL can hold a password.
func storageFromEnv(raw envRuntime) StorageConfig {
	cfg, err := coreFromEnv(raw)
	if err != nil {
		return StorageConfig{ConfigError: err.Error(), Scratch: scratchFromEnv(raw)}
	}
	if cfg.CacheBudgetBytes, cfg.CacheBudgetPercent, err = cacheBudgetFromEnv(raw.StorageCacheBudget); err != nil {
		return StorageConfig{ConfigError: err.Error(), Scratch: cfg.Scratch}
	}
	cfg.Warning = ignoredDrill(cfg, raw.DevAuth)
	if !raw.DevAuth {
		cfg.StallAfterUpload, cfg.StallAfterCommit = 0, 0
	}
	return cfg
}

// cacheBudgetFromEnv reads GITSTACK_STORAGE_CACHE_BUDGET: a size with a
// binary unit ("20GiB", "512M") or a percentage of the scratch disk
// ("40%"), from 1 to MaxCacheBudgetPercent; unset is
// DefaultCacheBudgetPercent. Zero is refused: a core that never evicts
// fills the server's disk. The error names the variable, never its
// value.
func cacheBudgetFromEnv(raw string) (int64, int, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, DefaultCacheBudgetPercent, nil
	}
	bad := fmt.Errorf("GITSTACK_STORAGE_CACHE_BUDGET is not a size (like 20GiB) or a percentage of the scratch disk from 1%% to %d%% (like 50%%)", MaxCacheBudgetPercent)
	if pct, ok := strings.CutSuffix(v, "%"); ok {
		n, err := strconv.Atoi(strings.TrimSpace(pct))
		if err != nil || n < 1 || n > MaxCacheBudgetPercent {
			return 0, 0, bad
		}
		return 0, n, nil
	}
	n, err := parseByteSize("GITSTACK_STORAGE_CACHE_BUDGET", v)
	if err != nil || n <= 0 {
		return 0, 0, bad
	}
	return n, 0, nil
}

// ignoredDrill names the crash drill's settings when they are set without
// dev auth, "" otherwise. With dev auth the core runs the drill in its
// commit step: each ref transaction is held between its upload and its
// Postgres transaction (GITSTACK_STORAGE_STALL_AFTER_UPLOAD), or between
// that transaction and its answer to git
// (GITSTACK_STORAGE_STALL_AFTER_COMMIT), the windows `mage storage e2e`
// kills the server in.
func ignoredDrill(cfg StorageConfig, devAuth bool) string {
	var drill []string
	if cfg.StallAfterUpload > 0 && !devAuth {
		drill = append(drill, "GITSTACK_STORAGE_STALL_AFTER_UPLOAD")
	}
	if cfg.StallAfterCommit > 0 && !devAuth {
		drill = append(drill, "GITSTACK_STORAGE_STALL_AFTER_COMMIT")
	}
	if len(drill) == 0 {
		return ""
	}
	return strings.Join(drill, ", ") + " ignored: the crash drill needs GITSTACK_DEV_AUTH=true"
}

// coreFromEnv reads the storage core's settings; any error is the
// server's ConfigError.
func coreFromEnv(raw envRuntime) (StorageConfig, error) {
	deletes, err := onOffFromEnv("GITSTACK_STORAGE_DELETES", raw.StorageDeletes)
	if err != nil {
		return StorageConfig{}, err
	}
	deleteAge, err := durationFromEnv("GITSTACK_STORAGE_DELETE_AGE", raw.StorageDeleteAge)
	if err != nil {
		return StorageConfig{}, err
	}
	stall, err := durationFromEnv("GITSTACK_STORAGE_STALL_AFTER_UPLOAD", raw.StorageStallAfterUpload)
	if err != nil {
		return StorageConfig{}, err
	}
	stallCommit, err := durationFromEnv("GITSTACK_STORAGE_STALL_AFTER_COMMIT", raw.StorageStallAfterCommit)
	if err != nil {
		return StorageConfig{}, err
	}
	cfg := StorageConfig{
		DatabaseURL:      strings.TrimSpace(raw.StorageDatabaseURL),
		ObjStore:         strings.TrimSpace(raw.StorageObjStore),
		Scratch:          strings.TrimSpace(raw.StorageScratch),
		DeleteAge:        deleteAge,
		StallAfterUpload: stall,
		StallAfterCommit: stallCommit,
		Deletes:          deletes,
	}
	var missing []string
	if cfg.DatabaseURL == "" {
		missing = append(missing, "GITSTACK_DATABASE_URL")
	}
	if cfg.ObjStore == "" {
		missing = append(missing, "GITSTACK_OBJSTORE")
	}
	if len(missing) > 0 {
		return StorageConfig{}, fmt.Errorf("the storage core needs GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE; %s is not set", strings.Join(missing, " and "))
	}
	if err := checkDatabaseURL(cfg.DatabaseURL); err != nil {
		return StorageConfig{}, err
	}
	if err := checkObjStoreURL(cfg.ObjStore); err != nil {
		return StorageConfig{}, err
	}
	if cfg.DeleteAge < 0 || (cfg.DeleteAge > 0 && cfg.DeleteAge < MinStorageDeleteAge && !raw.DevAuth) {
		return StorageConfig{}, fmt.Errorf("GITSTACK_STORAGE_DELETE_AGE is under the %s minimum; a shorter age is for tests and the sandbox and needs GITSTACK_DEV_AUTH=true", MinStorageDeleteAge)
	}
	cfg.ShortDeleteAge = cfg.DeleteAge > 0 && cfg.DeleteAge < MinStorageDeleteAge
	if cfg.Scratch != "" {
		if cfg.Scratch, err = absPath(cfg.Scratch); err != nil {
			return StorageConfig{}, errors.New("GITSTACK_STORAGE_SCRATCH does not resolve to a folder path")
		}
	}
	return cfg, nil
}

// scratchFromEnv is GITSTACK_STORAGE_SCRATCH as an absolute path, for a
// storage config in error: the server's folders stay where its settings
// put them. "" (the default folder) when unset or not a path.
func scratchFromEnv(raw envRuntime) string {
	s := strings.TrimSpace(raw.StorageScratch)
	if s == "" {
		return ""
	}
	abs, err := absPath(s)
	if err != nil {
		return ""
	}
	return abs
}

// AppDBFromEnv reads where the app tables live, from the environment and
// the env file as LoadRuntime does, and nothing else: for an operator
// command that must run where the rest of the config would refuse, such
// as `gitstack-server settings forget-github` with GITSTACK_SECRET_KEY
// lost or unset.
func AppDBFromEnv() (AppDBConfig, error) {
	if _, err := LoadDotEnv(); err != nil {
		return AppDBConfig{}, err
	}
	raw, err := readEnvRuntime()
	if err != nil {
		return AppDBConfig{}, err
	}
	return appDBFromEnv(raw), nil
}

// appDBFromEnv reads where the app tables and the review data live: the
// Postgres at GITSTACK_DATABASE_URL, which they need. Anything the server
// cannot use is named in ConfigError; it never stops the server.
func appDBFromEnv(raw envRuntime) AppDBConfig {
	cfg := AppDBConfig{DatabaseURL: strings.TrimSpace(raw.StorageDatabaseURL)}
	if cfg.DatabaseURL == "" {
		cfg.ConfigError = "GITSTACK_DATABASE_URL is not set"
		return cfg
	}
	if err := checkDatabaseURL(cfg.DatabaseURL); err != nil {
		cfg.DatabaseURL, cfg.ConfigError = "", err.Error()
	}
	return cfg
}

// clientFloor is the server's floor on gs: the higher of the built-in
// floor and GITSTACK_MIN_CLIENT_VERSION (env), which can raise it but never
// lower it. A value that is lower, equal to it, or not a version is
// ignored; a lower one or a non-version is named in warning, logged at
// boot and reported by check-config.
func clientFloor(env, builtIn string) (floor, warning string) {
	env = strings.TrimPrefix(strings.TrimSpace(env), "v")
	switch {
	case env == "":
		return builtIn, ""
	case !protocol.Valid(env):
		return builtIn, "GITSTACK_MIN_CLIENT_VERSION=" + env + " is not a version, so it is ignored: the server refuses gs older than " + builtIn + ", its built-in floor"
	case protocol.Compare(env, builtIn) > 0:
		return env, ""
	case protocol.Compare(env, builtIn) == 0:
		return builtIn, ""
	}
	return builtIn, "GITSTACK_MIN_CLIENT_VERSION=" + env + " is below this build's floor, so it is ignored: the server refuses gs older than " + builtIn + ". The variable can raise the floor, never lower it"
}

// entityCacheOff reads GITSTACK_ENTITY_CACHE: off, false or 0 turn the
// cache off. Any other value leaves it on rather than stopping the server
// over a kill switch.
func entityCacheOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false", "0":
		return true
	}
	return false
}

// ciFromEnv reads the CI connectors' operator settings:
// GITSTACK_BUILDKITE_MODE ("" calls api.buildkite.com; "local" calls the
// sandbox's stand-in, which needs GITSTACK_DEV_AUTH) and
// GITSTACK_CI_POLL_INTERVAL (how often open builds are read again,
// default DefaultCIPollInterval, at least 1s).
func ciFromEnv(raw envRuntime) (CIConfig, error) {
	c := CIConfig{BuildkiteMode: strings.TrimSpace(raw.BuildkiteMode), PollInterval: DefaultCIPollInterval,
		WebhookAllowPrivate: raw.CIWebhookAllowPrivate,
		// Loopback (a receiver on the same machine) only beside dev login.
		WebhookAllowLoopback: raw.CIWebhookAllowPrivate && raw.DevAuth}
	switch c.BuildkiteMode {
	case "":
	case BuildkiteLocal:
		if !raw.DevAuth {
			return CIConfig{}, fmt.Errorf("GITSTACK_BUILDKITE_MODE=local is the sandbox's stand-in for Buildkite and needs GITSTACK_DEV_AUTH=true")
		}
	default:
		return CIConfig{}, fmt.Errorf("GITSTACK_BUILDKITE_MODE must be empty or %q, not %q", BuildkiteLocal, c.BuildkiteMode)
	}
	d, err := durationFromEnv("GITSTACK_CI_POLL_INTERVAL", raw.CIPollInterval)
	if err != nil {
		return CIConfig{}, err
	}
	if d != 0 {
		if d < time.Second {
			return CIConfig{}, fmt.Errorf("GITSTACK_CI_POLL_INTERVAL must be at least 1s")
		}
		c.PollInterval = d
	}
	return c, nil
}

// durationFromEnv reads an optional duration; "" is zero.
func durationFromEnv(name, raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s is not a duration (like 1080h)", name)
	}
	return d, nil
}

// checkDatabaseURL accepts a postgres:// or postgresql:// URL, or a
// keyword=value connection string; the shadow's connect reports the
// rest. Its errors never quote the value, which holds a password.
func checkDatabaseURL(raw string) error {
	if !strings.Contains(raw, "://") {
		if !strings.Contains(raw, "=") {
			return errors.New("GITSTACK_DATABASE_URL is neither a postgres:// URL nor a keyword=value connection string")
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return errors.New("GITSTACK_DATABASE_URL is not a postgres:// URL")
	}
	return nil
}

// checkObjStoreURL accepts what objstore.Open does: file:///abs/path or
// s3://bucket[/prefix/].
func checkObjStoreURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
	case u.Scheme == "file" && u.Host == "" && u.Path != "":
		return nil
	case u.Scheme == "s3" && u.Host != "":
		return nil
	}
	return errors.New("GITSTACK_OBJSTORE is not a file:///path or s3://bucket/prefix/ URL")
}

// MinStorageDeleteAge is the shortest GITSTACK_STORAGE_DELETE_AGE a
// server without dev auth accepts: repocache.MinDeleteAge, which app code
// cannot import (storagenode's TestMinDeleteAgeIsTheCores pins the two
// equal).
const MinStorageDeleteAge = 45 * 24 * time.Hour

// onOffFromEnv reads a switch that is off unless set to "on"; anything
// but on, off or unset is an error, so a typo never reads as either.
func onOffFromEnv(name, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, fmt.Errorf("%s is not on, off or unset", name)
}

// tlsFromEnv resolves the optional listener certificate pair. Both paths
// must be set together: a half-configured pair is a startup error rather
// than a silent fall back to plain HTTP. Whether the files hold a usable
// key pair is checked by serve before it listens, so the dev subcommands
// that share this loader keep working while a certificate is being minted.
func tlsFromEnv(certFile, keyFile string) (TLSConfig, error) {
	certFile, keyFile = strings.TrimSpace(certFile), strings.TrimSpace(keyFile)
	switch {
	case certFile == "" && keyFile == "":
		return TLSConfig{}, nil
	case certFile == "":
		return TLSConfig{}, errors.New("GITSTACK_TLS_KEY_FILE is set but GITSTACK_TLS_CERT_FILE is not: set both to serve TLS, or neither")
	case keyFile == "":
		return TLSConfig{}, errors.New("GITSTACK_TLS_CERT_FILE is set but GITSTACK_TLS_KEY_FILE is not: set both to serve TLS, or neither")
	}
	cert, err := absPath(certFile)
	if err != nil {
		return TLSConfig{}, fmt.Errorf("resolve GITSTACK_TLS_CERT_FILE: %w", err)
	}
	key, err := absPath(keyFile)
	if err != nil {
		return TLSConfig{}, fmt.Errorf("resolve GITSTACK_TLS_KEY_FILE: %w", err)
	}
	return TLSConfig{CertFile: cert, KeyFile: key}, nil
}

func absPath(path string) (string, error) {
	if path == "" || filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func parseOptionalInt64(name, value string) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return n, nil
}

func compactStrings(in []string) []string {
	out := in[:0]
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// normalizeRuntimeEnv stamps resolved paths and the secret key back into the
// process environment so that hook subprocesses (gitstack-server hook
// pre-receive / post-receive) that call LoadRuntime inherit the same config
// without having to re-parse the env file.
func normalizeRuntimeEnv(envFile, socket, token, localRepoRoot string) {
	if envFile != "" {
		_ = os.Setenv("GITSTACK_ENV_FILE", envFile)
	}
	_ = os.Setenv("GITSTACK_SOCKET", socket)
	_ = os.Setenv("GITSTACK_SECRET_KEY", token)
	if localRepoRoot != "" {
		_ = os.Setenv("GITSTACK_GH_APP_LOCAL_REPO_ROOT", localRepoRoot)
	}
}

// ParseAdminAccounts reads GITSTACK_ADMIN_ACCOUNTS entries. Each names an
// account, never a handle: github:<numeric user id> for the user whose
// connected GitHub account has that id, or user:<ulid> for a GitStack
// account itself (a ULID is case-insensitive; it is stored uppercase). A
// malformed entry is an error, so a typo in who the admins are refuses to
// start rather than silently granting nobody.
func ParseAdminAccounts(entries []string) (githubIDs []int64, userULIDs []string, err error) {
	for _, e := range entries {
		kind, id, _ := strings.Cut(e, ":")
		switch kind {
		case "github":
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil || n <= 0 {
				return nil, nil, fmt.Errorf("entry %q: want github:<numeric user id>", e)
			}
			githubIDs = append(githubIDs, n)
		case "user":
			u := strings.ToUpper(id)
			if !ulid.Valid(u) {
				return nil, nil, fmt.Errorf("entry %q: want user:<ulid>", e)
			}
			userULIDs = append(userULIDs, u)
		default:
			return nil, nil, fmt.Errorf("entry %q: want github:<numeric user id> or user:<ulid>", e)
		}
	}
	return githubIDs, userULIDs, nil
}

// usagePingURLFromEnv is GITSTACK_USAGE_PING_URL: DefaultUsagePingURL when
// unset, else an absolute http or https URL.
func usagePingURLFromEnv(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultUsagePingURL, nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("GITSTACK_USAGE_PING_URL must be an http or https URL, not %q", v)
	}
	return v, nil
}
