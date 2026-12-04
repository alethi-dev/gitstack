// Command sandboxperf is the local delay test of
// docs/design/2026-10-24-storage-performance.md: `mage sandbox perf`
// runs it against a worktree's sandbox. It is a dev tool, built only by
// that target.
//
//	sandboxperf serve   the OTLP collector and the Postgres and bucket delay proxies
//	sandboxperf run     one pass of the scripted user actions
//	sandboxperf cold    one cold-cache action (the storage core)
//	sandboxperf report  both passes side by side, from the collector's spans
//	sandboxperf fixture the production-shaped repo (fixture.go), once per sandbox
//	sandboxperf starts  the commit step's hook stub, its process starts alone
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sandboxperf:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sandboxperf serve|run|cold|report|fixture|starts [flags]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:])
	case "run":
		return runPass(ctx, args[1:])
	case "cold":
		return coldAction(ctx, args[1:])
	case "report":
		return report(args[1:])
	case "fixture":
		return fixture(ctx, args[1:])
	case "starts":
		return starts(ctx, args[1:])
	default:
		return fmt.Errorf("unknown subcommand %q (want serve, run, cold, report, fixture or starts)", args[0])
	}
}

// serve runs the collector and the proxies until it is signalled or its
// stdin closes (the mage target holds it open, so they stop with it),
// and prints their addresses as one JSON line once all listen. The
// bucket proxy runs only with --bucket-upstream (a sandbox with the
// storage on), in front of the bucket's S3 endpoint.
func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	collectorAddr := fs.String("collector", "127.0.0.1:0", "OTLP/HTTP listen address")
	proxyAddr := fs.String("proxy", "127.0.0.1:0", "Postgres proxy listen address")
	upstream := fs.String("upstream", "127.0.0.1:5432", "the Postgres the proxy forwards to")
	delay := fs.Duration("delay", time.Millisecond, "delay each way")
	bucketUpstream := fs.String("bucket-upstream", "", "the S3 endpoint (host:port) the bucket proxy forwards to; none without it")
	bucketDelay := fs.Duration("bucket-delay", 10*time.Millisecond, "the bucket proxy's delay each way")
	spansPath := fs.String("spans", "", "file the kept spans are appended to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *spansPath == "" {
		return fmt.Errorf("serve: --spans is required")
	}
	col, err := newCollector(*spansPath)
	if err != nil {
		return err
	}
	defer col.Close()
	ln, err := net.Listen("tcp", *collectorAddr)
	if err != nil {
		return err
	}
	// /clock answers this machine's time, so a script on another machine
	// (the Mac, when the server runs in a Linux VM) can put its action
	// windows on the spans' clock (measureClock).
	mux := http.NewServeMux()
	mux.Handle("/", col)
	mux.HandleFunc("/clock", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, time.Now().UnixNano())
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	px, err := listenProxy(*proxyAddr, *upstream, *delay)
	if err != nil {
		return err
	}
	defer px.Close()
	addrs := map[string]string{"collector": ln.Addr().String(), "proxy": px.Addr()}
	if *bucketUpstream != "" {
		bx, err := listenProxy("127.0.0.1:0", *bucketUpstream, *bucketDelay)
		if err != nil {
			return err
		}
		defer bx.Close()
		addrs["bucket"] = bx.Addr()
	}

	line, _ := json.Marshal(addrs)
	fmt.Println(string(line))

	stdinClosed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(stdinClosed)
	}()
	select {
	case <-ctx.Done():
	case <-stdinClosed:
	}
	return nil
}

// scriptFlags are the flags run and cold share: where the sandbox is and
// who acts.
func scriptFlags(fs *flag.FlagSet, cfg *scriptConfig) {
	fs.StringVar(&cfg.baseURL, "url", "", "the sandbox's base URL")
	fs.StringVar(&cfg.caFile, "ca", "", "CA file for an https sandbox")
	fs.StringVar(&cfg.gsBin, "gs", "", "the sandbox's gs binary")
	fs.StringVar(&cfg.envFile, "env-file", "", "the sandbox's sandbox.env")
	fs.StringVar(&cfg.profiles, "profiles", "", "gs auth profile prefix, sandbox-<port>-")
	fs.StringVar(&cfg.tokenFile, "token", "", "the owner's API token file")
	fs.StringVar(&cfg.owner, "owner", "dev", "the user who pushes, reads and lands")
	fs.StringVar(&cfg.reviewer, "reviewer", "dev2", "the user who comments and approves")
	fs.StringVar(&cfg.repo, "repo", "dev/sandbox", "the repo, <ns>/<name>")
	fs.StringVar(&cfg.workDir, "work", "", "scratch folder for the clone")
	fs.StringVar(&cfg.pass, "pass", passBaseline, "pass name: baseline or delayed")
	fs.StringVar(&cfg.clockURL, "clock", "", "the collector's /clock, when the server runs on another clock (a VM)")
}

