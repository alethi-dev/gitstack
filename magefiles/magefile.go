//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/pkg/errors"
	"go.uber.org/zap"
)

func init() { initLog() }

// withBoilerplate wraps a mage target with panic recovery, timing, and the
// os.Exit(0) that stops mage from interpreting trailing args (the subcommand
// and its operands) as additional targets.
func withBoilerplate(fn func(context.Context) error) (err error) {
	start := time.Now()
	defer func() {
		if r := recover(); r != nil {
			err = errors.Errorf("%s", r)
		}
		finish(start, err)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// os.Args: [mage-binary, <target>, <subcommand>, <operands...>]. A bare
	// `mage` invoking the Default target has no <target>, so guard the slice.
	var args []string
	if len(os.Args) > 2 {
		args = os.Args[2:]
	}
	return fn(WithConfig(ctx, args...))
}

func finish(start time.Time, err error) {
	// Help text and usage errors print verbatim — no stack trace, no timing.
	if ue, ok := err.(*usageError); ok {
		out := os.Stdout
		if ue.code != 0 {
			out = os.Stderr
		}
		fmt.Fprintln(out, ue.text)
		os.Exit(ue.code)
	}
	zap.S().Infof("elapsed: %s", time.Since(start))
	if err != nil {
		zap.S().Fatal(err)
	}
	os.Exit(0)
}

// Sandbox manages the ephemeral, no-auth, multi-user sandbox.
//
//	mage sandbox up|down|reload|reset|destroy|gc|status|logs|adduser <h>|rmuser <h>|agent <h>|users|perf|fixture
func Sandbox() error { return withBoilerplate(sandbox) }

// Dev manages the persistent dev environment (real dev GitHub App).
//
//	mage dev up|down|reload|status|logs
func Dev() error { return withBoilerplate(dev) }

// TLS inspects and renews the sandbox's local HTTPS certificate (mkcert).
//
//	mage tls status|renew
func TLS() error { return withBoilerplate(tlsTarget) }

// DB runs the local Postgres container the storage core tests use, and
// checks this tree's migrations against an older build.
//
//	mage db up|down|reset
//	mage db compat [<sha>] [--run <regex>] [--no-pages] [--keep]
func DB() error { return withBoilerplate(dbTarget) }

// Minio runs the local S3 (MinIO) container the S3 backend's tests use.
//
//	mage minio up|down|reset
func Minio() error { return withBoilerplate(minioTarget) }

// Storage runs the storage core's local end-to-end check and opens its
// database and bucket by hand.
//
//	mage storage e2e [go test args]
//	mage storage psql [--env prod] [query]
//	mage storage bucket [--env prod] [mc args]
func Storage() error { return withBoilerplate(storageTarget) }

// UI runs the UI/asset pipeline.
//
//	mage ui build|gen|vite|bundle-check|dev|test|e2e
func UI() error { return withBoilerplate(ui) }

// Design exports the design-system kit for claude.ai/design.
//
//	mage design kit [dir]
func Design() error { return withBoilerplate(design) }

// Deploy deploys a main commit to production through the deploy workflow
// and follows the run.
//
//	mage deploy [sha] [--rollback]
//	mage deploy status
func Deploy() error { return withBoilerplate(deployTarget) }

// Build builds the UI assets and the gs + gitstack-server binaries.
func Build() error { return withBoilerplate(buildAll) }

// Test runs the Go tests with capped parallelism.
//
//	mage test [unit|integration|all] [go test args]
func Test() error { return withBoilerplate(testAll) }

// Help lists every mage target and its subcommands. Bare `mage` runs it too.
func Help() error {
	return withBoilerplate(func(context.Context) error {
		return &usageError{text: overviewText()}
	})
}

// Default makes a bare `mage` (no target) print the overview instead of erroring.
var Default = Help
