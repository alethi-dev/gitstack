package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

type Config struct {
	Listen string
	// TLS, when enabled, makes the main HTTP listener serve HTTPS (and so
	// HTTP/2) directly from a certificate on disk. Unset (the default) keeps
	// the plain-HTTP listener behind a TLS-terminating proxy, which is how
	// production runs; the local sandbox sets it so browsers get HTTP/2.
	TLS TLSConfig
	// RepoRoot is the name space of repo paths, <core folder>/repos
	// (StorageConfig.CoreFolder): a repo's path names it by id, and the
	// storage core serves it from its cache. Nothing is written under it.
	RepoRoot string
	Socket   string
	// AppDB is where the app tables live (GITSTACK_DATABASE_URL).
	AppDB AppDBConfig
	// LogLevel is the lowest level the server logs (GITSTACK_LOG_LEVEL):
	// debug, info, warn or error, never empty on a loaded config. Unset is
	// info; another value stops the server at start.
	LogLevel string

	// MinClientVersion is the server's floor on gs: /api/v1 refuses an
	// older gs with HTTP 426. It is the higher of buildinfo.MinClient and
	// GITSTACK_MIN_CLIENT_VERSION, so it is never empty on a loaded config.
	// MinClientWarning says why the variable was ignored, when it was.
	MinClientVersion string
	MinClientWarning string

	// UpdateCheck controls the background poll of the public release repo
	// that feeds the X-GS-Latest-Client-Version header. Enabled by default;
	// disable for air-gapped servers that must make no outbound GitHub calls.
	UpdateCheck UpdateCheckConfig

	// UsagePingURL (GITSTACK_USAGE_PING_URL) is where the usage ping goes,
	// once the admin turns it on (internal/server/usageping): an http or
	// https URL, DefaultUsagePingURL unless set.
	UsagePingURL string

	// PublicURL is the server's effective external base URL (resolved from
	// GITSTACK_PUBLIC_URL / the Railway domain / a localhost fallback, no
	// trailing slash). It remains available to consumers that require a URL
	// even in an unconfigured development environment.
	PublicURL string

	// CanonicalPublicURL is the trusted operator- or platform-provided origin,
	// normalized without a trailing slash. It is empty only when PublicURL was
	// synthesized from the localhost fallback.
	CanonicalPublicURL string

	// TrustedProxies (GITSTACK_TRUSTED_PROXIES) are the proxies whose
	// X-Forwarded-For, Cf-Connecting-Ip and X-Forwarded-Proto the server
	// reads to find a request's client IP and scheme. Unset, no peer is a
	// proxy and the headers are ignored; see clientip. It also
	// holds GITSTACK_CLOUDFLARE_ORIGIN_SECRET, as digests only: a request
	// that carries the secret came through the operator's Cloudflare, and
	// is the only kind whose Cf-Connecting-Ip is read once it is set.
	TrustedProxies clientip.Proxies

	// Hosted (GITSTACK_HOSTED) is the hosted service. Without it the server
	// is a self-host: no public site, no analytics, and the demo seed and
	// plan enforcement default off (hosted.go). Auth.Hosted is the same
	// switch, read by the signup gate.
	Hosted bool
	// SetupToken (GITSTACK_SETUP_TOKEN) claims a self-host with no users
	// through the setup wizard; "" has the server make one at boot and
	// print it to its log (internal/server/setup).
	SetupToken string
	// HostedWarnings are the settings that contradict Hosted (hosted.go).
	// Boot logs them and check-config prints them; neither refuses.
	HostedWarnings []string

	// SeedDemo seeds the demo repo at boot (GITSTACK_SEED_DEMO, default
	// Hosted).
	SeedDemo bool

	// DisableEntityCache turns off the cache of app entities shared across
	// requests (internal/server/entitycache): GITSTACK_ENTITY_CACHE=off.
	// Every lookup then reads the database, memoized per request only.
	DisableEntityCache bool

	// PostHog enables product analytics + error tracking when APIKey is
	// non-empty. Empty (the default, and always without Hosted) disables
	// every analytics surface: no server events, no browser snippet, no
	// /_ingest proxy route.
	PostHog PostHogConfig

	// AhrefsAnalyticsKey loads Ahrefs Web Analytics (cookieless page views)
	// on the public site pages when non-empty (GITSTACK_AHREFS_ANALYTICS_KEY).
	// Empty (the default, and always without Hosted) renders no script and
	// leaves the CSP untouched.
	AhrefsAnalyticsKey string

	// Telemetry configures the OpenTelemetry pillars. Disabled by default;
	// reuses PostHog.APIKey/Host as the OTLP credentials.
	Telemetry TelemetryConfig

	// Email configures outbound email via Resend. An empty ResendAPIKey
	// (the default) puts sending in log-only dev mode: rendered emails are
	// logged instead of sent, so everything stays testable locally.
	Email EmailConfig

	GitHubOAuth GitHubOAuthConfig
	// CI is the CI connectors' operator settings.
	CI CIConfig
	// OIDC is the server's one OpenID Connect provider (GITSTACK_OIDC_*).
	OIDC      OIDCConfig
	GitHubApp GitHubAppConfig
	Auth      AuthConfig
	Commit    CommitConfig
	Plans     PlanConfig

	// Limits bounds how much of the shared data volume individual git
	// operations may consume. The repo caches and git scratch live on the
	// data volume, so an unbounded push or import can fill the disk and take
	// the server down (#197).
	Limits LimitsConfig

	// Stripe configures the Stripe billing integration. Billing is disabled
	// end to end when Stripe.SecretKey is empty.
	Stripe StripeConfig

	// Storage is the storage core's settings: the truth's Postgres and
	// bucket, the caches' folder and budget, and the deleting jobs'.
	Storage StorageConfig
}

