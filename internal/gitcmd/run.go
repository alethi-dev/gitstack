package gitcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// nullDevice is the platform null device pinned into the config-path env vars
// and used as the "disabled" hooks directory.
var nullDevice = os.DevNull

// baseEnvAllow lists the non-GIT environment variables a server git
// subprocess inherits. Everything else — in particular every ambient GIT_*
// variable (GIT_CONFIG_*, GIT_EXTERNAL_DIFF, GIT_SSH_COMMAND, GIT_DIR, …) — is
// dropped, so operator shell state cannot steer the server's git subprocesses.
// The TLS/proxy variables are inherited because HTTPS transport to a
// configured remote genuinely needs them in production; they are not GIT_*
// and cannot redirect git the way the dropped variables can.
var baseEnvAllow = map[string]bool{
	"PATH":          true,
	"HOME":          true,
	"TMPDIR":        true,
	"HTTPS_PROXY":   true,
	"https_proxy":   true,
	"HTTP_PROXY":    true,
	"http_proxy":    true,
	"NO_PROXY":      true,
	"no_proxy":      true,
	"SSL_CERT_FILE": true,
	"SSL_CERT_DIR":  true,
}

// BaseEnv returns the sanitized environment shared by every server git
// subprocess. It inherits only the allowlisted variables, drops every ambient
// GIT_* variable, pins global/system config to the null device, refuses system
// config, and disables the pager and credential prompts. Callers that need
// operation-specific variables (author/committer identity, signing, a
// quarantine or temporary index path, the wire GIT_PROTOCOL, …) append them to
// this slice — those are the only trusted additions.
func BaseEnv() []string {
	env := make([]string, 0, len(baseEnvAllow)+5)
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if baseEnvAllow[k] {
			env = append(env, kv)
		}
	}
	env = append(env,
		"GIT_CONFIG_GLOBAL="+nullDevice,
		"GIT_CONFIG_SYSTEM="+nullDevice,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat",
	)
	return env
}

// HooksPolicy selects whether repository hooks may run.
type HooksPolicy int

const (
	// HooksDisabled is the default: core.hooksPath points at the null device
	// so no repository-configured hook can execute. Under a write lease
	// (WithLease) the default is the opposite: hooks run from the lease's
	// hooks folder, so the reference-transaction hook sees every ref change
	// the operation makes and a write path cannot skip the commit step by
	// forgetting to opt in (rule 6 of docs/design/2026-10-17-cloud-storage.md).
	HooksDisabled HooksPolicy = iota
	// HooksEnabled lets git run hooks from Options.HooksDir. It is reserved
	// for receive-pack, whose pre-/post-receive hooks are GitStack's own.
	HooksEnabled
	// HooksOff turns hooks off even under a write lease. It is for the git
	// commands that bring a cache up to the truth (sync, the integrity
	// check), which must not feed their ref writes back into it.
	HooksOff
)

// housekeepingCommands never run a hook, whatever the options say: gc and
// pack-refs send the reference-transaction hook a delete line for every
// loose ref they pack, the same line a real delete sends (rule 7;
// internal/gitbehavior TestGCSendsPackedRefsThenADeletePerLooseRef), and
// repack and maintenance can run them.
var housekeepingCommands = map[string]bool{
	"gc":          true,
	"pack-refs":   true,
	"repack":      true,
	"maintenance": true,
}

// hooksFor picks a command's core.hooksPath, or the error the command
// fails with.
func hooksFor(lease Lease, opts Options, args []string) (string, error) {
	sub, known := Subcommand(args)
	if known && housekeepingCommands[sub] {
		return nullDevice, nil
	}
	if lease == nil {
		if opts.Hooks == HooksEnabled {
			return opts.HooksDir, nil
		}
		return nullDevice, nil
	}
	// Fail closed from here: a leased git command that skips the commit
	// step could move refs the truth never hears of.
	if !known {
		return nullDevice, fmt.Errorf("gitcmd: cannot tell the git subcommand of %q under a write lease", args)
	}
	dir := lease.HooksDir()
	if dir == "" {
		return nullDevice, errors.New("gitcmd: write lease has no hooks folder")
	}
	switch opts.Hooks {
	case HooksOff:
		return nullDevice, nil
	case HooksEnabled:
		if filepath.Clean(opts.HooksDir) != filepath.Clean(dir) {
			return nullDevice, fmt.Errorf("gitcmd: hooks folder %s under a write lease; only the lease's %s may run", opts.HooksDir, dir)
		}
	}
	return dir, nil
}

// globalValueOptions are git's global options that take a value, as the
// next argument or after "=".
var globalValueOptions = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--super-prefix": true, "--config-env": true,
	"--attr-source": true,
}

