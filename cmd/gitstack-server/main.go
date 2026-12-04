package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/grindlemire/graft"
	"github.com/urfave/cli/v3"

	gslogin "github.com/alethi-dev/gitstack/internal/gs/login"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/instancelock"
	"github.com/alethi-dev/gitstack/internal/server/nodes/serve"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// mintDeviceTokenAction is the inner body of the `dev mint-device-token`
// CLI subcommand. Refuses to run unless cfg.Auth.DevAuth == true; on
// success prints the plaintext token (followed by a single newline) to w.
// admin also makes the user a site admin, so a dev user needs no
// GITSTACK_ADMIN_ACCOUNTS entry. agent mints an agent's token
// (devices.Device.Agent), as gs login --agent does.
// Returns the exact spec error message on refusal so integration tests
// can match it verbatim.
func mintDeviceTokenAction(ctx context.Context, cfg *config.Config, handle, name string, admin, agent bool, email string, w io.Writer) error {
	if !cfg.Auth.DevAuth {
		return fmt.Errorf("dev mint-device-token requires GITSTACK_DEV_AUTH=true")
	}
	sqlDB, err := openAppDB(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	us := users.NewSQLiteStore(sqlDB)
	ds := devices.NewSQLiteStore(sqlDB)
	tok, _, err := devauth.MintDeviceToken(ctx, us, ds, handle, name, agent)
	if err != nil {
		return err
	}
	if admin || email != "" {
		u, found := us.ByHandle(ctx, handle)
		if !found {
			return fmt.Errorf("no user %q", handle)
		}
		if email != "" && users.NormalizeEmail(email) != u.Email {
			next := *u
			next.Email = users.NormalizeEmail(email)
			if err := us.Update(ctx, next); err != nil {
				return fmt.Errorf("update %s: %w", handle, err)
			}
		}
		if admin && !u.IsAdmin {
			yes := true
			if _, err := us.SetAccess(ctx, u.ULID, users.AccessChange{Admin: &yes}); err != nil {
				return fmt.Errorf("make %s a site admin: %w", handle, err)
			}
		}
	}
	if _, err := fmt.Fprintln(w, tok); err != nil {
		return err
	}
	return nil
}

// grantAction is the inner body of the `dev grant` CLI subcommand: give
// handle role on repo ("ns/name"), or remove their grant when role is
// "none". Refuses to run unless cfg.Auth.DevAuth == true.
func grantAction(ctx context.Context, cfg *config.Config, repo, handle, role string) error {
	if !cfg.Auth.DevAuth {
		return fmt.Errorf("dev grant requires GITSTACK_DEV_AUTH=true")
	}
	ns, name, ok := strings.Cut(repo, "/")
	if !ok {
		return fmt.Errorf("repo must be <ns>/<name>, got %q", repo)
	}
	sqlDB, err := openAppDB(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	u, found := users.NewSQLiteStore(sqlDB).ByHandle(ctx, handle)
	if !found {
		return fmt.Errorf("no user %q", handle)
	}
	repos := registry.NewSQLiteStore(sqlDB)
	if role == "none" {
		_, err := repos.RemoveGrant(ctx, ns, name, u.ULID)
		return err
	}
	return repos.SetGrant(ctx, ns, name, u.ULID, registry.Role(role), "")
}

// repoPathAction prints the bare folder of the repo registered as repo
// ("ns/name"): dev tooling (the sandbox seed) writes into it directly.
func repoPathAction(ctx context.Context, cfg *config.Config, repo string, w io.Writer) error {
	if !cfg.Auth.DevAuth {
		return fmt.Errorf("dev repo-path requires GITSTACK_DEV_AUTH=true")
	}
	ns, name, ok := strings.Cut(repo, "/")
	if !ok {
		return fmt.Errorf("repo must be <ns>/<name>, got %q", repo)
	}
	sqlDB, err := openAppDB(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	rec, found := registry.NewSQLiteStore(sqlDB).Get(ctx, ns, name)
	if !found {
		return fmt.Errorf("no repo %q", repo)
	}
	p, err := local.RepoDir(cfg.RepoRoot, rec.RepoID())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, p)
	return err
}

func main() {
	log.Init()
	if err := newCommand().Run(context.Background(), os.Args); err != nil {
		log.Error("gitstack-server", "err", err)
		os.Exit(1)
	}
}

// newCommand is gitstack-server's command tree.
func newCommand() *cli.Command {
	return &cli.Command{
		Name:  "gitstack-server",
		Usage: "GitStack server",
		Commands: []*cli.Command{
			{
				Name:   "serve",
				Usage:  "Run the HTTP server",
				Action: serveAction,
			},
			checkConfigCommand(),
			reviewsCommand(),
			storageCommand(),
			adminCommand(),
			settingsCommand(),
			policyEvalCommand(),
			{
				Name:  "hook",
				Usage: "internal: forward git pre/post-receive hooks to the server",
				Commands: []*cli.Command{
					{Name: "pre-receive", Action: hookActionFor("pre-receive")},
					{Name: "post-receive", Action: hookActionFor("post-receive")},
				},
			},
			{
				Name:  "dev",
				Usage: "Local-dev / integration auth helpers (require GITSTACK_DEV_AUTH=true)",
				Commands: []*cli.Command{
					{
						Name:  "mint-device-token",
						Usage: "Mint a CLI device token for a handle; print to stdout",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "handle", Required: true, Usage: "user handle (lowercase, alphanumeric+hyphen)"},
							&cli.StringFlag{Name: "name", Required: true, Usage: "device name (e.g. joel-mbp, ci-runner-3)"},
							&cli.BoolFlag{Name: "admin", Usage: "also make the user a site admin"},
							&cli.BoolFlag{Name: "agent", Usage: "mint an agent token, as gs login --agent does"},
							&cli.StringFlag{Name: "email", Usage: "also set the user's account email (their commits count as theirs)"},
						},
						Action: func(ctx context.Context, c *cli.Command) error {
							rt, err := config.LoadRuntime()
							if err != nil {
								return err
							}
							return mintDeviceTokenAction(ctx, rt.Config, c.String("handle"), c.String("name"), c.Bool("admin"), c.Bool("agent"), c.String("email"), os.Stdout)
						},
					},
					{
						Name:  "grant",
						Usage: "Give a user a role on a repo, or remove it with --role none",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "repo", Required: true, Usage: "<ns>/<name>"},
							&cli.StringFlag{Name: "handle", Required: true, Usage: "user handle"},
							&cli.StringFlag{Name: "role", Required: true, Usage: "owner, write, read, or none"},
						},
						Action: func(ctx context.Context, c *cli.Command) error {
							rt, err := config.LoadRuntime()
							if err != nil {
								return err
							}
							return grantAction(ctx, rt.Config, c.String("repo"), c.String("handle"), c.String("role"))
						},
					},
					{
						Name:  "repo-path",
						Usage: "Print where a repo's bare folder lives (repos are placed by stable id)",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "repo", Required: true, Usage: "<ns>/<name>"},
						},
						Action: func(ctx context.Context, c *cli.Command) error {
							rt, err := config.LoadRuntime()
							if err != nil {
								return err
							}
							return repoPathAction(ctx, rt.Config, c.String("repo"), os.Stdout)
						},
					},
					{
						Name:  "persist-gs-creds",
						Usage: "Persist {server, token} into the local gs client config; sandbox/integration-suite replacement for the deleted `gs login --token` paste path",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "server", Required: true, Usage: "gitstack server URL (e.g. http://127.0.0.1:18481)"},
							&cli.StringFlag{Name: "token", Required: true, Usage: "device token plaintext (e.g. from `dev mint-device-token`)"},
							&cli.StringFlag{Name: "profile", Usage: "named gs auth profile to write (~/.config/gs/profiles/<name>); empty targets the default profile"},
							&cli.StringFlag{Name: "handle", Usage: "account handle to record in the profile config"},
							&cli.BoolFlag{Name: "skip-git-config", Usage: "do not install credential.<server>.helper git config entries"},
							&cli.StringFlag{Name: "ca-file", Usage: "PEM CA file the profile trusts for the server (ca_file; the sandbox passes mkcert's root CA); empty clears it"},
						},
						Action: func(ctx context.Context, c *cli.Command) error {
							rt, err := config.LoadRuntime()
							if err != nil {
								return err
							}
							if !rt.Config.Auth.DevAuth {
								return fmt.Errorf("dev persist-gs-creds requires GITSTACK_DEV_AUTH=true")
							}
							home, err := os.UserHomeDir()
							if err != nil {
								return err
							}
							if err := gslogin.PersistProfileAt(home, c.String("profile"), c.String("server"), c.String("token"), c.String("handle"), c.Bool("skip-git-config")); err != nil {
								return err
							}
							return gslogin.SetProfileCAFile(home, c.String("profile"), c.String("ca-file"))
						},
					},
				},
			},
		},
	}
}