// AppDBConfig is where the app tables and every repo's review data live:
// the Postgres at GITSTACK_DATABASE_URL, which the storage tables share
// (docs/design/2026-10-30-app-tables-to-postgres.md,
// docs/design/2026-10-20-review-data-in-postgres.md).
//
// No setting here stops the server from starting: without a database it
// starts and answers 503 to every request but the health check (its
// ready gate stays closed), and refuses review data on every repo.
// `gitstack-server check-config` fails on ConfigError, so a deploy never
// ships it.
type AppDBConfig struct {
	// DatabaseURL is the Postgres of the app tables and the review data.
	DatabaseURL string
	// ConfigError names the variable the server cannot use; it never
	// carries a value.
	ConfigError string
}

// StorageConfig configures the storage core
// (docs/design/2026-10-17-cloud-storage.md, step 6): Postgres and the
// bucket are the truth, every write takes the repo's lease and runs in
// this server's cache of it, and nothing is kept on a volume. It is the
// only storage; the shadow and the volume modes are gone
// (docs/design/2026-11-15-no-volume.md).
type StorageConfig struct {
	// DatabaseURL is the Postgres of the ref tables (GITSTACK_DATABASE_URL)
	// and ObjStore the bucket (GITSTACK_OBJSTORE: file:///path or
	// s3://bucket/prefix/, with the AWS_* credential variables).
	DatabaseURL string
	ObjStore    string
	// Scratch is the folder on the server's own disk that holds the
	// storage core's folder and the fake GitHub's
	// (GITSTACK_STORAGE_SCRATCH); "" is <os.TempDir()>/gitstack-storage
	// (ScratchFolder).
	Scratch string
	// DeleteAge is how old junk must be before any storage job deletes it:
	// an unfinished upload, a replaced pack, a deleted repo
	// (GITSTACK_STORAGE_DELETE_AGE); zero is repocache.MinDeleteAge, 45
	// days. Tests and the sandbox's labs shorten it, which needs dev auth;
	// ShortDeleteAge is then true.
	DeleteAge      time.Duration
	ShortDeleteAge bool
	// Deletes turns the storage jobs' deletes on
	// (GITSTACK_STORAGE_DELETES=on), for a folder store and a bucket
	// alike; nothing ties it to production. Off, the default, they run
	// dry, so a copy of a database pointed at the real bucket deletes
	// nothing.
	Deletes bool
	// StallAfterUpload holds each ref transaction's commit step between
	// its upload and its Postgres transaction, under the repo's lease
	// (GITSTACK_STORAGE_STALL_AFTER_UPLOAD), the window the local crash
	// drill kills the server in. Without dev auth the core ignores it.
	StallAfterUpload time.Duration
	// StallAfterCommit holds each of the core's commit steps between its
	// Postgres transaction and its answer to git
	// (GITSTACK_STORAGE_STALL_AFTER_COMMIT): the truth has the change and
	// the cache does not yet. Dev auth only.
	StallAfterCommit time.Duration
	// CacheBudgetBytes and CacheBudgetPercent are how much of the
	// scratch disk the core's repo caches may take before the core evicts
	// idle ones (GITSTACK_STORAGE_CACHE_BUDGET): a size, or a percentage
	// of the scratch disk's size, which the core reads at start. Exactly
	// one is set once the settings are read; unset is
	// DefaultCacheBudgetPercent. The rest of the disk is room for the
	// integrity checks' rebuilds and compaction, which wait while the disk
	// has less than twice a repo's live packs free.
	CacheBudgetBytes   int64
	CacheBudgetPercent int
	// ConfigError says why the core cannot start: a storage setting the
	// server cannot use. It stops the server, and check-config fails. It
	// names variables, never their values.
	ConfigError string
	// Warning names the settings the server ignores, the crash drill
	// without dev auth; "" when there are none.
	Warning string
}

