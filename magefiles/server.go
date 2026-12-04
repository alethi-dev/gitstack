//go:build mage

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// buildAll builds UI assets (via make) and the two binaries into dev/bin.
func buildAll(ctx context.Context) error {
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	return buildBinaries(ctx, root, filepath.Join(root, "dev", "bin"))
}

func buildBinaries(ctx context.Context, root, binDir string) error {
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	if err := uiBuild(ctx, root); err != nil {
		return errors.Wrap(err, "ui build")
	}
	for _, b := range []string{"gitstack-server", "gs"} {
		if err := cmd.Run(ctx, cmd.WithDir(root),
			cmd.WithCMD("go", "build", "-o", filepath.Join(binDir, b), "./cmd/"+b)); err != nil {
			return errors.Wrapf(err, "go build %s", b)
		}
	}
	return nil
}

// sandboxServerEnv is the env every sandbox server starts with beside its
// env file: GitHub sign-in against the server's own stand-in for GitHub,
// and Buildkite against its stand-in for Buildkite (under
// /_dev/buildkite, API token bkua_sandbox_local, pipelines sandbox/ci and
// sandbox/deploy), which the server allows only beside the env file's dev
// login. Builds still running are read again every 15 seconds.
var sandboxServerEnv = []string{"GITSTACK_GH_OAUTH_MODE=local", "GITSTACK_BUILDKITE_MODE=local", "GITSTACK_CI_POLL_INTERVAL=15s",
	// A Webhook CI integration may deliver to a receiver on this machine.
	"GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=true"}

// hostedShapeEnv starts the sandbox and dev servers as the hosted service,
// so they serve the public site (the sandbox's docs and blog edit in place,
// see GITSTACK_SITE_DEV_ROOT), without the hosted plans' limits, as before
// GITSTACK_HOSTED gated the site. A variable the shell exports or the
// profile's env file sets wins.
var hostedShapeEnv = []string{"GITSTACK_HOSTED=true", "GITSTACK_PLAN_ENFORCE=false"}

