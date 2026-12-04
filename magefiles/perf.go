//go:build mage

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// `mage sandbox perf`: the local delay test
// (docs/design/2026-10-24-storage-performance.md, "Local delay test").
// Against this worktree's running sandbox it runs a fixed script of user
// actions twice, once as is and once with every Postgres round trip
// delayed by a proxy, and prints both side by side from the server's own
// spans. The delayed pass also delays every call to the bucket, through
// a second proxy in front of MinIO. Each pass ends with cold-cache runs:
// each action
// is the first request for the repo after the server restarted with its
// caches wiped, as on a fresh deploy. cmd/sandboxperf does the work:
// `serve` is the OTLP collector the server's telemetry is pointed at and
// the delay proxies, `run` is one pass of the script, `cold` one
// cold-cache action, `report` the tables. This target owns the sandbox:
// it writes the env block that points the server at them, restarts it
// for each pass, and on the way out, also after a failure or Ctrl-C,
// removes the block and restarts the server as it was.

// perfEnvMarker heads the perf lines in sandbox.env.
const perfEnvMarker = "# sandbox perf (mage sandbox perf; removed when it ends)"

// perfEnvKeys are the sandbox.env lines the perf block owns. The database
// URL belongs to the review data block (reviewdata.go) and the bucket's
// endpoint to the storage block (storage.go): the perf block replaces
// them while it runs and those blocks are written back after.
var perfEnvKeys = []string{
	"GITSTACK_TELEMETRY_ENABLED", "GITSTACK_TELEMETRY_SAMPLE_RATE", "GITSTACK_TELEMETRY_OTLP_ENDPOINT",
	"GITSTACK_POSTHOG_API_KEY", "GITSTACK_POSTHOG_HOST",
	"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_BSP_SCHEDULE_DELAY",
	"GITSTACK_DATABASE_URL", "AWS_ENDPOINT_URL_S3",
}

// perfColdActions are cmd/sandboxperf's cold-cache actions (coldActions
// there, which refuses a name it does not know), in the order each cold
// run takes them.
var perfColdActions = []string{
	"clone, cold cache", "fetch, cold cache", "repo home, cold cache", "review page, cold cache", "push a review, cold cache",
}

// perfOptions are `mage sandbox perf`'s flags.
type perfOptions struct {
	delay       time.Duration
	bucketDelay time.Duration
	runs        int
	coldRuns    int
	json        string
	// spans, when set, is where the collector's spans are copied at the
	// end, to read which query each step made.
	spans string
	// linux runs the server, the collector and the proxies in Linux
	// containers under Colima (perf_linux.go).
	linux bool
	// repo is the repo the script acts on, dev/<repo>: the sandbox's own,
	// or the production-shaped fixture (`mage sandbox fixture`).
	repo string
}

func perfFlags(rest []string) (perfOptions, error) {
	o := perfOptions{delay: time.Millisecond, bucketDelay: 10 * time.Millisecond, runs: 5, coldRuns: 3, repo: sandboxRepo}
	for i := 0; i < len(rest); i++ {
		name, val, hasVal := strings.Cut(rest[i], "=")
		if name == "--linux" && !hasVal {
			o.linux = true
			continue
		}
		if !hasVal {
			if i+1 >= len(rest) {
				return o, errors.Errorf("%s needs a value", name)
			}
			i++
			val = rest[i]
		}
		var err error
		switch name {
		case "--delay":
			o.delay, err = time.ParseDuration(val)
		case "--bucket-delay":
			o.bucketDelay, err = time.ParseDuration(val)
		case "--runs":
			o.runs, err = strconv.Atoi(val)
			if err == nil && o.runs < 1 {
				err = errors.New("must be at least 1")
			}
		case "--cold-runs":
			o.coldRuns, err = strconv.Atoi(val)
			if err == nil && o.coldRuns < 0 {
				err = errors.New("must not be negative")
			}
		case "--json":
			o.json, err = filepath.Abs(val)
		case "--spans":
			o.spans, err = filepath.Abs(val)
		case "--repo":
			o.repo = val
			if o.repo == "" || strings.Contains(o.repo, "/") {
				err = errors.New("want a repo name of dev's, such as sandbox or fixture")
			}
		default:
			return o, errors.Errorf("unknown option %q (want --delay, --bucket-delay, --runs, --cold-runs, --json, --spans, --repo or --linux)", name)
		}
		if err != nil {
			return o, errors.Wrapf(err, "%s %s", name, val)
		}
	}
	return o, nil
}