func serveAction(ctx context.Context, _ *cli.Command) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	rt, err := config.LoadRuntime()
	if err != nil {
		return fmt.Errorf("runtime config: %w", err)
	}
	cfg := rt.Config
	// Before any node wraps the logger (telemetry, analytics), so they
	// wrap the one at the chosen level.
	log.Init(log.WithLevel(cfg.LogLevel))
	maintenance, err := maintenanceMode()
	if err != nil {
		return err
	}
	if maintenance {
		return serveMaintenance(ctx, cfg)
	}
	// One serve per storage core folder: take the exclusive instance lock
	// on it before touching the database, so a second server on this
	// machine with the same GITSTACK_STORAGE_SCRATCH fails fast instead of
	// sharing the repo caches and the lease holder id kept there. Held for
	// the process lifetime; the kernel releases it on any exit, so a crash
	// never wedges the next startup. LoadRuntime made the folder.
	lock, err := instancelock.Acquire(cfg.Storage.CoreFolder())
	if err != nil {
		return err
	}
	defer func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			log.Warn("release instance lock", "err", releaseErr)
		}
	}()
	signIn := serverSignInMethods(ctx, cfg, rt.Token)
	if err := requireAuthConfigured(cfg, signIn); err != nil {
		return err
	}
	log.Info("sign-in methods", "methods", strings.Join(signIn.Names, ", "))
	if w := signInWarning(cfg, signIn); w != "" {
		log.Warn(w)
	}
	if err := enforceDevAuthBoundaries(cfg); err != nil {
		return err
	}
	if err := checkTLSKeyPair(cfg.TLS); err != nil {
		return err
	}
	// Before anything serves: every client IP and HTTPS check reads it.
	clientip.Use(cfg.TrustedProxies)
	if w := cfg.TrustedProxies.Warning(); w != "" {
		log.Warn(w)
	}
	if n := cfg.TrustedProxies.OriginSecret().Values(); n > 0 {
		log.Info("Cloudflare origin secret set: Cf-Connecting-Ip is read only from requests that carry it", "values", n)
	}
	if cfg.MinClientWarning != "" {
		log.Warn(cfg.MinClientWarning)
	}
	for _, w := range cfg.HostedWarnings {
		log.Warn(w)
	}

	// Before any node runs: boot work may judge reviews.
	if err := usePolicyEvaluator(); err != nil {
		return err
	}
	out, _, err := graft.ExecuteFor[serve.Output](ctx)
	if err != nil {
		return fmt.Errorf("wire server: %w", err)
	}
	// The hook socket is served before the ready gate opens: boot work
	// behind the gate (the demo seed, land recovery, import recovery)
	// runs git whose reference-transaction hook calls this server, the
	// storage core's commit step. Served after the gate, each of those
	// calls waited for a socket nobody answered, and the boot ran into
	// readyWait. The
	// push hooks behind it wait for the gate themselves (hooksocketnode).
	errCh := make(chan error, 2)
	go func() {
		log.Info("hook socket listening", "socket", out.HooksLn.Addr())
		if err := out.Hooks.Serve(out.HooksLn); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	waitForReady(ctx, out, cfg.RepoRoot)

	httpLn, err := net.Listen("tcp", out.HTTP.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	go func() {
		log.Info("listening", "addr", out.HTTP.Addr, "tls", cfg.TLS.Enabled())
		if err := serveHTTP(out.HTTP, httpLn, cfg.TLS); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		return fmt.Errorf("listen: %w", err)
	}
	log.Info("shutting down")
	drainGit(out.API)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdownErr := shutdownServers(shutdownCtx, out.HTTP, out.Hooks)
	drainMirror(out.Mirror)
	// Close the app database's pools last: the mirror drain records its
	// outcomes in it.
	if out.Read != nil {
		if closeErr := out.Read.Close(); closeErr != nil {
			log.Warn("close read database", "err", closeErr)
		}
	}
	if out.DB != nil {
		if closeErr := out.DB.Close(); closeErr != nil {
			log.Warn("close database", "err", closeErr)
		}
	}
	return shutdownErr
}

// openAppDB opens the app database (GITSTACK_DATABASE_URL) and migrates
// it, for the subcommands that use it once and exit.
func openAppDB(ctx context.Context, cfg *config.Config) (*sql.DB, error) {
	if cfg.AppDB.ConfigError != "" {
		return nil, errors.New(cfg.AppDB.ConfigError)
	}
	return db.Open(ctx, cfg.AppDB.DatabaseURL, db.Options{AppName: db.AppNameCLI})
}

// gitDrainGrace bounds how long shutdown waits for in-flight git subprocesses
// (pushes and fetches) to finish before the HTTP shutdown kills them. A
// normal push completes in seconds and a large stack in about a minute;
// local.SubprocessTimeout (10 minutes) is far more than a deploy can wait. The
// platform's drain window (RAILWAY_DEPLOYMENT_DRAINING_SECONDS on Railway,
// terminationGracePeriodSeconds on Kubernetes) must exceed this plus the
// five-second HTTP shutdown, or SIGKILL arrives first and the wait buys
// nothing; docs/operations/production.md states the requirement.
const gitDrainGrace = 120 * time.Second

// drainGit is the first step of shutdown: stop admitting new git requests
// (they get 503 plus Retry-After, which gs retries) and end the event
// streams, so browsers reconnect to the new server, then wait for the ones
// already running to exit, bounded by gitDrainGrace. A push killed mid-flight
// is the trigger of issue #263; letting it finish is what makes a deploy safe
// for whoever is pushing at that moment. Anything still running when the
// grace expires is named in the log before the HTTP shutdown kills it.
func drainGit(api *httpapi.Server) {
	if api == nil {
		return
	}
	api.BeginDrain()
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), gitDrainGrace)
	defer cancel()
	remaining := api.DrainGit(ctx)
	if len(remaining) == 0 {
		log.Info("git drain complete", "ms", time.Since(started).Milliseconds())
		return
	}
	for _, p := range remaining {
		log.Warn("git drain grace expired; killing in-flight git subprocess",
			"service", p.Service, "repo", p.Repo, "principal", p.Principal,
			"running_ms", time.Since(p.Started).Milliseconds(), "grace", gitDrainGrace)
	}
}

