package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grindlemire/graft"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	gsui "github.com/alethi-dev/gitstack/cmd/gs/ui"
	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/confignode"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/login"
	"github.com/alethi-dev/gitstack/internal/gs/policycheck"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/serverfloor"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/gs/skill"
	"github.com/alethi-dev/gitstack/internal/gs/stack"
	"github.com/alethi-dev/gitstack/internal/gs/syncop"
	"github.com/alethi-dev/gitstack/internal/gs/update"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
)

func main() {
	// The child a policy.star runs in (policycheck.UseChildProcess): it
	// does nothing else, before any of gs's own start-up.
	if len(os.Args) == 2 && os.Args[1] == policycheck.EvalArg {
		os.Exit(policyscript.EvalMain(os.Stdin, os.Stdout))
	}
	log.Init()
	config.SetProfileOverride(profileFromArgs(os.Args[1:]))
	upgradeCredentialHelper()
	freezeProfileEnv()
	// API calls that name a stack by branch ask the clone whether the
	// branch is a contributor's lane (lane.Key).
	if wd, err := os.Getwd(); err == nil {
		lane.SetWorkdir(wd)
	}
	cmd := newCommand()
	err := cmd.Run(context.Background(), os.Args)
	// Remember the versions the servers answered with, for the next
	// command's floor check (requireServer).
	gshttp.RecordObserved(serverstate.DefaultPath(), time.Now())
	emitUpdateNudge()
	refreshInstalledSkill()
	var status exitStatus
	if errors.As(err, &status) {
		os.Exit(int(status))
	}
	if err != nil {
		reportError(os.Stderr, err, wantJSONOutput())
		os.Exit(1)
	}
}

// upgradeCredentialHelper replaces a git credential helper an older gs
// installed (see login.UpgradeHelperScript) before this command runs any
// git, so a machine that signed in with an older gs stops answering git for
// servers other than the profile's without signing in again. Best-effort:
// a failure is reported and the command goes on.
func upgradeCredentialHelper() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	changed, err := login.UpgradeHelperScript(home)
	quiet := argsRequestMachineOutput() || !term.IsTerminal(int(os.Stderr.Fd()))
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: could not update the gs git credential helper: %s\n", render.Safe(err.Error()))
	case changed && !quiet:
		fmt.Fprintln(os.Stderr, "gs: updated the git credential helper; it now answers git only for the server of the profile it signs in with")
	}
}

// emitUpdateNudge prints the soft "update available" line to stderr when the
// running binary is behind the server-advertised latest release. Best-effort:
// suppressed for machine output and non-TTY, and it never fails the command.
func emitUpdateNudge() {
	// gs update says what it did; the process still has the old version.
	if len(os.Args) > 1 && os.Args[1] == "update" {
		return
	}
	quiet := resolvedOutput.JSON || resolvedOutput.Plain || argsRequestMachineOutput() || !term.IsTerminal(int(os.Stderr.Fd()))
	raw := ""
	// The nudge preference is machine-global (like update-state.json), not
	// per-profile: read the top-level config, never the active profile's.
	if dir, err := config.Dir(); err == nil {
		if cfg, err := config.LoadFrom(dir); err == nil && cfg.Update != nil {
			raw = cfg.Update.Nudge
		}
	}
	// The release named is the one the active profile's server advertised.
	server := ""
	if cfg, err := config.Load(); err == nil {
		server = cfg.Server
	}
	update.MaybeNudge(os.Stderr, buildinfo.Version, server, gshttp.ObservedLatest(server), quiet, update.ParseNudge(raw))
}

