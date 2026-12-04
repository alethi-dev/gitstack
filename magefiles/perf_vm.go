//go:build mage

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// `mage sandbox perf --linux`: the sandbox's server, the collector and
// the delay proxies run in Linux containers under Colima's docker, not on
// macOS, which starts processes several times slower
// (docs/design/2026-10-24-storage-performance.md, "Measure first",
// measurement 1). The image is the Dockerfile's runtime-base (production's
// Debian and pinned git); the binaries are cross-compiled for the VM's
// architecture and mounted in. The containers share the VM's network
// (--network host), where gitstack-pg and gitstack-minio publish their
// ports, so no Postgres or bucket round trip leaves the VM; gs and the
// script stay on the Mac and reach the server through Colima's port
// forward. Every path the server reads keeps its Mac path inside the
// container, so sandbox.env and the repos' hook stubs (which name the
// server binary by path) work unchanged, but no git work happens on the
// Mac's file share, which would be slow and distort the timings: the data
// dir is a docker volume in the VM, and the core's storage scratch (its
// repo caches) is the container's own disk, as on a deploy, which also
// makes every container start a cold one. The data dir is copied into
// the volume before the first start and back when the run ends; a run
// cut off before that leaves a marker file, and the next server start
// (startServer) copies it back first.

// linuxPerfBase is the runtime image (the Dockerfile's runtime-base), and
// linuxPerfImage it with this run's Linux binaries in: the containers run
// that. The binaries are copied into the image, not mounted from the Mac,
// since a process started from the Mac's file share starts slower, and
// the hook stub starts the server binary on every ref transaction. The
// server binary sits at the Mac's path of it, where the repos' hook stubs
// look for it.
//
// Both names are the same in every worktree, so worktrees share them: a
// run builds them again, and a run in another worktree may replace them
// in between, which changes nothing it measures.
const (
	linuxPerfBase  = "gitstack-perf-runtime-base"
	linuxPerfImage = "gitstack-perf-runtime"
)

// linuxPerfMarkerFile, in the server folder, says the sandbox's data is
// in the Linux run's docker volumes.
const linuxPerfMarkerFile = "perf-linux-volumes"

func linuxPerfName(p Profile, what string) string {
	return fmt.Sprintf("gitstack-perf-%d-%s", p.Port, what)
}

// linuxPerf is one Linux run's containers, volumes and binaries.
type linuxPerf struct {
	p      Profile
	caFile string
	// bin is the folder of the Linux binaries on the Mac.
	bin           string
	dataDir       string
	server, serve string // container names
	dataVol       string
	begun         bool
}

func newLinuxPerf(p Profile, caFile string) (*linuxPerf, error) {
	l := &linuxPerf{p: p, caFile: caFile,
		server: linuxPerfName(p, "server"), serve: linuxPerfName(p, "serve"),
		dataVol: linuxPerfName(p, "data")}
	l.dataDir = sandboxDataDir(p)
	return l, nil
}

// build makes the image and the Linux binaries of gitstack-server and
// sandboxperf for the VM's architecture.
func (l *linuxPerf) build(ctx context.Context, root string) error {
	out, err := cmd.Output(ctx, cmd.WithCMD("docker", "info", "--format", "{{.Architecture}}"))
	if err != nil {
		return errors.Wrap(err, "docker info (is Colima running?)")
	}
	arch := map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[strings.TrimSpace(string(out))]
	if arch == "" {
		return errors.Errorf("docker runs on %q, which this does not build for", strings.TrimSpace(string(out)))
	}
	fmt.Printf("sandbox perf: the Linux server is linux/%s in Colima's VM\n", arch)
	df, err := os.Open(filepath.Join(root, "Dockerfile"))
	if err != nil {
		return err
	}
	defer df.Close()
	// runtime-base copies nothing in, so the Dockerfile alone is the
	// context.
	if err := cmd.Run(ctx, cmd.WithCMD("docker", "build", "-q", "--target", "runtime-base", "-t", linuxPerfBase, "-"),
		cmd.WithStdin(df)); err != nil {
		return errors.Wrap(err, "docker build the runtime image")
	}
	l.bin = filepath.Join(l.p.BinDir, "linux-"+arch)
	for _, b := range []string{"gitstack-server", "sandboxperf"} {
		if err := cmd.Run(ctx, cmd.WithDir(root),
			cmd.WithCMD("go", "build", "-o", filepath.Join(l.bin, b), "./cmd/"+b),
			cmd.WithEnv("GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")); err != nil {
			return errors.Wrapf(err, "go build %s for linux", b)
		}
	}
	image := fmt.Sprintf("FROM %s\nCOPY gitstack-server %s\nCOPY sandboxperf /usr/local/bin/sandboxperf\n",
		linuxPerfBase, filepath.Join(l.p.BinDir, "gitstack-server"))
	if err := cmd.Run(ctx, cmd.WithCMD("docker", "build", "-q", "-t", linuxPerfImage, "-f", "-", l.bin),
		cmd.WithStdin(strings.NewReader(image))); err != nil {
		return errors.Wrap(err, "docker build the image with the Linux binaries")
	}
	return nil
}

