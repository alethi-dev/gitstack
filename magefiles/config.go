//go:build mage

package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

type configKey struct{}

// Config carries the trailing CLI args (subcommand + operands).
type Config struct{ Args []string }

func WithConfig(ctx context.Context, args ...string) context.Context {
	return context.WithValue(ctx, configKey{}, Config{Args: args})
}

func GetConfig(ctx context.Context) Config {
	c, _ := ctx.Value(configKey{}).(Config)
	return c
}

// sub returns the subcommand (args[0]) and the remaining operands.
func (c Config) sub() (string, []string) {
	if len(c.Args) == 0 {
		return "", nil
	}
	return c.Args[0], c.Args[1:]
}

// repoRoot returns the absolute path to the git working tree root.
func repoRoot(ctx context.Context) (string, error) {
	out, err := cmd.Output(ctx, cmd.WithCMD("git", "rev-parse", "--show-toplevel"))
	if err != nil {
		return "", errors.Wrap(err, "git rev-parse --show-toplevel")
	}
	return strings.TrimSpace(string(out)), nil
}

// Profile is the resolved set of paths/ports for one environment.
type Profile struct {
	Name      string
	IsSandbox bool
	Root      string // dev/sandbox or dev/devenv
	BinDir    string // dev/bin (shared by both profiles)
	ServerDir string // <Root>/server
	EnvFile   string // generated sandbox.env, or repo .env.local.github
	// StripeCredsFile is the one place local Stripe test creds live for BOTH
	// profiles: the repo-root .env.local.github. Empty/absent => billing disabled.
	StripeCredsFile string
	LogFile         string // <ServerDir>/server.log
	PIDFile         string // <ServerDir>/server.pid
	Port            int    // resolved by the caller, not here: sandbox reads the port baked into EnvFile (sandboxPort on first up); dev reads EnvFile (override if busy)
	// Scheme is "https" when the server serves TLS, else "http" (or "" before
	// a sandbox's first up decides). Sandbox: read from the URL baked into
	// EnvFile, or chosen by sandboxWantsTLS on first up. Dev: always http.
	Scheme string
	// Host is the name the sandbox's URLs use for this machine:
	// sandboxHostIP ("127.0.0.1"), or sandboxHostName ("localhost") for a
	// sandbox brought up with --localhost, which passkeys need (a WebAuthn
	// relying party must be a domain). "" reads as sandboxHostIP. Sandbox:
	// read from the URL baked into EnvFile, or chosen on first up. The
	// server listens on 127.0.0.1 either way.
	Host string
	// ServerEnv is more environment the server starts with, over EnvFile's
	// (the dev env's app database when its env file names none).
	ServerEnv []string

	// Sandbox-only:
	GitHubDir   string // <Root>/github  (fake GitHub upstreams)
	UsersDir    string // <Root>/users
	CheckoutDir string // <Root>/checkout
	StateFile   string // <Root>/state.json
}

// BaseURL is the origin gs, the API client, and browsers use to reach this
// profile's server.
func (p Profile) BaseURL() string {
	scheme := p.Scheme
	if scheme == "" {
		scheme = "http"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, p.host(), p.Port)
}

// The names a sandbox's URLs can use for this machine.
const (
	sandboxHostIP   = "127.0.0.1"
	sandboxHostName = "localhost"
)

// host is p.Host, defaulting to sandboxHostIP.
func (p Profile) host() string {
	if p.Host == "" {
		return sandboxHostIP
	}
	return p.Host
}

// Sandbox ports are derived from the worktree root (see sandboxPort), so each
// worktree gets a stable port of its own without coordinating with the others.
const (
	sandboxPortBase = 20000
	sandboxPortSpan = 10000
	// sandboxPortEnv overrides the derived port on a fresh up or reset — the
	// escape hatch for the rare hash collision between two worktrees.
	sandboxPortEnv = "GITSTACK_SANDBOX_PORT"
)

// sandboxPort returns the port a fresh sandbox in this worktree binds: the
// GITSTACK_SANDBOX_PORT override when set, otherwise a hash of the worktree
// root into [sandboxPortBase, sandboxPortBase+sandboxPortSpan). The result is
// baked into sandbox.env on first up, so the override only needs to be set then.
func sandboxPort(root string) (int, error) {
	if v := os.Getenv(sandboxPortEnv); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return 0, errors.Errorf("%s=%q is not a valid port", sandboxPortEnv, v)
		}
		return port, nil
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(root))
	return sandboxPortBase + int(h.Sum32()%sandboxPortSpan), nil
}

func resolveProfile(name, root string) (Profile, error) {
	dev := filepath.Join(root, "dev")
	bin := filepath.Join(dev, "bin")
	// One source of local Stripe test creds for both profiles (the dev env file).
	credsFile := filepath.Join(root, ".env.local.github")
	switch name {
	case "", "sandbox":
		pr := filepath.Join(dev, "sandbox")
		srv := filepath.Join(pr, "server")
		return Profile{
			Name: "sandbox", IsSandbox: true,
			Root: pr, BinDir: bin, ServerDir: srv,
			EnvFile:         filepath.Join(srv, "sandbox.env"),
			StripeCredsFile: credsFile,
			LogFile:         filepath.Join(srv, "server.log"),
			PIDFile:         filepath.Join(srv, "server.pid"),
			// Port is resolved by the caller (baked env / sandboxPort), left 0 here.
			GitHubDir:   filepath.Join(pr, "github"),
			UsersDir:    filepath.Join(pr, "users"),
			CheckoutDir: filepath.Join(pr, "checkout"),
			StateFile:   filepath.Join(pr, "state.json"),
		}, nil
	case "dev":
		pr := filepath.Join(dev, "devenv")
		srv := filepath.Join(pr, "server")
		return Profile{
			Name: "dev", IsSandbox: false,
			Root: pr, BinDir: bin, ServerDir: srv,
			EnvFile:         credsFile,
			StripeCredsFile: credsFile,
			LogFile:         filepath.Join(srv, "server.log"),
			PIDFile:         filepath.Join(srv, "server.pid"),
		}, nil
	default:
		return Profile{}, errors.Errorf("unknown profile %q (want sandbox or dev)", name)
	}
}