// refreshInstalledSkill keeps an installed agent skill in step with this
// binary (see skill.MaybeRefresh). Like the update nudge it reads only the
// machine-global config; `[skill] auto_refresh = false` turns rewriting into
// a reminder. Skipped for `gs skill ...`, which manages the file itself, and
// when GS_SKILL_REFRESH=off: harnesses that run gs (mage sandbox) set it so
// they never touch the developer's installed skill.
func refreshInstalledSkill() {
	// gs update leaves the refresh to the new binary's next run.
	if len(os.Args) > 1 && (os.Args[1] == "skill" || os.Args[1] == "update") {
		return
	}
	if os.Getenv(skill.EnvRefresh) == "off" {
		return
	}
	dir, err := config.Dir()
	if err != nil {
		return
	}
	auto := true
	if cfg, err := config.LoadFrom(dir); err == nil && cfg.Skill != nil && cfg.Skill.AutoRefresh != nil {
		auto = *cfg.Skill.AutoRefresh
	}
	defaultPath := ""
	if home, err := os.UserHomeDir(); err == nil {
		defaultPath = filepath.Join(home, ".claude", "skills", skill.Name, "SKILL.md")
	}
	skill.MaybeRefresh(os.Stderr, skill.RefreshOptions{
		Version:     buildinfo.Version,
		StatePath:   filepath.Join(dir, skill.StateFile),
		DefaultPath: defaultPath,
		AutoRefresh: auto,
		Quiet:       resolvedOutput.JSON || resolvedOutput.Plain || argsRequestMachineOutput() || !term.IsTerminal(int(os.Stderr.Fd())),
	})
}

// argsRequestMachineOutput reports whether the invocation asked for machine
// output via a global flag, independent of where in the command tree it was
// parsed (urfave/cli v3 does not surface a subcommand-position persistent flag
// on the root command after Run). Scans the raw args as a reliable fallback to
// the renderOptions side-effect capture.
func argsRequestMachineOutput() bool {
	for _, a := range os.Args[1:] {
		switch a {
		case "--json", "-json", "--plain", "-plain":
			return true
		}
	}
	return false
}

// profileFromArgs extracts the --profile flag value from the raw args,
// wherever in the command tree it appears. Same rationale as
// argsRequestMachineOutput: --profile is a persistent flag, and urfave/cli
// v3 does not surface a subcommand-position persistent flag before the
// subcommand's action runs — but profile resolution must happen inside
// config.Load, which graft may invoke before any action reads flags.
//
// The scan mirrors urfave semantics where a raw scan cheaply can: the last
// match wins for a repeated flag, a bare "--" ends the scan, and a captured
// value beginning with "-" is discarded (ValidateProfileName requires a
// leading alphanumeric, so a dash-prefixed "value" is always a misparse of
// a neighboring flag). Residual imprecision: a flag VALUE that itself
// equals "--profile" (e.g. `-m "--profile" work`) still captures the
// trailing token — pre-parse scanning cannot know per-subcommand flag
// arity. When that token does not name an existing profile, resolution
// fails loudly, naming the value and its source.
func profileFromArgs(args []string) string {
	found := ""
	for i, a := range args {
		switch {
		case a == "--":
			return found
		case a == "--profile" || a == "-profile":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				found = args[i+1]
			}
		case strings.HasPrefix(a, "--profile="):
			found = strings.TrimPrefix(a, "--profile=")
		case strings.HasPrefix(a, "-profile="):
			found = strings.TrimPrefix(a, "-profile=")
		}
	}
	return found
}

// freezeProfileEnv resolves the invocation's profile once and exports it as
// GS_PROFILE so every subprocess — in particular git, and through it the
// gs credential helper — acts as the same identity this gs process
// resolved. Without the export, a --profile flag or repo pin would steer
// the HTTP API while `git push` still authenticated as the default
// profile. It then applies the resolved config's transport settings to
// this process and its git (applyTransportConfig). Best-effort: resolution
// errors are ignored here and surface with full context from config.Load
// inside the command that needs config.
func freezeProfileEnv() {
	wd, err := os.Getwd()
	if err != nil {
		return
	}
	if p, err := config.ResolveProfile(wd); err == nil {
		// Pin the resolution for the rest of this process so the source
		// attribution below stays truthful after the env export.
		config.FreezeProfile(p)
		exportProfileEnv(p)
	}
	applyTransportConfig()
}

// exportProfileEnv sets GS_PROFILE for subprocesses to the resolved profile.
func exportProfileEnv(p config.ResolvedProfile) {
	// The helper's no-GS_PROFILE fallback IS the default profile, so
	// exporting "default" would only make plain invocations look
	// env-selected in whoami/auth list.
	if p.Name == config.DefaultProfileName {
		// Do not let a stale (or invalid) inherited GS_PROFILE leak to
		// subprocesses when this invocation resolved to the default identity.
		if os.Getenv(config.ProfileEnv) != "" {
			_ = os.Setenv(config.ProfileEnv, config.DefaultProfileName)
		}
		return
	}
	_ = os.Setenv(config.ProfileEnv, p.Name)
}