// begin stops the Mac's server and copies the sandbox's data dir into
// the volume. The marker goes first, so a run cut off from here on is put
// back.
func (l *linuxPerf) begin(ctx context.Context) error {
	_ = stopStripeListen(l.p)
	if err := stopServer(l.p); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(l.p.ServerDir, linuxPerfMarkerFile), []byte(l.dataVol+"\n"), 0o600); err != nil {
		return err
	}
	l.begun = true
	// A fresh volume, so it holds exactly the data dir.
	if _, err := dockerOutput(ctx, "volume", "rm", "-f", l.dataVol); err != nil {
		return err
	}
	if _, err := dockerOutput(ctx, "volume", "create", l.dataVol); err != nil {
		return err
	}
	// tar leaves the server's unix socket out.
	_, err := dockerOutput(ctx, "run", "--rm", "-v", l.dataDir+":/from:ro", "-v", l.dataVol+":/to", linuxPerfBase,
		"sh", "-c", "cd /from && find . -mindepth 1 ! -type s -print0 | tar --null --no-recursion -T - -cf - | tar -C /to -xf -")
	return errors.Wrapf(err, "copy %s into %s", l.dataDir, l.dataVol)
}

// containerEnv is the server's environment in the container: serverEnv's
// lines and the shell's GITSTACK_ and OTEL_ variables, which a server on
// the Mac inherits, without the site's dev root (the checkout is not
// mounted).
func containerEnv(p Profile) []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GITSTACK_") || strings.HasPrefix(kv, "OTEL_") {
			out = append(out, kv)
		}
	}
	for _, kv := range serverEnv(p) {
		if !strings.HasPrefix(kv, siteDevRootEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// start runs the server's container and waits until it answers on the
// Mac's side of the port forward.
func (l *linuxPerf) start(ctx context.Context) error {
	if !l.begun {
		if err := l.begin(ctx); err != nil {
			return err
		}
	}
	_, _ = dockerOutput(ctx, "rm", "-f", l.server)
	// The env file and the certificate are mounted alone, read-only: the
	// rest of the server folder stays out, so the storage scratch in it is
	// the container's own disk.
	args := []string{"run", "-d", "--name", l.server, "--network", "host",
		"-v", l.p.EnvFile + ":" + l.p.EnvFile + ":ro",
		"-v", l.dataVol + ":" + l.dataDir,
		"-v", l.p.GitHubDir + ":" + l.p.GitHubDir + ":ro"}
	if l.p.Scheme == "https" {
		tlsDir := filepath.Join(l.p.ServerDir, "tls")
		args = append(args, "-v", tlsDir+":"+tlsDir+":ro")
	}
	for _, kv := range containerEnv(l.p) {
		args = append(args, "-e", kv)
	}
	args = append(args, linuxPerfImage, filepath.Join(l.p.BinDir, "gitstack-server"), "serve")
	if _, err := dockerOutput(ctx, args...); err != nil {
		return errors.Wrap(err, "docker run the server")
	}
	return l.waitHealthy(ctx)
}

// waitHealthy polls /api/v1/health through the forward: a dial alone could
// reach the forward's listener before the server in the VM listens.
func (l *linuxPerf) waitHealthy(ctx context.Context) error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if l.caFile != "" {
		pem, err := os.ReadFile(l.caFile)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(pem)
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
	deadline := time.Now().Add(60 * time.Second)
	for {
		resp, err := client.Get(l.p.BaseURL() + "/api/v1/health")
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = errors.Errorf("/health answered %s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		if running, _ := dockerOutput(ctx, "inspect", "-f", "{{.State.Running}}", l.server); running != "true" {
			return errors.Errorf("the server's container stopped:\n%s", l.logTail())
		}
		if time.Now().After(deadline) {
			return errors.Errorf("the Linux server did not answer /api/v1/health within a minute (%v):\n%s", err, l.logTail())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// logFile is the Linux servers' log, beside the Mac server's: each
// container's log is added to it when it stops.
func (l *linuxPerf) logFile() string { return filepath.Join(l.p.ServerDir, "server-linux.log") }

// logTail is the last lines of the running container's log.
func (l *linuxPerf) logTail() string {
	c := cmd.CMD(context.Background(), cmd.WithCMD("docker", "logs", "--tail", "15", l.server))
	out, _ := c.CombinedOutput()
	return strings.TrimSpace(string(out))
}

// stop stops the server's container, which sends its last spans, and
// keeps its log.
func (l *linuxPerf) stop(ctx context.Context) error {
	if _, err := dockerOutput(ctx, "stop", "-t", "15", l.server); err != nil {
		return errors.Wrap(err, "docker stop the server")
	}
	if f, err := os.OpenFile(l.logFile(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		c := cmd.CMD(ctx, cmd.WithCMD("docker", "logs", l.server))
		c.Stdout, c.Stderr = f, f
		_ = c.Run()
		f.Close()
	}
	_, err := dockerOutput(ctx, "rm", "-f", l.server)
	return err
}

// putBackLinuxPerf ends a Linux run, or finishes one that was cut off:
// the server's container goes, the data volume is copied back over the
// sandbox's data dir (into a folder beside it, then swapped in, so a copy
// cut off leaves the data dir whole and the volume in place to copy
// again), the volume goes, and the Mac's repo caches go, since the truth
// moved on while the Linux server ran. The marker goes
// last. It does nothing when no run left a marker.
func putBackLinuxPerf(ctx context.Context, p Profile) error {
	marker := filepath.Join(p.ServerDir, linuxPerfMarkerFile)
	if _, err := os.Stat(marker); err != nil {
		return nil
	}
	fmt.Println("sandbox: putting back the data of a Linux perf run (mage sandbox perf --linux)")
	server, dataVol, copier := linuxPerfName(p, "server"), linuxPerfName(p, "data"), linuxPerfName(p, "copy")
	// Only docker's answer says whether the data is still in the volume:
	// with no answer, starting on the data dir would serve it as it was
	// before the run while Postgres holds what the Linux server wrote.
	inVolume, err := linuxPerfVolumeExists(ctx, dataVol)
	if err != nil {
		return errors.Wrapf(err, "a Linux perf run left the sandbox's data in the docker volume %s, and docker did not "+
			"answer; start Colima, then `mage sandbox up` copies it back", dataVol)
	}
	_, _ = dockerOutput(ctx, "stop", "-t", "15", server)
	// A copy a cut-off put-back started may still run in the VM, and the
	// collector has had the server's last spans.
	for _, c := range []string{server, copier, linuxPerfName(p, "serve")} {
		_, _ = dockerOutput(ctx, "rm", "-f", c)
	}
	dataDir := sandboxDataDir(p)
	parent, base := filepath.Split(dataDir)
	from, before := base+".from-linux", base+".before-linux"
	if inVolume {
		if err := os.RemoveAll(filepath.Join(parent, from)); err != nil {
			return err
		}
		if _, err := dockerOutput(ctx, "run", "--rm", "--name", copier, "-v", dataVol+":/from:ro", "-v", parent+":/to", linuxPerfBase,
			"sh", "-c", `mkdir "/to/$0" && cd /from && find . -mindepth 1 ! -type s -print0 | tar --null --no-recursion -T - -cf - | tar -C "/to/$0" -xf -`, from); err != nil {
			return errors.Wrapf(err, "copy %s back (the next `mage sandbox up` tries again)", dataVol)
		}
		if err := os.RemoveAll(filepath.Join(parent, before)); err != nil {
			return err
		}
		if err := os.Rename(dataDir, filepath.Join(parent, before)); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Rename(filepath.Join(parent, from), dataDir); err != nil {
			return err
		}
		if _, err := dockerOutput(ctx, "volume", "rm", dataVol); err != nil {
			return errors.Wrapf(err, "docker volume rm %s", dataVol)
		}
	}
	if err := os.RemoveAll(filepath.Join(parent, before)); err != nil {
		return err
	}
	root, err := coreCacheRoot(p)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	return os.Remove(marker)
}

// linuxPerfVolumeExists reports whether docker has the volume; an error
// means docker did not answer.
func linuxPerfVolumeExists(ctx context.Context, name string) (bool, error) {
	out, err := dockerOutput(ctx, "volume", "ls", "-q", "--filter", "name=^"+name+"$")
	if err != nil {
		return false, err
	}
	return out == name, nil
}

// dropLinuxPerf removes what a Linux perf run of this sandbox may have
// left running in the VM, by name: its containers (the server's holds
// the sandbox's port on the VM's network) and, with volume, the data
// volume. Docker being down is only a warning.
func dropLinuxPerf(ctx context.Context, p Profile, volume bool) {
	for _, what := range []string{"server", "serve", "copy"} {
		if _, err := dockerOutput(ctx, "rm", "-f", linuxPerfName(p, what)); err != nil {
			fmt.Fprintf(os.Stderr, "sandbox: warning: could not remove the Linux perf containers: %v\n", err)
			return
		}
	}
	if volume {
		if _, err := dockerOutput(ctx, "volume", "rm", "-f", linuxPerfName(p, "data")); err != nil {
			fmt.Fprintf(os.Stderr, "sandbox: warning: could not remove the Linux perf volume: %v\n", err)
		}
	}
}