// ScratchFolder is the server's folder on its own disk:
// GITSTACK_STORAGE_SCRATCH, or <os.TempDir()>/gitstack-storage when it is
// unset.
func (c StorageConfig) ScratchFolder() string {
	if c.Scratch != "" {
		return c.Scratch
	}
	return filepath.Join(os.TempDir(), "gitstack-storage")
}

// CoreFolder is the storage core's folder, <ScratchFolder>/core: the
// repo caches, the hooks folder, the checks' rebuilds, an import's clone,
// the repo root's name space, the server's lease holder id (holder) and
// its instance lock (internal/server/instancelock). One serve runs over
// it at a time. Its disk is the one the server writes repos to, which
// the low-disk guard and the disk readings of server_health watch.
func (c StorageConfig) CoreFolder() string {
	return filepath.Join(c.ScratchFolder(), "core")
}

// DefaultCacheBudgetPercent is the core's cache budget when
// GITSTACK_STORAGE_CACHE_BUDGET is unset: half the scratch disk, which
// leaves the other half for the jobs that rebuild or rewrite a repo's
// packs, so a repo up to about a quarter of the disk can always be checked
// and compacted. MaxCacheBudgetPercent is the most the setting takes.
const (
	DefaultCacheBudgetPercent = 50
	MaxCacheBudgetPercent     = 90
)

// CacheBudget names the core's cache budget for logs and check-config:
// "20 GiB" or "50% of the scratch disk".
func (c StorageConfig) CacheBudget() string {
	if c.CacheBudgetBytes > 0 {
		return humanSize(c.CacheBudgetBytes)
	}
	return fmt.Sprintf("%d%% of the scratch disk", c.CacheBudgetPercent)
}

// RailwayCacheBudgetWarning is the warning for a core whose cache budget
// is a share of the scratch disk, for a server on Railway: there the
// scratch path is the container's overlay, whose reported size can be the
// host's disk rather than the container's allowance, so the share could
// be more than the container ever has and eviction would never start. ""
// with a size set, or with no budget read (a ConfigError). check-config and the core's start
// print it on Railway; neither refuses.
func (c StorageConfig) RailwayCacheBudgetWarning() string {
	if c.CacheBudgetBytes > 0 || c.CacheBudgetPercent == 0 {
		return ""
	}
	return fmt.Sprintf("GITSTACK_STORAGE_CACHE_BUDGET is %d%% of the scratch disk, but on Railway the scratch disk's reported size can be the host's, not the container's allowance, so the caches might never be evicted: set an explicit size (like 20GiB)", c.CacheBudgetPercent)
}