// useCAFile is gshttp.UseCAFile; a var so tests can observe the call
// without swapping the process-wide client under other tests.
var useCAFile = gshttp.UseCAFile

// applyTransportConfig applies the resolved config to the HTTP client and
// to git.
//
// A ca_file (set by `mage sandbox up` on an https dev sandbox's profiles)
// makes the API client verify the server against that file alone, in pure
// Go, and gives git http.<server>/.sslCAInfo for the server's URL through
// GIT_CONFIG_*, so neither asks the macOS trust service. That service is
// unreachable inside agent sandboxes, and asking it there pops a keychain
// dialog. Profiles without ca_file keep the default client.
//
// With GS_TOKEN set, git gets a credential helper for the server's URL that
// answers with $GS_TOKEN, after an empty value that drops every helper the
// git config lists for that URL. Command-line config (GIT_CONFIG_*) is read
// last, so this wins over the gs helper a login installed, and it needs no
// change to that helper script.
//
// With a token (the profile's, or GS_TOKEN), git also sends it on its first
// request to the server (applyGitAuthHeader), so it skips the 401 it would
// otherwise get before asking the helper. The token stays in the
// environment, never in an argument or a written config file; every process
// gs or its git starts can read it there, as they can read ~/.config/gs. A
// config error is ignored here; config.Load reports it with context.
func applyTransportConfig() {
	cfg, err := config.Load()
	if err != nil {
		return
	}
	server := strings.TrimRight(cfg.Server, "/")
	if cfg.CAFile != "" {
		useCAFile(cfg.CAFile)
		if server != "" {
			appendGitConfigEnv("http."+server+"/.sslCAInfo", cfg.CAFile)
		}
	}
	if config.TokenFromEnv() && server != "" {
		key := "credential." + server + ".helper"
		appendGitConfigEnv(key, "")
		appendGitConfigEnv(key, envTokenHelper)
	}
	applyGitAuthHeader(server, cfg.Token)
}

// applyGitAuthHeader has git send token on its first request to server, as
// the Basic credentials gs's credential helper would answer with after a
// 401 (username gs, the same profile's token), so a push, fetch or clone
// skips that round trip. The token is the one config.Load read, from the
// profile's config.toml (or GS_TOKEN); the helper reads the profile's token
// file, which every login writes with the same value.
//
// The header is http.<server>/.extraHeader, so git adds it only for a
// remote under server's URL. git adds such a header to every request of
// that remote, and with followRedirects at its default ("initial") a
// redirect on the first request moves the remote's later requests to the
// redirect's host, header and all. So the same scope sets followRedirects
// to false: git refuses any redirect from server, and the token goes to
// server alone. GitStack never redirects git's requests.
//
// A gs run under another gs (from a hook, or a command gs ran) inherits the
// parent's entries. extraHeader adds up, so the parent's header for server
// would go out beside this one, and the server reads the first. So this
// drops inherited entries for these two keys first, whether or not it has
// a token to send.
//
// git before 2.31 does not read GIT_CONFIG_COUNT and keeps today's 401 and
// helper. A rejected token fails with git's "Authentication failed", as
// today, after one retry: git answers the 401 by asking the helper, but the
// retry resends this header, which overrides what the helper answered.
func applyGitAuthHeader(server, token string) {
	if server == "" {
		return
	}
	headerKey := "http." + server + "/.extraHeader"
	redirectsKey := "http." + server + "/.followRedirects"
	dropGitConfigEnv(headerKey, redirectsKey)
	if token == "" {
		return
	}
	creds := base64.StdEncoding.EncodeToString([]byte(gitCredentialUser + ":" + token))
	appendGitConfigEnv(headerKey, "Authorization: Basic "+creds)
	appendGitConfigEnv(redirectsKey, "false")
}

