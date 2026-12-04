//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The perf block takes the database URL over while it runs, and dropping
// it leaves sandbox.env with the review data block's URL and no perf line.
func TestPerfBlockPutsTheSandboxBack(t *testing.T) {
	p := Profile{EnvFile: filepath.Join(t.TempDir(), "sandbox.env"), Port: 18481}
	orig := "GITSTACK_LISTEN=\"127.0.0.1:18481\"\n"
	if err := os.WriteFile(p.EnvFile, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setEnvLines(p.EnvFile, sandboxStorageEnv(p)); err != nil {
		t.Fatal(err)
	}
	if err := setEnvBlock(p.EnvFile, reviewDataEnvMarker, reviewDataEnvKeys, sandboxReviewDataEnv(p)); err != nil {
		t.Fatal(err)
	}
	before := read(t, p.EnvFile)

	proxied, err := withHost(sandboxStorageURL(p), "127.0.0.1:40000")
	if err != nil {
		t.Fatal(err)
	}
	if want := "postgres://gitstack:gitstack@127.0.0.1:40000/gitstack_sandbox_18481?sslmode=disable"; proxied != want {
		t.Fatalf("withHost = %s, want %s", proxied, want)
	}
	if err := setEnvBlock(p.EnvFile, perfEnvMarker, perfEnvKeys, sandboxPerfEnv("127.0.0.1:40001", proxied, "")); err != nil {
		t.Fatal(err)
	}
	body := read(t, p.EnvFile)
	if v, _ := readEnvValue(p.EnvFile, "GITSTACK_DATABASE_URL"); v != proxied || strings.Count(body, "GITSTACK_DATABASE_URL=") != 1 {
		t.Fatalf("while the perf block is on:\n%s", body)
	}
	if v, _ := readEnvValue(p.EnvFile, "GITSTACK_TELEMETRY_OTLP_ENDPOINT"); v != "127.0.0.1:40001" {
		t.Fatalf("telemetry endpoint = %q", v)
	}

	if err := dropPerfEnv(p); err != nil {
		t.Fatal(err)
	}
	if after := read(t, p.EnvFile); after != before {
		t.Fatalf("after the perf block:\n%s\nwant:\n%s", after, before)
	}
}

// The perf block also takes the bucket's endpoint over, and dropping it
// writes the storage block back as `up` wrote it.
func TestPerfBlockPutsTheStorageBack(t *testing.T) {
	root := t.TempDir()
	p := Profile{Root: root, ServerDir: filepath.Join(root, "server"), EnvFile: filepath.Join(root, "sandbox.env"), Port: 18481}
	if err := os.WriteFile(p.EnvFile, []byte("GITSTACK_LISTEN=\"127.0.0.1:18481\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setEnvLines(p.EnvFile, sandboxStorageEnv(p)); err != nil {
		t.Fatal(err)
	}
	if err := setEnvBlock(p.EnvFile, reviewDataEnvMarker, reviewDataEnvKeys, sandboxReviewDataEnv(p)); err != nil {
		t.Fatal(err)
	}
	before := read(t, p.EnvFile)
	if err := setEnvBlock(p.EnvFile, perfEnvMarker, perfEnvKeys, sandboxPerfEnv("127.0.0.1:40001", sandboxStorageURL(p), "http://127.0.0.1:40002")); err != nil {
		t.Fatal(err)
	}
	body := read(t, p.EnvFile)
	if v, _ := readEnvValue(p.EnvFile, "AWS_ENDPOINT_URL_S3"); v != "http://127.0.0.1:40002" || strings.Count(body, "AWS_ENDPOINT_URL_S3=") != 1 {
		t.Fatalf("while the perf block is on:\n%s", body)
	}
	if err := dropPerfEnv(p); err != nil {
		t.Fatal(err)
	}
	if after := read(t, p.EnvFile); after != before {
		t.Fatalf("after the perf block:\n%s\nwant:\n%s", after, before)
	}
	cache, err := coreCacheRoot(p)
	if err != nil || cache != filepath.Join(p.ServerDir, "storage-scratch", "core", "cache") {
		t.Fatalf("coreCacheRoot = %q, %v", cache, err)
	}
	p.Root = t.TempDir()
	if _, err := coreCacheRoot(p); err == nil {
		t.Fatal("coreCacheRoot accepted a cache root outside the sandbox")
	}
}

func TestPerfFlags(t *testing.T) {
	o, err := perfFlags(nil)
	if err != nil || o.delay != time.Millisecond || o.bucketDelay != 10*time.Millisecond || o.runs != 5 || o.coldRuns != 3 || o.json != "" ||
		o.repo != sandboxRepo || o.linux {
		t.Fatalf("defaults = %+v, %v", o, err)
	}
	o, err = perfFlags([]string{"--linux", "--repo", "fixture"})
	if err != nil || !o.linux || o.repo != "fixture" {
		t.Fatalf("--linux --repo fixture = %+v, %v", o, err)
	}
	o, err = perfFlags([]string{"--delay", "2ms", "--bucket-delay=20ms", "--runs=3", "--cold-runs", "0", "--json", "out.json"})
	if err != nil || o.delay != 2*time.Millisecond || o.bucketDelay != 20*time.Millisecond || o.runs != 3 || o.coldRuns != 0 || !filepath.IsAbs(o.json) {
		t.Fatalf("flags = %+v, %v", o, err)
	}
	for _, bad := range [][]string{{"--runs", "0"}, {"--cold-runs", "-1"}, {"--delay", "soon"}, {"--runs"}, {"--fast"}, {"--repo", "dev/fixture"}, {"--linux=yes"}} {
		if _, err := perfFlags(bad); err == nil {
			t.Errorf("perfFlags(%q) accepted", bad)
		}
	}
}

// The Linux server starts with the Mac server's environment, but not the
// site's dev root, since the checkout is not mounted in its container.
func TestContainerEnv(t *testing.T) {
	root := t.TempDir()
	p := Profile{IsSandbox: true, Root: filepath.Join(root, "dev", "sandbox"), EnvFile: filepath.Join(root, "sandbox.env"), Port: 18481}
	if err := os.WriteFile(p.EnvFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(containerEnv(p), "\n")
	for _, want := range []string{"GITSTACK_ENV_FILE=" + p.EnvFile, "GITSTACK_LISTEN=127.0.0.1:18481", sandboxServerEnv[0]} {
		if !strings.Contains(env, want) {
			t.Errorf("container env lacks %s:\n%s", want, env)
		}
	}
	if strings.Contains(env, siteDevRootEnv) || !strings.Contains(strings.Join(serverEnv(p), "\n"), siteDevRootEnv) {
		t.Errorf("the site's dev root: container env\n%s", env)
	}
}