// RunningOnRailway reports whether the process runs on Railway: any of
// the variables Railway sets is set (getenv is os.Getenv).
func RunningOnRailway(getenv func(string) string) bool {
	for _, key := range []string{
		"RAILWAY_PROJECT_ID",
		"RAILWAY_ENVIRONMENT_ID",
		"RAILWAY_ENVIRONMENT_NAME",
		"RAILWAY_SERVICE_ID",
		"RAILWAY_DEPLOYMENT_ID",
		"RAILWAY_REPLICA_ID",
	} {
		if getenv(key) != "" {
			return true
		}
	}
	return false
}

// humanSize renders n bytes in the largest binary unit that keeps a whole
// number, the units GITSTACK_STORAGE_CACHE_BUDGET takes.
func humanSize(n int64) string {
	for _, u := range []struct {
		name string
		size int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if n%u.size == 0 {
			return fmt.Sprintf("%d %s", n/u.size, u.name)
		}
	}
	return fmt.Sprintf("%d bytes", n)
}

// PlanConfig controls SKU/plan enforcement. Enforce defaults false so the
// server ships the machinery inert; flip GITSTACK_PLAN_ENFORCE=true to turn
// the gates on.
type PlanConfig struct {
	Enforce bool
}

// LimitsConfig caps resource consumption on the shared data volume. All
// values are byte counts; zero means "no cap", which preserves the historic
// rely-on-the-reverse-proxy behavior (docs/operations/reverse-proxy.md) and
// leaves existing deploys unchanged until an operator opts in.
type LimitsConfig struct {
	// MaxPackBytes caps the request body of a single git push
	// (git-receive-pack). Enforced in the app, independent of any proxy
	// body-size limit: oversized pushes are refused up front when the
	// client sends a Content-Length, and cut off at the cap via git's own
	// receive.maxInputSize otherwise. 0 = unlimited
	// (GITSTACK_MAX_PACK_BYTES).
	MaxPackBytes int64
	// MaxRepoBytes caps a repository's on-disk size. A push into a repo
	// that is already at the cap is refused outright, and the remaining
	// budget tightens the per-push cap so a single push cannot blow
	// through the limit. GitHub imports are held to the same cap. 0 =
	// unlimited (GITSTACK_MAX_REPO_BYTES).
	MaxRepoBytes int64
	// MinFreeBytes is the low-water mark for free space on the data
	// volume (#198): when free space drops below it, the server degrades
	// to read-only and refuses pushes, review landing, and imports with a
	// clear message instead of letting git writes hit a full disk. Reads
	// (clone/fetch, the whole UI) keep working, and writes resume on
	// their own once space frees. Unlike the caps above this DEFAULTS ON
	// (512 MiB); GITSTACK_MIN_FREE_BYTES=0 disables the guard.
	MinFreeBytes int64
	// The lane caps bound what a contributor's lane may hold in a repo they do
	// not own. Unlike the caps above they DEFAULT ON; an explicit 0 turns one
	// off.
	//
	// LaneMaxBytes caps a contributor's unlanded lane storage per repo:
	// the disk usage reachable from their lane tips and not from any
	// branch, measured in pre-receive. Default 50 MiB
	// (GITSTACK_LANE_MAX_BYTES).
	LaneMaxBytes int64
	// LaneMaxPushBytes caps one push by a pusher without write (a lane
	// contributor); members keep the plan's pack cap. Default 10 MiB
	// (GITSTACK_LANE_MAX_PUSH_BYTES).
	LaneMaxPushBytes int64
	// LaneMaxStacks caps the lanes (stacks) one contributor may have in a
	// repo. Default 10 (GITSTACK_LANE_MAX_STACKS).
	LaneMaxStacks int
	// NewAccountDailyPushes and NewAccountDailyComments cap what an account
	// in its first seven days may do a day without write on the repo: lane
	// pushes and comments. Default 20 each
	// (GITSTACK_NEW_ACCOUNT_DAILY_PUSHES, GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS).
	NewAccountDailyPushes   int
	NewAccountDailyComments int
}