// gitCredentialUser is the username gs's credential helpers answer with;
// the server reads only the password.
const gitCredentialUser = "gs"

// envTokenHelper is the git credential helper gs installs, per invocation,
// for GS_TOKEN: it prints the variable git inherited from gs.
const envTokenHelper = `!f() { [ "$1" = get ] || return 0; echo username=gs; printf 'password=%s\n' "$GS_TOKEN"; }; f`

// appendGitConfigEnv adds one key=value to the GIT_CONFIG_COUNT/KEY/VALUE
// environment git reads as command-line config, after any entries the
// caller's environment already carries.
func appendGitConfigEnv(key, value string) {
	n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil || n < 0 {
		n = 0
	}
	_ = os.Setenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", n), key)
	_ = os.Setenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", n), value)
	_ = os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(n+1))
}

// dropGitConfigEnv removes every GIT_CONFIG_KEY/VALUE entry whose key is
// one of keys (compared without case, as git compares the URL's scheme and
// host) and renumbers the rest, keeping their order.
func dropGitConfigEnv(keys ...string) {
	n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil || n <= 0 {
		return
	}
	type entry struct{ key, value string }
	kept := make([]entry, 0, n)
	for i := range n {
		k := os.Getenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i))
		if !slices.ContainsFunc(keys, func(drop string) bool { return strings.EqualFold(k, drop) }) {
			kept = append(kept, entry{k, os.Getenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))})
		}
	}
	if len(kept) == n {
		return
	}
	for i := range n {
		_ = os.Unsetenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i))
		_ = os.Unsetenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
	for i, e := range kept {
		_ = os.Setenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i), e.key)
		_ = os.Setenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i), e.value)
	}
	if len(kept) == 0 {
		_ = os.Unsetenv("GIT_CONFIG_COUNT")
		return
	}
	_ = os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(len(kept)))
}

// loadConfig hydrates the CLI config via the cached graft node. Every
// command action calls this instead of invoking graft inline — the node is
// cacheable, so repeated calls within one invocation are free.
func loadConfig(ctx context.Context) (*config.Config, error) {
	out, _, err := graft.ExecuteFor[confignode.Output](ctx)
	if err != nil {
		return nil, err
	}
	return out.Config, nil
}

// loadServerConfig is loadConfig for an action that talks to the server:
// it also refuses a server below this gs's floor (requireServerFor). Call
// it before the action writes anything locally.
func loadServerConfig(ctx context.Context) (*config.Config, error) {
	cfg, err := loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireServerFor(ctx, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// requireServer refuses a server below this gs's floor
// (server_upgrade_required) for an action about to talk to it. It is
// separate from the cached config node on purpose: a command that loads
// config and then writes locally (gs commit --review) calls it first, and
// a caller that treats a config error as "not signed in" (gs push) still
// gets the refusal. With no usable config it returns nil and leaves the
// error to the action.
func requireServer(ctx context.Context) error {
	cfg, err := loadConfig(ctx)
	if err != nil {
		return nil
	}
	return requireServerFor(ctx, cfg)
}

// serverChecks memoizes requireServerFor per server for this process, so
// an action that asks twice pays for one check.
var serverChecks sync.Map // server URL -> error (nil stored as noRefusal)

type noRefusal struct{}

// checkServerFloor is serverfloor.New().Require; a var so tests can stub
// it.
var checkServerFloor = func(ctx context.Context, server string) error {
	return serverfloor.New().Require(ctx, server)
}

// requireServerFor is requireServer for an already loaded config.
func requireServerFor(ctx context.Context, cfg *config.Config) error {
	if cfg == nil || cfg.Server == "" {
		return nil
	}
	if v, ok := serverChecks.Load(cfg.Server); ok {
		if err, isErr := v.(error); isErr {
			return err
		}
		return nil
	}
	err := checkServerFloor(ctx, cfg.Server)
	if err == nil {
		serverChecks.Store(cfg.Server, noRefusal{})
	} else {
		serverChecks.Store(cfg.Server, err)
	}
	return err
}

// strategyFlagGroup is the land-kind flags. History on every base branch is
// linear, so there are two: --squash (the default) and --rebase. --merge is
// kept, hidden, only so that asking for it gets errMergeRetired rather than
// an unknown-flag error.
func strategyFlagGroup() []cli.MutuallyExclusiveFlags {
	squash := &cli.BoolFlag{Name: "squash", Usage: "land each review as one commit (the default)"}
	merge := &cli.BoolFlag{Name: "merge", Hidden: true, Usage: "retired: history is linear; use --squash or --rebase"}
	rebase := &cli.BoolFlag{Name: "rebase", Usage: "land the review's commits as they are, replayed onto the base branch"}
	return []cli.MutuallyExclusiveFlags{{
		Flags: [][]cli.Flag{{squash}, {merge}, {rebase}},
	}}
}

// outputFlags are the global, persistent output-mode flags shared by every
// command. They resolve (via render.New) into a *render.Renderer that owns
// color, width, and truncation decisions. Persistent (Local defaults to false)
// so they work in either position, e.g. `gs --plain branch` or `gs branch
// --plain`.
func outputFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{Name: "plain", Usage: "stable, uncolored, untruncated output (for scripts)"},
		&cli.BoolFlag{Name: "json", Usage: "machine-readable JSON output"},
		&cli.BoolFlag{Name: "no-color", Usage: "disable color"},
		&cli.BoolFlag{Name: "verbose", Aliases: []string{"v"}, Usage: "expand collapsed detail"},
		// The value is consumed via profileFromArgs (see main); the flag is
		// registered so it parses in either position and shows in help.
		&cli.StringFlag{Name: "profile", Usage: "auth profile to act as (see `gs auth list`)"},
	}
}