// mirrorDrainGrace bounds how long shutdown waits for queued GitHub mirror
// pushes once the servers have stopped. A push takes seconds. Added to
// gitDrainGrace and the two five-second steps, it keeps the whole shutdown
// inside the 150-second drain window docs/operations/production.md requires.
const mirrorDrainGrace = 15 * time.Second

// drainMirror runs after both servers have stopped, so nothing can queue
// another mirror push. It lets the pushes a land or push just queued reach
// GitHub and record their outcome before the database closes. A push cut off
// by the exit records nothing, and only recorded failures are retried, so
// GitHub would stay behind until the branch next moves.
func drainMirror(m *githubapp.Mirror) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), mirrorDrainGrace)
	defer cancel()
	if m.WaitIdle(ctx) {
		log.Info("mirror drain complete", "ms", time.Since(started).Milliseconds())
		return
	}
	log.Warn("mirror drain grace expired; abandoning GitHub mirror pushes",
		"pending", m.Depth(), "grace", mirrorDrainGrace)
}

// readyWait bounds how long serve waits for the ready gate before it
// listens anyway, for a boot step that hangs without failing. A healthy
// boot listens once the gate is open, as before the gate (the demo seed can
// take seconds). A step that fails, such as a database that does not
// answer, makes serve listen at once: the health check answers and every
// other request gets a 503 while the gate retries.
const readyWait = 2 * time.Minute

