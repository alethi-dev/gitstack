//go:build mage

package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// The first-boot sandbox (`mage sandbox firstboot`) is a self-host on its
// first start, for trying the setup wizard (docs/design/2026-11-11-setup-wizard.md)
// with nothing real: an empty database, no users, no GitHub App in env and
// GITSTACK_HOSTED off, so every page goes to /setup. Its storage core runs
// over a folder store, as a self-host's does, which the server links to
// its database itself at the first start. GitHub is the
// server's own stand-in (githuboauth/fakegithub), which also answers the
// GitHub App manifest flow, so Connect GitHub on Admin > Server completes
// locally. It lives in dev/firstboot on its own port and database, beside
// this worktree's ordinary sandbox, and makes no gs auth profiles.

// firstBootPortSalt moves the first-boot sandbox's port off the ordinary
// sandbox's, which hashes the bare worktree root.
const firstBootPortSalt = "#firstboot"

// firstBootPort is the first-boot sandbox's port: GITSTACK_FIRSTBOOT_PORT,
// else a hash of the worktree root into the sandbox port range.
func firstBootPort(root string) (int, error) {
	if v := os.Getenv("GITSTACK_FIRSTBOOT_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return 0, errors.Errorf("GITSTACK_FIRSTBOOT_PORT=%q is not a valid port", v)
		}
		return port, nil
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(root + firstBootPortSalt))
	return sandboxPortBase + int(h.Sum32()%sandboxPortSpan), nil
}

// firstBootProfile is the first-boot sandbox's paths. IsSandbox keeps its
// certificate fresh and gives it the GitHub stand-in (startServer); it has
// no users, checkout or gs profiles of its own.
func firstBootProfile(root string) Profile {
	pr := filepath.Join(root, "dev", "firstboot")
	srv := filepath.Join(pr, "server")
	return Profile{
		Name: "firstboot", IsSandbox: true,
		Root: pr, BinDir: filepath.Join(root, "dev", "bin"), ServerDir: srv,
		EnvFile:   filepath.Join(srv, "firstboot.env"),
		LogFile:   filepath.Join(srv, "server.log"),
		PIDFile:   filepath.Join(srv, "server.pid"),
		GitHubDir: filepath.Join(pr, "github"),
		Host:      sandboxHostName, // passkeys need a domain, not an IP
	}
}

// renderFirstBootEnv is the first-boot sandbox's env file: a self-host
// with nothing configured that the setup wizard sets. Dev login is on only
// because the GitHub stand-in runs only beside it.
func renderFirstBootEnv(p Profile, secretKey string) string {
	data := sandboxDataDir(p)
	var b strings.Builder
	w := func(k, v string) { fmt.Fprintf(&b, "%s=%s\n", k, v) }
	w("GITSTACK_PUBLIC_URL", `"`+p.BaseURL()+`"`)
	w("GITSTACK_LISTEN", `"127.0.0.1:`+strconv.Itoa(p.Port)+`"`)
	if p.Scheme == "https" {
		w("GITSTACK_TLS_CERT_FILE", `"`+tlsCertFile(p)+`"`)
		w("GITSTACK_TLS_KEY_FILE", `"`+tlsKeyFile(p)+`"`)
	}
	w("GITSTACK_SOCKET", `"`+filepath.Join(data, "server.sock")+`"`)
	w("GITSTACK_SECRET_KEY", `"`+secretKey+`"`)
	w("GITSTACK_DATABASE_URL", `"`+sandboxStorageURL(p)+`"`)
	for _, kv := range folderStorageEnv(p.ServerDir) {
		w(kv[0], strconv.Quote(kv[1]))
	}
	// Set here so hostedShapeEnv leaves them alone: a self-host.
	w("GITSTACK_HOSTED", "false")
	w("GITSTACK_PLAN_ENFORCE", "false")
	w("GITSTACK_DEV_AUTH", "true")
	return b.String()
}