// resolvedOutput is a best-effort capture of the output mode, recorded as a
// side effect of renderOptions and read once after cmd.Run to help decide
// whether the update nudge may print. It is only populated for commands that
// evaluate renderOptions, so it is not authoritative: emitUpdateNudge ORs it
// with an os.Args scan (argsRequestMachineOutput), which is the reliable path.
// The one edge it still covers is --json=false/--json=true on instrumented
// commands, where the parsed flag value differs from a bare token scan.
var resolvedOutput render.Options

// resolvedOutputSet records that renderOptions ran, so resolvedOutput is the
// parsed flags rather than the zero value.
var resolvedOutputSet bool

// renderOptions reads the resolved output flags off the command (they are
// persistent, so a subcommand sees the root's values). It records the result
// in resolvedOutput so emitUpdateNudge can consult the flags parsed at the
// subcommand position (e.g. `gs stack --json`), which the root does not see.
func renderOptions(c *cli.Command) render.Options {
	opts := render.Options{
		Plain:   c.Bool("plain"),
		NoColor: c.Bool("no-color"),
		JSON:    c.Bool("json"),
		Verbose: c.Bool("verbose"),
	}
	resolvedOutput, resolvedOutputSet = opts, true
	return opts
}

// newRenderer builds the resolved Renderer for an invocation writing to out.
func newRenderer(c *cli.Command, out io.Writer) *render.Renderer {
	return render.New(out, renderOptions(c))
}

func newCommand() *cli.Command {
	return &cli.Command{
		Name:    "gs",
		Usage:   "GitStack client",
		Version: buildinfo.Version,
		Suggest: true,
		Flags:   outputFlags(),
		Action:  rootAction,
		Commands: []*cli.Command{
			versionCommand(),
			updateCommand(),
			helpCommand(),
			loginCommand(),
			logoutCommand(),
			whoamiCommand(),
			authCommand(),
			repoCommand(),
			cloneCommand(),
			initCommand(),
			addCommand(),
			rmCommand(),
			mvCommand(),
			commitCommand(),
			amendCommand(),
			pushCommand(),
			tagCommand(),
			remoteCommand(),
			statusCommand(),
			syncCommand(),
			submitCommand(),
			claCommand(),
			policyCommand(),
			vouchCommand(),
			issueCommand(),
			laneCommand(),
			branchCommand(),
			cleanupCommand(),
			stackCommand(),
			checkoutCommand(),
			switchCommand(),
			topCommand(),
			worktreeCommand(),
			reviewCommand(),
			checksCommand(),
			autostackCommand(),
			skillCommand(),
			gitPassthroughCommand("diff"),
			gitPassthroughCommand("log"),
			gitPassthroughCommand("show"),
			gitPassthroughCommand("blame"),
			gitPassthroughCommand("grep"),
			gitPassthroughCommand("fetch"),
			blockedGitCommand("pull", "GitStack keeps your branch in sync differently; use `gs sync`."),
			blockedGitCommand("rebase", "GitStack rebases reviews through `gs review rebase`; use `gs amend` for stack-aware history edits."),
			blockedGitCommand("merge", "To combine reviews, use `gs review fold`; to land a review, use `gs submit`."),
			blockedGitCommand("reset", "Use `gs amend` for history edits, or `gs review split` to reshape a review."),
			blockedGitCommand("cherry-pick", "Use `gs pick <rev>...`: it applies each commit and records it as `gs commit` does, so the stack stays consistent."),
			pickCommand(),
			revertCommand(),
			bisectCommand(),
			blockedGitCommand("stash", "Working-tree only: raw `git stash` is available, but avoid `git stash --all` because it stashes `.gitstack/`."),
			blockedGitCommand("restore", "Working-tree only: raw `git restore` is available."),
			gsui.Command(),
		},
	}
}

