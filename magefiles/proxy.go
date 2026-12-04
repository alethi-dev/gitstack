//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/pkg/errors"
)

// The smee proxy's pid/log live next to the server's, derived from ServerDir so
// Profile itself stays unchanged.
func proxyPIDFile(p Profile) string { return filepath.Join(p.ServerDir, "smee.pid") }
func proxyLogFile(p Profile) string { return filepath.Join(p.ServerDir, "smee.log") }

// startProxy launches a smee webhook proxy in the background, forwarding the
// public smee channel to the local server's /hooks/github. It mirrors
// startServer: detached process group (survives mage exit), output to a log,
// pid to a pid file. No-op when smeeURL is empty, so devs who don't need
// inbound webhooks are unaffected.
func startProxy(_ context.Context, p Profile, smeeURL string) error {
	if smeeURL == "" {
		fmt.Println("dev: GITSTACK_DEV_SMEE_URL unset — skipping webhook proxy (GitHub inbound won't reach localhost)")
		return nil
	}
	if proxyAlive(p) {
		return nil
	}
	target := fmt.Sprintf("http://127.0.0.1:%d/hooks/github", p.Port)
	name, args, err := smeeArgv(smeeURL, target)
	if err != nil {
		return err
	}
	logf, err := os.Create(proxyLogFile(p))
	if err != nil {
		return errors.Wrap(err, "create proxy log")
	}
	defer logf.Close()
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // survive mage exit
	if err := c.Start(); err != nil {
		return errors.Wrap(err, "start smee proxy")
	}
	fmt.Printf("dev: webhook proxy %s -> %s\n", smeeURL, target)
	return writePID(proxyPIDFile(p), c.Process.Pid)
}

// smeeArgv prefers a globally installed `smee` binary, else falls back to
// `npx --yes smee-client`.
func smeeArgv(url, target string) (string, []string, error) {
	if bin, err := exec.LookPath("smee"); err == nil {
		return bin, []string{"--url", url, "--target", target}, nil
	}
	if bin, err := exec.LookPath("npx"); err == nil {
		return bin, []string{"--yes", "smee-client", "--url", url, "--target", target}, nil
	}
	return "", nil, errors.New("webhook proxy needs `smee` or `npx` on PATH (npm i -g smee-client)")
}

// stopProxy signals the recorded proxy process group and removes the pid file.
// No-op if not running.
func stopProxy(p Profile) error {
	pid, err := readPID(proxyPIDFile(p))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// Signal the whole group: `npx` spawns smee-client as a child, and Setpgid
	// put them in their own group (pgid == leader pid). Fall back to the single
	// pid if the group signal fails.
	if perr := syscall.Kill(-pid, syscall.SIGTERM); perr != nil {
		if proc, ferr := os.FindProcess(pid); ferr == nil {
			_ = proc.Signal(syscall.SIGTERM)
		}
	}
	return os.Remove(proxyPIDFile(p))
}

// proxyAlive reports whether the recorded proxy pid is a live process.
func proxyAlive(p Profile) bool {
	pid, err := readPID(proxyPIDFile(p))
	if err != nil {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