// sandboxPerfEnv is the perf block's lines: telemetry on, aimed at the
// collector, with spans sent every 100 ms, the review database at dbURL,
// and with s3 set the bucket's endpoint there.
func sandboxPerfEnv(collector, dbURL, s3 string) [][2]string {
	lines := [][2]string{
		{"GITSTACK_TELEMETRY_ENABLED", "true"},
		{"GITSTACK_TELEMETRY_SAMPLE_RATE", "1"},
		{"GITSTACK_TELEMETRY_OTLP_ENDPOINT", collector},
		{"GITSTACK_POSTHOG_API_KEY", "phc_local_perf"},
		{"GITSTACK_POSTHOG_HOST", "http://" + collector},
		{"OTEL_EXPORTER_OTLP_INSECURE", "true"},
		{"OTEL_BSP_SCHEDULE_DELAY", "100"},
		{"GITSTACK_DATABASE_URL", dbURL},
	}
	if s3 != "" {
		lines = append(lines, [2]string{"AWS_ENDPOINT_URL_S3", s3})
	}
	return lines
}

// withHost is u with its host and port replaced.
func withHost(u, host string) (string, error) {
	pu, err := url.Parse(u)
	if err != nil {
		return "", err
	}
	pu.Host = host
	return pu.String(), nil
}

// dropPerfEnv removes the perf block from sandbox.env and writes the
// storage block and the review data block back, as `up` writes them.
func dropPerfEnv(p Profile) error {
	if err := setEnvBlock(p.EnvFile, perfEnvMarker, perfEnvKeys, nil); err != nil {
		return err
	}
	if err := setEnvLines(p.EnvFile, sandboxStorageEnv(p)); err != nil {
		return err
	}
	return setEnvBlock(p.EnvFile, reviewDataEnvMarker, reviewDataEnvKeys, sandboxReviewDataEnv(p))
}

// coreCacheRoot is where the sandbox's server keeps its repo caches:
// <GITSTACK_STORAGE_SCRATCH>/core/cache, inside dev/sandbox.
func coreCacheRoot(p Profile) (string, error) {
	scratch, err := readEnvValue(p.EnvFile, "GITSTACK_STORAGE_SCRATCH")
	if err != nil {
		return "", errors.Wrap(err, "the sandbox's storage scratch")
	}
	root := filepath.Join(scratch, "core", "cache")
	if rel, err := filepath.Rel(p.Root, root); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", errors.Errorf("the cache root %s is not inside the sandbox's %s", root, p.Root)
	}
	return root, nil
}

// restartColdSandboxServer restarts the server with its repo caches
// wiped, as a fresh deploy starts.
func restartColdSandboxServer(ctx context.Context, p Profile, cacheRoot string) error {
	_ = stopStripeListen(p)
	if err := stopServer(p); err != nil {
		return err
	}
	if err := os.RemoveAll(cacheRoot); err != nil {
		return errors.Wrap(err, "wipe the repo caches")
	}
	return startSandboxServer(ctx, p)
}

// restartSandboxServer restarts the server on the current sandbox.env,
// without the rebuild a reload does.
func restartSandboxServer(ctx context.Context, p Profile) error {
	_ = stopStripeListen(p)
	if err := stopServer(p); err != nil {
		return err
	}
	return startSandboxServer(ctx, p)
}

// perfServer starts and stops the server a perf run measures: the Mac's
// (the sandbox's own process) or, with --linux, its Linux container.
type perfServer struct {
	p     Profile
	linux *linuxPerf
	// cacheRoot is the core's repo caches, for a cold restart.
	cacheRoot string
}

// restart restarts the server on the current sandbox.env.
func (s perfServer) restart(ctx context.Context) error {
	if s.linux == nil {
		return restartSandboxServer(ctx, s.p)
	}
	if s.linux.begun {
		if err := s.linux.stop(ctx); err != nil {
			return err
		}
	}
	return s.linux.start(ctx)
}

// restartCold restarts the server with its repo caches wiped.
func (s perfServer) restartCold(ctx context.Context) error {
	if s.linux == nil {
		return restartColdSandboxServer(ctx, s.p, s.cacheRoot)
	}
	// The core's caches are on the container's own disk, so a new
	// container starts with none.
	if err := s.linux.stop(ctx); err != nil {
		return err
	}
	return s.linux.start(ctx)
}