func runStack(ctx context.Context, r *render.Renderer, commits bool) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return fmt.Errorf("could not infer repo from origin")
	}
	_ = syncop.EnsureHydrated(ctx, cfg, repo, wd, os.Stderr)
	if commits {
		return stack.RunCommits(ctx, cfg, repo, wd, r)
	}
	return stack.Run(ctx, cfg, repo, wd, r)
}

// ensureClean is the pre-flight gate every destructive entry point calls
// before doing work. SkipServer=true keeps it local-only — push-time drift
// detection is wired separately so we don't pay a server roundtrip on every
// commit/amend.
func ensureClean(ctx context.Context, wd string) error {
	return ensureCleanGate(ctx, wd, false)
}

// ensureCleanGate is ensureClean with an escape for `gs push --force`: a
// forced push ignores the PushRejected latch — the flag is itself the
// recovery for a rejected push, so the latch must not make it unreachable
// (see repostate.MustBeCleanForForcedPush).
func ensureCleanGate(ctx context.Context, wd string, forcedPush bool) error {
	rs, err := repostate.Detect(ctx, repostate.Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		return err
	}
	if forcedPush {
		return rs.MustBeCleanForForcedPush()
	}
	return rs.MustBeClean()
}

func gitHeadSHA(ctx context.Context, wd string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func commitSubject(ctx context.Context, wd, sha string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "show", "-s", "--format=%s", "--end-of-options", sha).Output()
	if err != nil {
		return "", fmt.Errorf("commit subject: %w", err)
	}
	subject := strings.TrimSpace(string(out))
	if subject == "" {
		return "", fmt.Errorf("commit subject is empty; pass --title")
	}
	return subject, nil
}

// errMergeRetired refuses --merge with the server's words for a merge land.
var errMergeRetired = errors.New("--merge is no longer supported: history on every base branch is linear. Use --squash (the default) or --rebase")

// strategyFromFlags is the land kind the strategy flags name, "" for none
// (each review's own kind). --merge is refused.
func strategyFromFlags(c *cli.Command) (string, error) {
	switch {
	case c.Bool("merge"):
		return "", errMergeRetired
	case c.Bool("rebase"):
		return "rebase", nil
	case c.Bool("squash"):
		return "squash", nil
	default:
		return "", nil
	}
}