func runPass(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var cfg scriptConfig
	scriptFlags(fs, &cfg)
	fs.IntVar(&cfg.runs, "runs", 5, "runs to measure, after one warm-up run")
	out := fs.String("out", "", "file the action timings are written to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if cfg.baseURL == "" || cfg.gsBin == "" || cfg.workDir == "" || *out == "" {
		return fmt.Errorf("run: --url, --gs, --work and --out are required")
	}
	actions, err := runScript(ctx, cfg)
	if err != nil {
		return err
	}
	return writeActions(*out, actions)
}

func writeActions(path string, actions []actionRun) error {
	b, err := json.MarshalIndent(actions, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// coldAction runs one cold-cache action (runCold) and appends its timing
// to --out.
func coldAction(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("cold", flag.ContinueOnError)
	var cfg scriptConfig
	scriptFlags(fs, &cfg)
	action := fs.String("action", "", "the cold-cache action: "+strings.Join(coldActions, ", "))
	run := fs.Int("run", 1, "the run's number")
	from := fs.String("from", "", "the pass's action file, for the review the cold review page loads")
	prepare := fs.Bool("prepare", false, "only ready the action, before the restart")
	out := fs.String("out", "", "action file the timing is appended to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if cfg.baseURL == "" || cfg.gsBin == "" || cfg.workDir == "" || *action == "" || (!*prepare && *out == "") {
		return fmt.Errorf("cold: --url, --gs, --work, --action and --out are required")
	}
	got, err := runCold(ctx, cfg, *action, *run, *from, *prepare)
	if err != nil || *prepare {
		return err
	}
	var have []actionRun
	if b, rerr := os.ReadFile(*out); rerr == nil {
		if err := json.Unmarshal(b, &have); err != nil {
			return fmt.Errorf("%s: %w", *out, err)
		}
	}
	return writeActions(*out, append(have, got...))
}

// report reads the collector's spans and the passes' action timings
// (the operands) and prints the table, and with --json writes the
// results too.
func report(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	spansPath := fs.String("spans", "", "the collector's span file")
	jsonOut := fs.String("json", "", "also write the results here as JSON")
	delay := fs.Duration("delay", time.Millisecond, "the delayed pass's delay each way, for the header")
	bucketDelay := fs.Duration("bucket-delay", 0, "the delayed pass's bucket delay each way, for the header; 0 when the bucket was not delayed")
	runs := fs.Int("runs", 0, "runs per pass, for the header")
	if err := fs.Parse(args); err != nil {
		return err
	}
	spans, err := readSpans(*spansPath)
	if err != nil {
		return err
	}
	var actions []actionRun
	for _, path := range fs.Args() {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var as []actionRun
		if err := json.Unmarshal(b, &as); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		actions = append(actions, as...)
	}
	results := summarize(actions, spans)
	delayed := fmt.Sprintf("%s each way on every Postgres round trip", *delay)
	if *bucketDelay > 0 {
		delayed += fmt.Sprintf(" and %s each way on every bucket call", *bucketDelay)
	}
	fmt.Printf("Medians of %d runs per pass. Each cell: baseline → %s (difference).\n\n", *runs, delayed)
	writeTable(os.Stdout, results)
	fmt.Println()
	writeSteps(os.Stdout, results)
	if *jsonOut == "" {
		return nil
	}
	b, err := json.MarshalIndent(map[string]any{
		"date":         time.Now().UTC().Format(time.RFC3339),
		"delay":        delay.String(),
		"bucket_delay": bucketDelay.String(),
		"runs":         *runs,
		"actions":      results,
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*jsonOut, append(b, '\n'), 0o644)
}