// globalFlags are git's global options that take no value. --exec-path
// alone prints git's exec path; with "=" it sets it.
var globalFlags = map[string]bool{
	"-p": true, "--paginate": true, "-P": true, "--no-pager": true,
	"--no-replace-objects": true, "--bare": true, "--literal-pathspecs": true,
	"--glob-pathspecs": true, "--noglob-pathspecs": true, "--icase-pathspecs": true,
	"--no-optional-locks": true, "--no-lazy-fetch": true, "--no-advice": true,
	"--exec-path": true,
}

// Subcommand finds the git subcommand in a command line, past git's own
// global options (-C <dir>, -c <k=v>, --git-dir=<dir>, --no-pager, ...).
// It reports false when it cannot tell: an option it does not know, or no
// subcommand at all.
func Subcommand(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !strings.HasPrefix(a, "-"):
			return a, true
		case globalValueOptions[a]:
			i++
		case globalFlags[a]:
		case strings.HasPrefix(a, "--") && strings.Contains(a, "="):
			name, _, _ := strings.Cut(a, "=")
			if !globalValueOptions[name] && name != "--exec-path" {
				return "", false
			}
		default:
			return "", false
		}
	}
	return "", false
}

// HousekeepingConfig is the -c set that turns off git's automatic
// housekeeping, which Command passes to every server git process. Left on,
// receive-pack (receive.autogc) and fetch (maintenance.auto, then gc.auto)
// start a detached `gc --auto` the server neither schedules, locks, nor
// counts, and gc packs refs, which the reference-transaction hook sees as a
// delete of every loose ref (rule 7 of
// docs/design/2026-10-17-cloud-storage.md). The git side's scheduled gc job
// (gitserver/local StartScheduledGC) tidies repos instead, under the repo
// lock with hooks off. gc.auto=0 does not stop a plain `git gc`, which is
// how that job runs it.
func HousekeepingConfig() []string {
	return []string{
		"-c", "gc.auto=0",
		"-c", "receive.autogc=false",
		"-c", "maintenance.auto=false",
	}
}

// Options configures a single hardened git invocation.
type Options struct {
	// GitDir, when set, inserts `--git-dir <GitDir>` before the subcommand.
	GitDir string
	// Dir sets the subprocess working directory (cmd.Dir).
	Dir string
	// Env holds explicitly trusted operation-specific variables appended to
	// BaseEnv(): author/committer identity, signing config, GIT_INDEX_FILE,
	// GIT_DIR, GIT_PROTOCOL, GITSTACK_PUSHER_ULID, and the like.
	Env []string
	// Config holds `-c key=value` global options inserted before the
	// subcommand — e.g. the signing settings from WithSigningConfig.
	Config []string
	// Hooks selects whether repository hooks may run. The zero value disables
	// them, except under a write lease (see HooksDisabled); HooksEnabled
	// requires HooksDir. gc, pack-refs, repack and maintenance never run
	// hooks.
	Hooks HooksPolicy
	// HooksDir is the explicit, server-selected hooks directory used when
	// Hooks == HooksEnabled. Ignored otherwise.
	HooksDir string
	// Network, when true, applies the transport protocol allowlist for a
	// network operation (clone / fetch / push / ls-remote): only HTTPS and
	// local-path (file) transports are permitted; ext, ssh, git, http, and
	// every other transport are refused by git itself, backing up the
	// ValidateRemote check the caller must also perform on the remote.
	// It also turns on object verification for the transfer
	// (FetchFsckConfig), so malformed objects built to exploit the clients
	// that later clone from this server are refused at the door. A clone
	// from a local path must use MirrorCloneArgs, since git copies a local
	// repo by hardlink and never runs index-pack.
	Network bool
	// WaitDelay, when positive, is copied to cmd.WaitDelay: after the
	// context is canceled (or the process exits), Wait forcibly closes the
	// command's I/O pipes once the delay elapses instead of blocking until
	// every inheritor releases them. Git network verbs spawn helpers
	// (git-remote-https, index-pack) that inherit those pipes and can outlive
	// the direct child, so a caller that cancels a clone and
	// then reads its output would otherwise hang for as long as a stalled
	// helper does. Zero keeps the historical wait-indefinitely behavior.
	WaitDelay time.Duration
}