// waitForReady adds serve's own boot work to the ready gate, holds every
// request behind it, starts it, and waits for it to open, for a step to
// fail, or readyWait.
//
// The database steps come first (the db node added its setup). Then the
// repos and accounts in a namespace the server now reserves are logged
// (logReservedNamespaces), which never holds the gate. Last, the land
// journals a crash left pending are recovered before the first request.
// The gate reruns a failed step, and each is idempotent.
func waitForReady(ctx context.Context, out serve.Output, repoRoot string) {
	gate := out.Gate
	gate.Boot("reserved namespace audit", func(ctx context.Context) error {
		logReservedNamespaces(ctx, out.API)
		return nil
	})
	gate.Boot("land journals", func(ctx context.Context) error {
		// Best-effort; per-repo failures are logged.
		reconcileAllRepos(ctx, registry.NewSQLiteStore(out.DB), repoRoot)
		return nil
	})
	out.HTTP.Handler = gate.Wrap(out.HTTP.Handler)
	go gate.Run(ctx)
	timer := time.NewTimer(readyWait)
	defer timer.Stop()
	select {
	case <-gate.Done():
	case <-ctx.Done():
	case <-gate.Failed():
		st := gate.Status()
		log.Warn("the app database is not ready: listening, and answering 503 until it is",
			"step", st.WaitingOn, "err", st.Err)
	case <-timer.C:
		st := gate.Status()
		log.Warn("the app database is not ready yet: listening, and answering 503 until it is",
			"step", st.WaitingOn, "err", st.Err)
	}
}