// unsetEnv is the entries of env whose variable neither the shell nor the
// env file at envFile sets.
func unsetEnv(env []string, envFile string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := os.LookupEnv(k); ok {
			continue
		}
		if _, err := readEnvValue(envFile, k); err == nil {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// startServer launches gitstack-server in the background, detached from the
// mage process group, writing stdout/stderr to the profile log and the pid to
// the profile pid file. Mirrors the nohup launch in scripts/sandbox-up.sh.
func startServer(ctx context.Context, p Profile) error {
	if err := os.MkdirAll(p.ServerDir, 0o755); err != nil {
		return err
	}
	// A TLS sandbox's certificate is renewed here, the one path every start
	// takes, so a long-lived sandbox never boots with an expired certificate.
	if p.IsSandbox && p.Scheme == "https" {
		if _, err := ensureSandboxCert(ctx, p, false); err != nil {
			return err
		}
	}
	// A Linux perf run that was cut off before it put the sandbox back
	// left the sandbox's data in docker volumes: copy it back first.
	if err := putBackLinuxPerf(ctx, p); err != nil {
		return err
	}
	logf, err := os.Create(p.LogFile)
	if err != nil {
		return errors.Wrap(err, "create server log")
	}
	defer logf.Close()
	c := exec.Command(filepath.Join(p.BinDir, "gitstack-server"), "serve")
	c.Stdout, c.Stderr = logf, logf
	c.Env = append(os.Environ(), serverEnv(p)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // survive mage exit
	if err := c.Start(); err != nil {
		return errors.Wrap(err, "start gitstack-server")
	}
	// Reap it if it exits while this process still runs: a target that
	// restarts a server it started (`mage sandbox perf`) would otherwise
	// find a zombie, which answers stopServer's signal 0 until the wait
	// runs out.
	go func() { _ = c.Wait() }()
	return writePID(p.PIDFile, c.Process.Pid)
}

// serverEnv is the environment a server starts with over the shell's: the
// profile's env file and port, and what the sandbox adds.
func serverEnv(p Profile) []string {
	// Export GITSTACK_LISTEN so the resolved port is authoritative: godotenv keeps
	// existing env vars in precedence, so this overrides the env file's value. For
	// sandbox it matches the baked port; for dev it applies any free-port override.
	env := []string{
		"GITSTACK_ENV_FILE=" + p.EnvFile,
		fmt.Sprintf("GITSTACK_LISTEN=127.0.0.1:%d", p.Port),
	}
	// Inject local Stripe test creds (secret key + prices from .env.local.github,
	// webhook secret derived from the CLI) so billing works locally in both the
	// sandbox and dev profiles. No-op when unconfigured; process env wins over the
	// env file (godotenv keeps existing vars in precedence).
	env = append(env, stripeEnv(p)...)
	env = append(env, p.ServerEnv...)
	env = append(env, unsetEnv(hostedShapeEnv, p.EnvFile)...)
	// The sandbox serves the public site's docs and blog from this checkout's
	// files (drafts included, tagged with their source lines), so an edited
	// post shows on the next request without a reload. <root>/dev/sandbox is
	// p.Root, so the checkout is two levels up.
	if p.IsSandbox {
		env = append(env, siteDevRootEnv+"="+filepath.Dir(filepath.Dir(p.Root)))
		// "Sign in with GitHub" against the server's stand-in for GitHub,
		// whose page picks the GitHub account (githuboauth/fakegithub).
		// Set here, not in the env file, so a sandbox made before it has
		// GitHub sign-in on its next start too.
		env = append(env, sandboxServerEnv...)
	}
	return env
}

// siteDevRootEnv points the sandbox's site at this checkout's content.
const siteDevRootEnv = "GITSTACK_SITE_DEV_ROOT"

// stopServerWait bounds how long stopServer waits for the process to exit.
const stopServerWait = 15 * time.Second

// stopServer signals the recorded pid, waits for it to exit so its port is
// free for an immediate restart, and removes the pid file. No-op if not running.
func stopServer(p Profile) error {
	pid, err := readPID(p.PIDFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	proc, err := os.FindProcess(pid)
	if err == nil && proc.Signal(syscall.SIGTERM) == nil {
		deadline := time.Now().Add(stopServerWait)
		for time.Now().Before(deadline) && proc.Signal(syscall.Signal(0)) == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return os.Remove(p.PIDFile)
}

// serverAlive reports whether the recorded pid is a live process.
func serverAlive(p Profile) bool {
	pid, err := readPID(p.PIDFile)
	if err != nil {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

func writePID(path string, pid int) error {
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o644)
}

func readPID(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// portScanSpan bounds how far firstFreePort scans above its base — far more
// concurrent instances of one profile than any real workflow needs.
const portScanSpan = 50

// portIsFree reports whether 127.0.0.1:port currently accepts a TCP bind.
func portIsFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// firstFreePort returns the lowest port >= base that accepts a local TCP bind,
// scanning up to base+portScanSpan. There's an inherent TOCTOU gap between the
// probe and the server's own bind; a lost race surfaces as a waitHealthy timeout.
func firstFreePort(base int) (int, error) {
	for port := base; port <= base+portScanSpan; port++ {
		if portIsFree(port) {
			return port, nil
		}
	}
	return 0, errors.Errorf("no free port in %d-%d", base, base+portScanSpan)
}

// waitHealthy polls until a TCP connection to 127.0.0.1:port succeeds or the
// timeout elapses. logPath (if non-empty) is included in the timeout error.
func waitHealthy(ctx context.Context, port int, logPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	hint := ""
	if logPath != "" {
		hint = " (see " + logPath + ")"
	}
	return errors.Errorf("server did not become healthy on %s within %s%s", addr, timeout, hint)
}