// Command builds a hardened git *exec.Cmd. args is the git command line
// starting at the subcommand; the runner prepends the global options
// (hooks policy, housekeeping off, protocol policy, signing config, and
// --git-dir). When ctx carries a write lease (WithLease) the process gets
// its token and, by default, the lease's hooks folder, and a lost lease
// makes the command fail to start. When ctx ends git is asked to stop
// before it is killed (stopGently). The caller
// wires up stdin/stdout/stderr and runs it.
func Command(ctx context.Context, opts Options, args ...string) *exec.Cmd {
	housekeeping := HousekeepingConfig()
	pre := make([]string, 0, len(opts.Config)+len(housekeeping)+2*(len(fsckDowngrades)+5))

	// Hooks policy. core.hooksPath=<null> disables every repository hook; the
	// receive-pack path overrides it with a directory the server chose. Under
	// a write lease the lease's hooks folder is the only one allowed: it
	// holds every stub a write path needs, and a command that names another
	// fails, since its ref changes would reach only the cache.
	lease := LeaseFrom(ctx)
	hooks, hooksErr := hooksFor(lease, opts, args)
	pre = append(pre, "-c", "core.hooksPath="+hooks)

	// No automatic gc or maintenance, in this process or the ones it
	// starts (git passes -c settings down to its children).
	pre = append(pre, housekeeping...)

	if opts.Network {
		pre = append(pre,
			"-c", "protocol.allow=never",
			"-c", "protocol.https.allow=always",
			"-c", "protocol.file.allow=always",
		)
		pre = append(pre, FetchFsckConfig()...)
	}

	background := BackgroundFrom(ctx)
	if background {
		pre = append(pre, BackgroundConfig()...)
	}

	pre = append(pre, opts.Config...)

	if opts.GitDir != "" {
		pre = append(pre, "--git-dir", opts.GitDir)
	}

	full := append(pre, args...)
	// Counted in the request's totals when built: nearly every command
	// built is run, and the caller runs it, so its time is not seen here.
	tally.Add(ctx, tally.Git, 0)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Cancel = func() error { return stopGently(cmd.Process, killGrace) }
	cmd.Env = append(BaseEnv(), opts.Env...)
	if lease != nil {
		cmd.Env = append(cmd.Env, LeaseTokenEnv+"="+lease.Token(), CommandIDEnv+"="+newCommandID())
		if err := lease.Err(); err != nil && cmd.Err == nil {
			cmd.Err = err
		}
	}
	if hooksErr != nil && cmd.Err == nil {
		cmd.Err = hooksErr
	}
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	if opts.WaitDelay > 0 {
		cmd.WaitDelay = opts.WaitDelay
	}
	if background && cmd.Err == nil {
		if nice := nicePath(); nice != "" {
			cmd.Args = append([]string{nice, "-n", "10", cmd.Path}, cmd.Args[1:]...)
			cmd.Path = nice
		}
	}
	return cmd
}

// killGrace is how long a git whose context ended has to stop on its own
// before it is killed. git stops within milliseconds of a SIGTERM; the
// grace only bounds one that cannot.
const killGrace = 5 * time.Second

// stopGently stops a git whose context ended: SIGTERM first, on which git
// removes its lock files and temporary packs and exits, then SIGKILL if it
// still runs after grace. A git killed outright leaves its ref locks
// behind, and git refuses every later change of those refs while the files
// are there.
func stopGently(p *os.Process, grace time.Duration) error {
	err := p.Signal(syscall.SIGTERM)
	if errors.Is(err, os.ErrProcessDone) {
		return err
	}
	if err != nil {
		return p.Kill()
	}
	// Kill does nothing to a process already waited for.
	time.AfterFunc(grace, func() { _ = p.Kill() })
	return nil
}

type backgroundKey struct{}

// WithBackground returns ctx marking the git commands Command starts under
// it as background work (on) or not (off): work no request waits for, such
// as the storage core's checks and maintenance. Background git gets
// BackgroundConfig and runs under nice, where the system has it, so it
// yields the machine to the requests it shares it with.
func WithBackground(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, backgroundKey{}, on)
}

// BackgroundFrom reports whether ctx marks background work.
func BackgroundFrom(ctx context.Context) bool {
	on, _ := ctx.Value(backgroundKey{}).(bool)
	return on
}

// BackgroundConfig is the -c set of background git: one pack thread and a
// modest delta window, so a big pack-objects or index-pack cannot take
// every core and a large share of memory.
func BackgroundConfig() []string {
	return []string{"-c", "pack.threads=1", "-c", "pack.windowMemory=64m"}
}

var (
	niceOnce sync.Once
	niceBin  string
)

// nicePath is the nice program, or "" where there is none: lowering the
// priority is best effort.
func nicePath() string {
	niceOnce.Do(func() {
		if p, err := exec.LookPath("nice"); err == nil {
			niceBin = p
		}
	})
	return niceBin
}