// reconcileAllRepos asks the git side to finish or discard any land
// journals left pending across every registered repo at startup, so a land
// interrupted by a crash is recovered before serving begins. Best-effort:
// per-repo failures are logged, not fatal.
func reconcileAllRepos(ctx context.Context, reg registry.Store, repoRoot string) {
	all := reg.List(ctx)
	ids := make([]gitserver.RepoID, 0, len(all))
	for _, rec := range all {
		ids = append(ids, rec.RepoID())
	}
	local.RecoverLandsAtStartup(ctx, repoRoot, ids)
}

func shutdownServers(ctx context.Context, servers ...*http.Server) error {
	errCh := make(chan error, len(servers))
	for i, srv := range servers {
		name := "http"
		if i == 1 {
			name = "hooks"
		}
		go func(name string, srv *http.Server) {
			errCh <- shutdownServer(ctx, name, srv)
		}(name, srv)
	}
	var err error
	for range servers {
		err = errors.Join(err, <-errCh)
	}
	return err
}

func shutdownServer(ctx context.Context, name string, srv *http.Server) error {
	if srv == nil {
		return nil
	}
	started := time.Now()
	err := srv.Shutdown(ctx)
	if err == nil {
		log.Info("shutdown complete", "server", name, "ms", time.Since(started).Milliseconds())
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		log.Warn("graceful shutdown timed out; forcing close",
			"server", name,
			"err", err,
			"ms", time.Since(started).Milliseconds(),
		)
		if closeErr := srv.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			return fmt.Errorf("%s force close: %w", name, closeErr)
		}
		return nil
	}
	return fmt.Errorf("%s shutdown: %w", name, err)
}

func hookActionFor(kind string) cli.ActionFunc {
	return func(ctx context.Context, _ *cli.Command) error {
		code := hookcli.Run(ctx, hookcli.WithKind(kind))
		if code != 0 {
			os.Exit(code)
		}
		return nil
	}
}