func valueOrEditor(ctx context.Context, wd, value, noun, flag string) (string, error) {
	if strings.TrimSpace(value) != "" {
		return value, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("%s required (%s)", noun, flag)
	}
	edited, err := editText(ctx, wd, noun, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(edited) == "" {
		return "", fmt.Errorf("%s required (%s)", noun, flag)
	}
	return edited, nil
}

// editText opens $GIT_EDITOR/$EDITOR on a temp file seeded with initial (""
// for an empty buffer) and returns the trimmed, comment-stripped result.
func editText(ctx context.Context, wd, noun, initial string) (string, error) {
	body, err := editTextRaw(ctx, wd, noun, initial)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(stripEditorComments(body)), nil
}

// editTextRaw is editText without the comment stripping: the result is
// trimmed, but lines starting with '#' are kept. Use it for Markdown content
// (stack descriptions) where '#' starts a heading, not an editor comment —
// gs seeds no instructional comments into the buffer, so stripping would
// only destroy user text.
func editTextRaw(ctx context.Context, wd, noun, initial string) (string, error) {
	f, err := os.CreateTemp(wd, ".gitstack-"+noun+"-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if initial != "" {
		if _, werr := f.WriteString(initial); werr != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return "", werr
		}
	}
	_ = f.Close()
	defer os.Remove(path)

	editor := os.Getenv("GIT_EDITOR")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		return "", fmt.Errorf("editor is empty")
	}
	cmd := exec.CommandContext(ctx, parts[0], append(parts[1:], path)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("editor: %w", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

func stripEditorComments(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// maybeHydrateManifest is the best-effort wrapper that lets commands which
// don't normally need server config (status, checkout) still pull a
// missing local manifest down on first use in a fresh checkout. Loads
// config + infers repo silently; any failure means no hydration happens
// and the command runs unchanged, except a server below this gs's floor,
// whose refusal it returns.
func maybeHydrateManifest(ctx context.Context, wd string) error {
	cfg, err := loadConfig(ctx)
	if err != nil {
		return nil
	}
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return nil
	}
	if err := requireServerFor(ctx, cfg); err != nil {
		return err
	}
	if err := syncop.EnsureHydrated(ctx, cfg, repo, wd, os.Stderr); err != nil {
		// The command still runs on what is on disk; say why the stack is
		// missing from it.
		fmt.Fprintf(os.Stderr, "gs: could not read this branch's stack: %s\n", render.Safe(err.Error()))
	}
	return nil
}

// hydrateBeforeCarve is maybeHydrateManifest for a verb about to carve a
// review: when the server cannot show the branch's stack (its review
// storage is unavailable), it returns that error, because carving on what
// is on disk would start a fresh stack under the server's open reviews.
// Every other failure is as soft as maybeHydrateManifest's.
func hydrateBeforeCarve(ctx context.Context, wd string) error {
	cfg, err := loadConfig(ctx)
	if err != nil {
		return nil
	}
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return nil
	}
	if err := requireServerFor(ctx, cfg); err != nil {
		return err
	}
	return syncop.EnsureHydrated(ctx, cfg, repo, wd, os.Stderr)
}

// resolveRepoName returns the repo name from the --repo flag or by inferring
// it from the git remote origin in wd.
func resolveRepoName(c *cli.Command, wd string) (string, error) {
	name := c.String("repo")
	if name == "" {
		name = repoutil.InferRepoFromOrigin(wd)
	}
	if name == "" {
		return "", fmt.Errorf("could not infer repo from origin (pass --repo)")
	}
	return name, nil
}

func fetchReviewThreadRoots(ctx context.Context, cfg *config.Config, repoName, reviewID string) ([]string, error) {
	var out struct {
		Comments []struct {
			CommentID string `json:"comment_id"`
			ParentID  string `json:"parent_id"`
		} `json:"comments"`
	}
	client := reviewclient.New(cfg)
	// pr_comments: a review that mirrors a pull request has the pull
	// request's threads too.
	if err := client.Do(ctx, "GET", "/repos/"+repoName+"/reviews/"+reviewID+"?pr_comments=1", nil, &out); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var roots []string
	for _, cm := range out.Comments {
		if cm.ParentID != "" || cm.CommentID == "" || seen[cm.CommentID] {
			continue
		}
		seen[cm.CommentID] = true
		roots = append(roots, cm.CommentID)
	}
	return roots, nil
}

func expandUniquePrefix(prefix string, choices []string, noun string) (string, error) {
	if prefix == "" {
		return "", fmt.Errorf("%s id required", noun)
	}
	needle := strings.ToUpper(prefix)
	var matches []string
	for _, choice := range choices {
		if strings.HasPrefix(strings.ToUpper(choice), needle) {
			matches = append(matches, choice)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("unknown %s prefix %q", noun, prefix)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("ambiguous %s prefix %q", noun, prefix)
	}
}