// stop stops the server, which sends its last spans.
func (s perfServer) stop(ctx context.Context) error {
	if s.linux == nil {
		_ = stopStripeListen(s.p)
		return stopServer(s.p)
	}
	return s.linux.stop(ctx)
}

func sandboxPerf(ctx context.Context, root string, p Profile, rest []string) (err error) {
	opts, err := perfFlags(rest)
	if err != nil {
		return err
	}
	if !serverAlive(p) {
		return errors.New("the sandbox is not running; start it with `mage sandbox up`")
	}
	if !sandboxReviewDataOn(p) {
		return errors.New("the sandbox does not keep review data in Postgres; run `mage sandbox reload` first")
	}
	srv := perfServer{p: p}
	if srv.cacheRoot, err = coreCacheRoot(p); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	bin := filepath.Join(p.BinDir, "sandboxperf")
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("go", "build", "-o", bin, "./cmd/sandboxperf")); err != nil {
		return errors.Wrap(err, "go build sandboxperf")
	}
	caFile, err := sandboxCAFile(ctx, p)
	if err != nil {
		return err
	}
	if opts.linux {
		if srv.linux, err = newLinuxPerf(p, caFile); err != nil {
			return err
		}
		if err := srv.linux.build(ctx, root); err != nil {
			return err
		}
	}
	// Inside dev/sandbox, so `mage sandbox destroy` removes what a killed
	// run leaves.
	work, err := os.MkdirTemp(p.Root, "perf-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	spans := filepath.Join(work, "spans.jsonl")
	if err := perfStarts(ctx, root, p, srv.linux, bin, work); err != nil {
		return err
	}

	direct := sandboxStorageURL(p)
	upstream, err := url.Parse(direct)
	if err != nil {
		return err
	}
	s3, err := url.Parse(minioURL)
	if err != nil {
		return err
	}
	serveArgs := []string{"serve", "--delay", opts.delay.String(), "--upstream", upstream.Host, "--spans", spans,
		"--bucket-upstream", s3.Host, "--bucket-delay", opts.bucketDelay.String()}
	serve := exec.Command(bin, serveArgs...)
	if srv.linux != nil {
		// In the VM, beside the server, so the delayed round trips never
		// cross the VM's boundary. Postgres and MinIO publish their ports
		// on the VM's loopback, the same addresses as on the Mac.
		_, _ = dockerOutput(ctx, "rm", "-f", srv.linux.serve)
		serve = exec.Command("docker", append([]string{"run", "-i", "--rm", "--name", srv.linux.serve, "--network", "host",
			"-v", work + ":" + work, linuxPerfImage, "sandboxperf"}, serveArgs...)...)
	}
	serve.Stderr = os.Stderr
	// serve stops when its stdin closes, so it never outlives this target.
	// A process group of its own keeps Ctrl-C from stopping it first: the
	// server sends its last spans to it while the sandbox is put back.
	serve.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := serve.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := serve.StdoutPipe()
	if err != nil {
		return err
	}
	if err := serve.Start(); err != nil {
		return errors.Wrap(err, "start sandboxperf serve")
	}
	defer func() {
		_ = stdin.Close()
		_ = serve.Wait()
	}()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		return errors.Wrap(err, "sandboxperf serve did not start")
	}
	var addrs struct{ Collector, Proxy, Bucket string }
	if err := json.Unmarshal([]byte(line), &addrs); err != nil {
		return errors.Wrapf(err, "sandboxperf serve printed %q", line)
	}
	delayed, err := withHost(direct, addrs.Proxy)
	if err != nil {
		return err
	}

	// Put the sandbox back as it was: no perf block, the review data block
	// as `up` writes it, and the server restarted on them. It runs on a
	// context of its own, so it also runs after Ctrl-C. Mage exits 5
	// seconds after a Ctrl-C, so sandbox.env is put back first, with no
	// docker call: if the restart is cut off, `mage sandbox up` starts the
	// server on the right file. After a Linux run the restart first
	// copies the sandbox's data back from the volumes (putBackLinuxPerf,
	// in startServer), so a cut-off copy is finished by the next start.
	defer func() {
		fmt.Println("sandbox perf: putting the sandbox back")
		cerr := dropPerfEnv(p)
		if cerr == nil {
			cerr = restartSandboxServer(context.WithoutCancel(ctx), p)
		}
		if cerr != nil {
			cerr = errors.Wrap(cerr, "put the sandbox back (check sandbox.env, then `mage sandbox reload`)")
			if err == nil {
				err = cerr
			} else {
				fmt.Fprintln(os.Stderr, "sandbox perf:", cerr)
			}
			return
		}
		fmt.Println("sandbox perf: the sandbox is back as it was")
	}()

	passes := []struct{ name, dbURL, s3 string }{{"baseline", direct, minioURL}, {"delayed", delayed, "http://" + addrs.Bucket}}
	var actionFiles []string
	for _, pass := range passes {
		fmt.Printf("sandbox perf: %s pass (%d runs after a warm-up)\n", pass.name, opts.runs)
		if err := setEnvBlock(p.EnvFile, perfEnvMarker, perfEnvKeys, sandboxPerfEnv(addrs.Collector, pass.dbURL, pass.s3)); err != nil {
			return err
		}
		if err := srv.restart(ctx); err != nil {
			return err
		}
		script := []string{"--pass", pass.name,
			"--url", p.BaseURL(), "--ca", caFile, "--gs", filepath.Join(p.BinDir, "gs"),
			"--env-file", p.EnvFile, "--profiles", sandboxProfileName(p, ""),
			"--token", filepath.Join(p.UsersDir, defaultUser, "token"),
			"--repo", defaultUser + "/" + opts.repo, "--work", work}
		if srv.linux != nil {
			// The spans carry the VM's clock, the action windows the
			// Mac's: the script moves its windows onto the VM's.
			script = append(script, "--clock", "http://"+addrs.Collector+"/clock")
		}
		sandboxperf := func(sub string, args ...string) error {
			err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD(bin, append(append([]string{sub}, script...), args...)...))
			if ctx.Err() != nil {
				// After Ctrl-C cmd.Run reports success or a failed wait.
				err = errors.New("interrupted")
			}
			return err
		}
		out := filepath.Join(work, pass.name+".json")
		if err := sandboxperf("run", "--runs", strconv.Itoa(opts.runs), "--out", out); err != nil {
			return errors.Wrapf(err, "%s pass", pass.name)
		}
		actionFiles = append(actionFiles, out)
		if opts.coldRuns == 0 {
			continue
		}
		fmt.Printf("sandbox perf: %s pass, cold caches (%d runs, a restart before each action)\n", pass.name, opts.coldRuns)
		cold := filepath.Join(work, pass.name+"-cold.json")
		for run := 1; run <= opts.coldRuns; run++ {
			for _, action := range perfColdActions {
				args := []string{"--action", action, "--run", strconv.Itoa(run), "--from", out, "--out", cold}
				if err := sandboxperf("cold", append(args, "--prepare")...); err != nil {
					return errors.Wrapf(err, "%s pass, prepare %s", pass.name, action)
				}
				if err := srv.restartCold(ctx); err != nil {
					return err
				}
				if err := sandboxperf("cold", args...); err != nil {
					return errors.Wrapf(err, "%s pass, %s", pass.name, action)
				}
			}
		}
		actionFiles = append(actionFiles, cold)
	}
	// Stopping the server sends its last spans.
	if err := srv.stop(ctx); err != nil {
		return err
	}
	args := []string{"report", "--spans", spans, "--delay", opts.delay.String(), "--runs", strconv.Itoa(opts.runs),
		"--bucket-delay", opts.bucketDelay.String()}
	if opts.json != "" {
		args = append(args, "--json", opts.json)
	}
	if opts.spans != "" {
		b, err := os.ReadFile(spans)
		if err != nil {
			return err
		}
		if err := os.WriteFile(opts.spans, b, 0o600); err != nil {
			return err
		}
	}
	fmt.Println()
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD(bin, append(args, actionFiles...)...))
}

// perfStarts prints the hook stub's process starts on the machine the
// server runs on (sandboxperf starts), before the passes.
func perfStarts(ctx context.Context, root string, p Profile, l *linuxPerf, bin, work string) error {
	fmt.Println("sandbox perf: process starts, median ms")
	if l == nil {
		return cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD(bin, "starts",
			"--server", filepath.Join(p.BinDir, "gitstack-server"), "--work", work))
	}
	return cmd.Run(ctx, cmd.WithCMD("docker", "run", "--rm", linuxPerfImage,
		"sandboxperf", "starts", "--server", filepath.Join(p.BinDir, "gitstack-server"), "--work", "/tmp"))
}