// sandboxFirstBoot runs `mage sandbox firstboot [up|down|destroy|status|logs]`.
func sandboxFirstBoot(ctx context.Context, root string, rest []string) error {
	sub := "up"
	if len(rest) > 0 {
		sub = rest[0]
	}
	p := firstBootProfile(root)
	port, err := resolveSandboxPort(p)
	if err != nil {
		return err
	}
	if port == 0 {
		if port, err = firstBootPort(root); err != nil {
			return err
		}
	}
	p.Port = port
	if p.Scheme, err = resolveSandboxScheme(p); err != nil {
		return err
	}
	switch sub {
	case "up":
		return firstBootUp(ctx, root, p)
	case "down":
		return stopServer(p)
	case "destroy":
		if err := stopServer(p); err != nil {
			return err
		}
		if state, _ := dbContainerState(ctx); state == "running" {
			if err := docker(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-qc",
				"DROP DATABASE IF EXISTS "+sandboxStorageDB(p)+" WITH (FORCE)"); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(p.Root); err != nil {
			return errors.Wrap(err, "wipe first-boot sandbox state")
		}
		fmt.Println("first-boot sandbox destroyed")
		return nil
	case "status":
		return firstBootStatus(p, "")
	case "logs":
		return cmd.Run(ctx, cmd.WithCMD("tail", "-f", p.LogFile))
	default:
		return unknownSub("sandbox firstboot", sub)
	}
}

func firstBootUp(ctx context.Context, root string, p Profile) error {
	if serverAlive(p) {
		fmt.Println("first-boot sandbox already up")
		return firstBootStatus(p, "")
	}
	if !portIsFree(p.Port) {
		return errors.Errorf("port %d is held by another process; set GITSTACK_FIRSTBOOT_PORT to another "+
			"and run `mage sandbox firstboot destroy` first if this sandbox was up before", p.Port)
	}
	for _, d := range []string{p.ServerDir, p.GitHubDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := buildBinaries(ctx, root, p.BinDir); err != nil {
		return err
	}
	if _, err := os.Stat(p.EnvFile); os.IsNotExist(err) {
		if p.Scheme, err = sandboxDesiredScheme(ctx); err != nil {
			return err
		}
		if p.Scheme == "https" {
			if _, err := ensureSandboxCert(ctx, p, false); err != nil {
				return err
			}
		}
		key, err := newSecretKey()
		if err != nil {
			return err
		}
		if err := os.WriteFile(p.EnvFile, []byte(renderFirstBootEnv(p, key)), 0o600); err != nil {
			return errors.Wrap(err, "write first-boot env")
		}
	}
	if err := dbUp(ctx); err != nil {
		return err
	}
	if err := ensureSandboxDB(ctx, p); err != nil {
		return err
	}
	if err := startServer(ctx, p); err != nil {
		return err
	}
	if err := waitHealthy(ctx, p.Port, p.LogFile, 60*time.Second); err != nil {
		return err
	}
	token, err := waitSetupToken(ctx, p.LogFile, 60*time.Second)
	if err != nil {
		return err
	}
	return firstBootStatus(p, token)
}

// setupTokenLine is the line a self-host with no users logs at boot
// (nodes/httpapi/httpserver.go): the token is lowercase base32
// (setup/token.go).
var setupTokenLine = regexp.MustCompile(`enter this setup token: ([a-z2-7]+)`)

// waitSetupToken reads the setup token from the server log, where a
// self-host with no users prints it at every start.
func waitSetupToken(ctx context.Context, logPath string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if token := readSetupToken(logPath); token != "" {
			return token, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return "", errors.Errorf("no setup token in %s within %s: the server has users already "+
		"(`mage sandbox firstboot destroy` starts over) or did not boot", logPath, timeout)
}

// readSetupToken is the setup token the server log holds, or "".
func readSetupToken(logPath string) string {
	b, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	if m := setupTokenLine.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

func firstBootStatus(p Profile, token string) error {
	if !serverAlive(p) {
		fmt.Println("first-boot sandbox: not up (run `mage sandbox firstboot`)")
		return nil
	}
	fmt.Printf("first-boot sandbox: up  (server %s, pid %d)\n", p.LogFile, mustPID(p))
	fmt.Printf("  open:    %s/setup\n", p.BaseURL())
	if token == "" {
		token = readSetupToken(p.LogFile)
	}
	fmt.Printf("  token:   %s (it stops working once the admin account exists)\n", token)
	fmt.Println("  GitHub:  Connect GitHub on Admin > Server uses the local stand-in; nothing reaches github.com")
	fmt.Println("  start over: mage sandbox firstboot destroy && mage sandbox firstboot")
	return nil
}