// TelemetryConfig controls the OpenTelemetry bootstrap (traces, HTTP metrics,
// and log fanout via OTLP). Enabled defaults false so shipping the code does
// not start exporting until an operator opts in. On the hosted service the
// exporters send to PostHog with PostHogConfig's key; a self-host, which has
// no PostHog key, sends to its own collector at Endpoint, with headers from
// OTEL_EXPORTER_OTLP_HEADERS (read by the OpenTelemetry SDK).
type TelemetryConfig struct {
	Enabled  bool
	Endpoint string  // GITSTACK_TELEMETRY_OTLP_ENDPOINT: with a PostHog key an OTLP host override (empty derives from PostHog.Host); without one the collector's http(s) URL
	Sample   float64 // trace head-sampling ratio; 0 is treated as 1.0
	LogLevel string  // GITSTACK_TELEMETRY_LOG_LEVEL: min level sent over OTLP logs (default warn)
}

// UpdateCheckConfig configures the latest-release poller (internal/server/release).
type UpdateCheckConfig struct {
	Disabled bool
	Interval time.Duration
	Repo     string
}

// PostHogConfig holds the PostHog project credentials. Host is the
// ingestion endpoint (PostHog Cloud US by default).
type PostHogConfig struct {
	APIKey string
	Host   string
	// ProjectURL is the project's browser base URL (e.g.
	// https://us.posthog.com/project/12345), used only to build operator
	// links on the admin overview. Distinct from Host, which is the
	// ingestion endpoint. Empty (the default) hides the links block,
	// following the same convention as the billing block
	// (GITSTACK_POSTHOG_PROJECT_URL).
	ProjectURL string
}

// EmailConfig holds outbound-email (Resend) settings. ResendAPIKey is a
// secret and must never be logged; From is the RFC 5322 sender, e.g.
// `GitStack <notifications@gitstack.sh>`. ReplyTo is the Reply-To every
// email carries, "" for none (replies go to From); it defaults to Support.
// Support is the help address emails name, "" for none.
type EmailConfig struct {
	ResendAPIKey string
	From         string
	ReplyTo      string
	Support      string
}

// TLSConfig names the PEM certificate and key the main HTTP listener serves
// (GITSTACK_TLS_CERT_FILE / GITSTACK_TLS_KEY_FILE). Both or neither: the
// runtime loader rejects one without the other.
type TLSConfig struct {
	CertFile string
	KeyFile  string
}

// Enabled reports whether the listener should serve TLS.
func (c TLSConfig) Enabled() bool { return c.CertFile != "" && c.KeyFile != "" }

// StripeConfig configures the Stripe billing integration. SecretKey and
// WebhookSecret are secrets and must never be logged. Billing is disabled
// end to end when SecretKey is empty.
type StripeConfig struct {
	SecretKey       string
	WebhookSecret   string
	PriceProMonthly string // Stripe price ID for Pro monthly ($12/seat/mo)
	PriceProAnnual  string // Stripe price ID for Pro annual ($10/seat/mo equivalent)
}

// GitHubOAuthConfig holds the GitHub OAuth app credentials.
type GitHubOAuthConfig struct {
	ClientID     string
	ClientSecret string
	CallbackURL  string
	// Mode is GITSTACK_GH_OAUTH_MODE: "" signs in with github.com, and
	// GitHubOAuthLocal with the sandbox's stand-in for GitHub
	// (githuboauth/fakegithub), whose own app replaces ClientID and
	// ClientSecret. Local needs GITSTACK_DEV_AUTH: the httpapi node and
	// check-config refuse it otherwise.
	Mode string
}

// CIConfig is the CI connectors' operator settings (ciFromEnv).
type CIConfig struct {
	// BuildkiteMode is GITSTACK_BUILDKITE_MODE: "" calls
	// api.buildkite.com, BuildkiteLocal the sandbox's stand-in
	// (connect/buildkite/fakebuildkite), served by the server itself.
	BuildkiteMode string
	// PollInterval is how often the builds still running are read again,
	// for webhook deliveries that never came.
	PollInterval time.Duration
	// WebhookAllowPrivate is GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE: webhook
	// integrations may deliver to private addresses (a self-host's own
	// network). WebhookAllowLoopback adds loopback, with dev login only.
	WebhookAllowPrivate, WebhookAllowLoopback bool
}