// enforceDevAuthBoundaries protects against accidentally running with
// GITSTACK_DEV_AUTH=true anywhere but a developer's machine: on Railway,
// at a public URL that is not loopback, or on a listen address other
// machines can reach (the default, 0.0.0.0:<port>, is one). Dev login
// signs anyone in as anyone, and readers of the public source know it.
// Returns an error if the combination is unsafe; emits a WARN banner when
// dev_auth is enabled in any other shape.
func enforceDevAuthBoundaries(cfg *config.Config) error {
	return devAuthBoundary(cfg, runningOnRailway())
}

// devAuthBoundary is enforceDevAuthBoundaries for a server that is on
// Railway or not.
func devAuthBoundary(cfg *config.Config, onRailway bool) error {
	if !cfg.Auth.DevAuth {
		return nil
	}
	if onRailway {
		return fmt.Errorf("refusing to start: GITSTACK_DEV_AUTH=true is not allowed on Railway")
	}
	if !loopbackURL(cfg.PublicURL) {
		return fmt.Errorf("refusing to start: GITSTACK_DEV_AUTH=true needs GITSTACK_PUBLIC_URL on this machine (localhost or a loopback address), not %s: dev login signs anyone in as anyone", cfg.PublicURL)
	}
	if !loopbackListen(cfg.Listen) {
		return fmt.Errorf("refusing to start: GITSTACK_DEV_AUTH=true needs GITSTACK_LISTEN on a loopback address (such as 127.0.0.1:8080), not %q: dev login signs anyone in as anyone, and this address takes connections from other machines", cfg.Listen)
	}
	log.Warn("GITSTACK_DEV_AUTH is enabled; anyone can mint sessions via POST /auth/dev/login. Never run this in production.")
	return nil
}

// loopbackListen reports whether the listen address listen (host:port)
// takes connections only from this machine: localhost or a loopback
// address. An empty host, or 0.0.0.0 or ::, listens on every interface.
func loopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackURL reports whether u is on this machine: localhost (or a
// .localhost name) or a loopback address.
func loopbackURL(u string) bool {
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkTLSKeyPair fails startup early, with the env var names in the
// message, when GITSTACK_TLS_CERT_FILE/GITSTACK_TLS_KEY_FILE are set but do
// not load as a key pair. Without it the same error would surface only from
// the listener goroutine after the whole server had been wired.
func checkTLSKeyPair(cfg config.TLSConfig) error {
	if !cfg.Enabled() {
		return nil
	}
	if _, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile); err != nil {
		return fmt.Errorf("GITSTACK_TLS_CERT_FILE/GITSTACK_TLS_KEY_FILE: %w", err)
	}
	return nil
}

// serveHTTP runs the main listener: plain HTTP by default, since production
// sits behind a TLS-terminating proxy, or TLS from the configured key pair.
// Over TLS, net/http negotiates HTTP/2 through ALPN on its own; that relies
// on the server leaving TLSNextProto nil (a non-nil empty map would disable
// it), which the httpapi node does. The hook socket never serves TLS.
func serveHTTP(srv *http.Server, ln net.Listener, cfg config.TLSConfig) error {
	if cfg.Enabled() {
		return srv.ServeTLS(ln, cfg.CertFile, cfg.KeyFile)
	}
	return srv.Serve(ln)
}

func runningOnRailway() bool { return config.RunningOnRailway(os.Getenv) }

// logReservedNamespaces logs an error naming every repo and account in a
// namespace the server now keeps for its own routes (/auth, /hooks, /setup,
// /og, ...): rows from before the name was reserved. The server serves
// everything else; those repos and accounts answer 404 on the web and over
// git (registry.IsReservedNamespace) until they are renamed, and Admin >
// Overview names them too. A rename is the row alone: a repo's folder is
// placed by its stable id and never moves.
func logReservedNamespaces(ctx context.Context, api *httpapi.Server) {
	if api == nil {
		return
	}
	held := api.ReservedNamespaceHolders(ctx)
	if len(held) == 0 {
		return
	}
	log.ErrorContext(ctx, "repos or accounts use a namespace the server keeps for its own routes: their web pages and git URLs answer 404 until they are renamed (edit the namespace of their repos rows, or the account's handle); the rest of the server is unaffected",
		"count", len(held), "names", strings.Join(held, ", "))
}