// BuildkiteLocal is the Buildkite mode of the sandbox's stand-in.
const BuildkiteLocal = "local"

// DefaultCIPollInterval is how often open builds are polled.
const DefaultCIPollInterval = 2 * time.Minute

// GitHubOAuthLocal is the GitHub sign-in mode of the sandbox's stand-in.
const GitHubOAuthLocal = "local"

// The app GITSTACK_GH_OAUTH_MODE=local signs in with. Any values work:
// the httpapi node gives the stand-in these as its app.
const (
	localGitHubClientID     = "gitstack-local"
	localGitHubClientSecret = "gitstack-local-secret"
)

// Local reports whether sign-in uses the sandbox's stand-in for GitHub.
func (g GitHubOAuthConfig) Local() bool { return g.Mode == GitHubOAuthLocal }

// OIDCConfig is the server's one OpenID Connect provider
// (docs/design/2026-11-01-sign-in.md, "Generic OIDC client"). An empty
// Issuer leaves OIDC sign-in off, which is every server that sets none of
// GITSTACK_OIDC_*.
type OIDCConfig struct {
	// Issuer is GITSTACK_OIDC_ISSUER: https, or http on this machine.
	Issuer string
	// ClientID and ClientSecret are GITSTACK_OIDC_CLIENT_ID and
	// GITSTACK_OIDC_CLIENT_SECRET, the client registered with the
	// provider for the redirect URI <public URL>/auth/oidc/callback.
	ClientID     string
	ClientSecret string
	// Name is GITSTACK_OIDC_NAME, the sign-in button's label; "" is the
	// issuer's host.
	Name string
	// Scopes is GITSTACK_OIDC_SCOPES, split on spaces and commas; empty is
	// openid email profile.
	Scopes []string
	// TrustEmails is GITSTACK_OIDC_TRUST_EMAILS: the provider's verified
	// email is stored for commit matching. Off by default; turn it on only
	// for a provider that verifies the addresses it vouches for.
	TrustEmails bool
}

// Enabled reports whether an OIDC provider is configured.
func (o OIDCConfig) Enabled() bool { return o.Issuer != "" }

// GitHubAppConfig holds the GitHub App credentials used for repository import
// and push-back. Mode is "github" for the real GitHub API and "local" for the
// sandbox/test provider that maps owner/repo to local bare repositories.
type GitHubAppConfig struct {
	Mode           string
	AppID          int64
	Slug           string
	ClientID       string
	ClientSecret   string
	PrivateKeyFile string
	PrivateKey     string
	WebhookSecret  string
	// WebhookSync processes inbound webhooks synchronously in the request
	// instead of enqueuing them for a background worker. Default off (async);
	// the async path decouples GitHub's ~10s webhook-delivery timeout from DB
	// and processing latency. Sync mode trades that decoupling for immediate
	// consistency (used by the binary-level integration tests).
	WebhookSync     bool
	SetupURL        string
	UserCallbackURL string
	APIBaseURL      string
	GitBaseURL      string
	LocalRepoRoot   string
}

// AuthConfig holds operator-tunable identity posture: signup mode,
// allowlist of GitHub logins, and the dev_auth escape hatch. DevAuth is
// declared in Phase D as a stub field so the boot validator can refuse
// to start with no auth configured; the actual /auth/dev/login route
// and CLI subcommand land in Phase E.
type AuthConfig struct {
	SignupMode string
	Allowlist  []string
	DevAuth    bool
	// Hosted (GITSTACK_HOSTED) is the hosted service. Its open mode admits
	// every method without an invite, as a self-host's does, until the user
	// cap; the hosted service chooses that on purpose, so it gets no
	// PasskeySignupWarning. Off by default.
	Hosted bool
	// PasskeySignup (GITSTACK_PASSKEY_SIGNUP) lets a new account sign up
	// with a passkey, admitted by the same gate as GitHub signups (the
	// mode, the cap, invites, and the throttle). On by
	// default on a self-host and off on the hosted service (hosted.go);
	// passkey sign-in and adding a passkey to an account need no setting.
	PasskeySignup bool
	// AdminGitHubIDs and AdminULIDs are the bootstrap-admin set
	// (GITSTACK_ADMIN_ACCOUNTS: github:<id> and user:<ulid> entries): the
	// users with these GitHub accounts or ULIDs are promoted to admin at
	// startup and on sign-in, so the first admin never requires database
	// access. Keyed by account, not handle: a handle freed by a deleted
	// account can be taken by someone else.
	AdminGitHubIDs []int64
	AdminULIDs     []string
	// SignupHourlyCap bounds account creation when SignupMode is "open"
	// (#201): a global token bucket admitting this many new accounts per
	// hour, with burst capacity of the same value. 0 disables the cap.
	// Modes other than "open" are unaffected — closed and allowlist
	// admissions are operator-bounded, and invite redemptions ride the
	// invite quota. Sourced from GITSTACK_SIGNUP_HOURLY_CAP (default 60).
	SignupHourlyCap int
	// SignupUserCap is the total-account capacity gate (#249): once the
	// server holds this many user accounts, signups the mode would
	// otherwise admit are refused and public surfaces swap their CTAs to
	// the waitlist. 0 disables the cap. Invites keep admitting past it,
	// like they bypass closed mode. Sourced from GITSTACK_SIGNUP_USER_CAP
	// (default 0).
	SignupUserCap int
}

// PasskeySignupWarning is why the passkey signup settings deserve a look,
// "" when they do not: passkey signup on, in open mode, without the hosted
// rule, lets anyone take a handle with no GitHub account and no invite.
// mode is the signup mode the server enforces (settings.Store.SignupMode),
// chosen in Admin > Server when fromAdmin, else by GITSTACK_SIGNUP_MODE.
// Boot logs it and check-config prints it; neither refuses.
func (a AuthConfig) PasskeySignupWarning(mode string, fromAdmin bool) string {
	if !a.PasskeySignup || a.Hosted || mode != "open" {
		return ""
	}
	open := "GITSTACK_SIGNUP_MODE=open"
	if fromAdmin {
		open = "sign-up set to Anyone in Admin > Server"
	}
	return "GITSTACK_PASSKEY_SIGNUP is on with " + open + " and without GITSTACK_HOSTED: anyone can create an account with a passkey, no invite needed"
}

// CommitConfig controls branch-visible commits that the server creates, such
// as initial repository commits, squash/merge landing commits, and server-side
// restacks.
//
// Attribution & verification on a GitHub mirror: a commit the server writes
// for a person (a squash land, authored by the review's author; a revert,
// by the reverting user) has that person as AUTHOR (users.CommitIdentity),
// and the Author identity here is used only for the server's own commits;
// the COMMITTER is always this config's Committer identity (a bot), and
// Signing (when enabled) signs the commit. For GitHub to render the commit "Verified", CommitterEmail must be a
// verified email on the GitHub account that owns the signing key
// (GITSTACK_SIGNING_KEY). So a verified, user-attributed land wants:
// GITSTACK_SERVER_COMMITTER_NAME/EMAIL = the bot, GITSTACK_SIGN_COMMITS=true,
// GITSTACK_SIGNING_KEY/_FORMAT/_PROGRAM set, and the public key registered on
// the bot's GitHub account.
type CommitConfig struct {
	AuthorName     string
	AuthorEmail    string
	CommitterName  string
	CommitterEmail string
	Signing        gitcmd.Signing
}

// Validate rejects an incoherent signing setup at startup rather than letting
// every land fail later. The server runs git with GIT_CONFIG_GLOBAL=/dev/null
// (no system/global config), so with signing enabled and no explicit key there
// is no default key to fall back on and `git commit-tree -S` would fail.
func (c CommitConfig) Validate() error {
	if c.Signing.Enabled && c.Signing.Key == "" {
		return fmt.Errorf("GITSTACK_SIGN_COMMITS is set but GITSTACK_SIGNING_KEY is empty: signed land commits would fail")
	}
	return nil
}
