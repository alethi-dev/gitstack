package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeServer is a gitstack-server main for the test's repo: check-config
// prints a result that reports what it saw, so the test can tell which
// environment the check got.
const fakeServer = `package main

import (
	"encoding/json"
	"os"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "check-config" {
		os.Exit(2)
	}
	res := map[string]any{"check": "gitstack-server check-config v1", "ok": true}
	switch {
	case os.Getenv("JOB_TOKEN") != "":
		res["ok"], res["error"] = false, "the check saw the job's own environment"
	case os.Getenv("GITSTACK_PUBLIC_URL") == "":
		res["ok"], res["error"] = false, "GITSTACK_PUBLIC_URL is required"
	case os.Getenv("GITSTACK_SECRET_KEY") == "" || os.Getenv("GITSTACK_STRIPE_SECRET_KEY") == "":
		// A rule that needs a sealed variable.
		res["ok"], res["error"] = false, "a sealed variable is unset"
	case os.Getenv("GITSTACK_REDIS_URL") != "":
		// A build that quotes a value in its message.
		res["ok"], res["error"] = false, "GITSTACK_REDIS_URL: bad " + os.Getenv("GITSTACK_REDIS_URL")
	}
	if _, err := os.Stat(".env"); err == nil {
		res["ok"], res["error"] = false, "the check ran next to a .env"
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	if res["ok"] == false {
		os.Exit(1)
	}
}
`

// oldServer is a build from before check-config: it prints its usage.
const oldServer = `package main

import "fmt"

func main() { fmt.Println("USAGE: gitstack-server [command]") }
`

// checkConfigMarkerFile marks a build with check-config, as the real
// cmd/gitstack-server/check_config.go does.
const checkConfigMarkerFile = "package main\n"

// serverHistory is a repo whose commits hold a gitstack-server with
// check-config (withCheck); one from before it (old); and, with
// check-config, one that does not build (broken), one that prints
// garbage and a panic (garbage) and one that hangs (hangs).
type serverCommits struct {
	repo                                   Repo
	withCheck, old, broken, garbage, hangs string
}

func serverHistory(t *testing.T) serverCommits {
	t.Helper()
	h := newHistory(t)
	dir := h.clone
	write := func(path, body string) {
		t.Helper()
		p := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, dir, "add", path)
	}
	var c serverCommits
	c.repo = Repo{Dir: dir, Remote: "origin", Branch: "main"}
	write("go.mod", "module example.com/fake\n\ngo 1.21\n")
	write("cmd/gitstack-server/main.go", oldServer)
	c.old = commit(t, dir, "old server")
	write("cmd/gitstack-server/main.go", fakeServer)
	write(checkConfigFile, checkConfigMarkerFile)
	write(".env", "GITSTACK_PUBLIC_URL=https://from-dotenv\n")
	c.withCheck = commit(t, dir, "server with check-config")
	write("cmd/gitstack-server/main.go", "package main\n\nimport (\"fmt\"; \"os\")\n\nfunc main() { fmt.Println(\"garbage\"); fmt.Fprintln(os.Stderr, \"panic: \" + os.Getenv(\"GITSTACK_SECRET_KEY\")); os.Exit(2) }\n")
	c.garbage = commit(t, dir, "garbage")
	write("cmd/gitstack-server/main.go", "package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n")
	c.hangs = commit(t, dir, "hangs")
	write("cmd/gitstack-server/main.go", "package main\n\nfunc main() { nope }\n")
	c.broken = commit(t, dir, "broken")
	return c
}

// The check builds the target commit's server and runs it with the
// variables alone, away from any .env; a build from before the check is
// found before any build; anything but a result is a failed check; a
// secret a build prints comes back redacted; the worktree is cleaned up.
func TestCheckTargetConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("builds Go programs")
	}
	c := serverHistory(t)
	repo := c.repo
	t.Setenv("JOB_TOKEN", "the-job-token")
	ctx := context.Background()

	// Railway never returns the sealed variables: the check assumes the
	// ones it did not return set, and says so.
	url := "https://gitstack.example"
	res, err := CheckTargetConfig(ctx, repo, c.withCheck, map[string]string{"GITSTACK_PUBLIC_URL": url, "GITSTACK_SECRET_KEY": "k"})
	if err != nil || !res.OK || len(res.NotChecked) != len(sealedVars)-1 || !strings.Contains(res.NotChecked[0], "GITSTACK_STRIPE_SECRET_KEY (sealed on Railway") ||
		strings.Contains(strings.Join(res.NotChecked, "\n"), "GITSTACK_SECRET_KEY (") {
		t.Fatalf("good settings: %+v, %v", res, err)
	}
	res, err = CheckTargetConfig(ctx, repo, c.withCheck, map[string]string{})
	if err != nil || res.OK || res.Error != "GITSTACK_PUBLIC_URL is required" {
		t.Fatalf("missing URL: %+v, %v", res, err)
	}
	res, err = CheckTargetConfig(ctx, repo, c.withCheck, map[string]string{"GITSTACK_PUBLIC_URL": url, "GITSTACK_REDIS_URL": "redis://u:hunter22@h"})
	if err != nil || res.OK || strings.Contains(res.Error, "hunter22") || res.Error != "GITSTACK_REDIS_URL: bad <GITSTACK_REDIS_URL>" {
		t.Fatalf("a quoted secret: %+v, %v", res, err)
	}
	// GITSTACK_ENV_FILE names a file on the server: left out, and said.
	res, err = CheckTargetConfig(ctx, repo, c.withCheck, map[string]string{"GITSTACK_PUBLIC_URL": url, "GITSTACK_ENV_FILE": "/data/prod.env"})
	if err != nil || !res.OK || len(res.NotChecked) != len(sealedVars)+1 || !strings.Contains(res.NotChecked[len(sealedVars)], "GITSTACK_ENV_FILE") {
		t.Fatalf("an env file: %+v, %v", res, err)
	}

	// A build from before the check is found without building: the
	// broken toolchain below would fail any build.
	t.Setenv("GOFLAGS", "-this-flag-breaks-go-build")
	if _, err := CheckTargetConfig(ctx, repo, c.old, map[string]string{"GITSTACK_SECRET_KEY": "k"}); !errors.Is(err, errNoConfigCheck) {
		t.Fatalf("an old build: err = %v", err)
	}
	t.Setenv("GOFLAGS", "")

	secret := map[string]string{"GITSTACK_SECRET_KEY": "the-production-secret"}
	if _, err := CheckTargetConfig(ctx, repo, c.garbage, secret); err == nil || errors.Is(err, errNoConfigCheck) ||
		!strings.Contains(err.Error(), "printed no result") || !strings.Contains(err.Error(), "panic: <GITSTACK_SECRET_KEY>") {
		t.Fatalf("garbage: err = %v", err)
	}
	old := checkTimeout
	checkTimeout = 2 * time.Second
	defer func() { checkTimeout = old }()
	if _, err := CheckTargetConfig(ctx, repo, c.hangs, secret); err == nil || !strings.Contains(err.Error(), "ran for more than") {
		t.Fatalf("a hang: err = %v", err)
	}
	if _, err := CheckTargetConfig(ctx, repo, c.broken, secret); err == nil || !strings.Contains(err.Error(), "go build") || errors.Is(err, errNoConfigCheck) {
		t.Fatalf("a build that fails: err = %v", err)
	}
	if wt := gitT(t, repo.Dir, "worktree", "list", "--porcelain"); strings.Count(wt, "worktree ") != 1 {
		t.Fatalf("worktrees left behind:\n%s", wt)
	}
}

// productionSeals is the variables production seals on Railway.
var productionSeals = []string{
	"GITSTACK_STRIPE_SECRET_KEY", "GITSTACK_STRIPE_WEBHOOK_SECRET",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
	"GITSTACK_CLOUDFLARE_ORIGIN_SECRET",
	"GITSTACK_GH_APP_CLIENT_SECRET", "GITSTACK_GH_APP_PRIVATE_KEY", "GITSTACK_GH_APP_WEBHOOK_SECRET",
	"GITSTACK_GH_CLIENT_SECRET",
	"GITSTACK_SECRET_KEY", "GITSTACK_SIGNING_KEY",
	"UPSTASH_REDIS_REST_TOKEN",
}

// A sealed variable Railway returned keeps its value; one it did not gets
// its placeholder, and is named in the result and in sealedCheckVar.
func TestWithSealed(t *testing.T) {
	got, filled, err := withSealed(map[string]string{"A": "1", "GITSTACK_STRIPE_WEBHOOK_SECRET": "whsec"})
	if err != nil || got["A"] != "1" || got["GITSTACK_STRIPE_WEBHOOK_SECRET"] != "whsec" || got["GITSTACK_STRIPE_SECRET_KEY"] != sealedPlaceholder ||
		len(filled) != len(sealedVars)-1 || filled[0] != "GITSTACK_STRIPE_SECRET_KEY" || slices.Contains(filled, "GITSTACK_STRIPE_WEBHOOK_SECRET") ||
		got[sealedCheckVar] != strings.Join(filled, ",") {
		t.Fatalf("withSealed = %v, %v, %v", got, filled, err)
	}
	if !strings.HasPrefix(got["GITSTACK_GH_APP_PRIVATE_KEY"], "-----BEGIN RSA PRIVATE KEY-----") {
		t.Fatal("the GitHub App key's placeholder is not an RSA key")
	}
	all := map[string]string{}
	for _, k := range sealedVars {
		all[k] = "v"
	}
	if got, filled, err := withSealed(all); err != nil || len(filled) != 0 || got[sealedCheckVar] != "" {
		t.Fatalf("every variable returned: %v, %v, %v", got, filled, err)
	}
	if strings.Join(sealedVars, " ") != strings.Join(productionSeals, " ") {
		t.Fatalf("sealedVars = %v; production seals %v (update both and the docs)", sealedVars, productionSeals)
	}
}

// prodShaped is production's shape of variables, with a throwaway value
// for every one it seals.
func prodShaped(t *testing.T) map[string]string {
	t.Helper()
	appKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	_, signingKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signingDER, err := x509.MarshalPKCS8PrivateKey(signingKey)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"TMPDIR":                            t.TempDir(),
		"GITSTACK_HOSTED":                   "true",
		"GITSTACK_PUBLIC_URL":               "https://gitstack.example",
		"GITSTACK_DATABASE_URL":             "postgres://u:dbpassword@db.invalid/x",
		"GITSTACK_OBJSTORE":                 "s3://bucket/prefix/",
		"GITSTACK_STORAGE_CACHE_BUDGET":     "3GiB",
		"AWS_REGION":                        "auto",
		"AWS_ACCESS_KEY_ID":                 "throwaway-access-key-id",
		"AWS_SECRET_ACCESS_KEY":             "throwaway-secret-access-key",
		"GITSTACK_TRUSTED_PROXIES":          "private",
		"GITSTACK_CLOUDFLARE_ORIGIN_SECRET": strings.Repeat("ab", 32),
		"GITSTACK_GH_CLIENT_ID":             "Iv1.client",
		"GITSTACK_GH_CLIENT_SECRET":         "throwaway-oauth-secret",
		"GITSTACK_GH_APP_ID":                "42",
		"GITSTACK_GH_APP_SLUG":              "gitstack-test",
		"GITSTACK_GH_APP_CLIENT_ID":         "Iv1.app",
		"GITSTACK_GH_APP_CLIENT_SECRET":     "throwaway-app-secret",
		"GITSTACK_GH_APP_PRIVATE_KEY":       string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(appKey)})),
		"GITSTACK_GH_APP_WEBHOOK_SECRET":    "throwaway-webhook-secret",
		"GITSTACK_SECRET_KEY":               "throwaway-secret-key",
		"GITSTACK_SIGN_COMMITS":             "true",
		"GITSTACK_SIGNING_FORMAT":           "ssh",
		"GITSTACK_SIGNING_KEY":              string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: signingDER})),
		"GITSTACK_STRIPE_SECRET_KEY":        "sk_test_throwaway",
		"GITSTACK_STRIPE_WEBHOOK_SECRET":    "whsec_throwaway",
		"GITSTACK_STRIPE_PRICE_PRO_MONTHLY": "price_monthly",
		"GITSTACK_STRIPE_PRICE_PRO_ANNUAL":  "price_annual",
		"UPSTASH_REDIS_REST_URL":            "https://upstash.example",
		"UPSTASH_REDIS_REST_TOKEN":          "throwaway-upstash-token",
	}
}

// This checkout's check-config passes production's shape of variables
// whatever Railway returns of the sealed ones: all, none, or all but any
// one (they are sealed one at a time, in any order, between deploys).
// Each one it did not return is reported as not checked.
func TestSealedVarsPassTheRealCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds gitstack-server")
	}
	bin := filepath.Join(t.TempDir(), "gitstack-server")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/gitstack-server")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/gitstack-server: %v\n%s", err, out)
	}
	check := func(name string, vars map[string]string, sealed []string) {
		t.Helper()
		res, err := runConfigCheck(context.Background(), bin, t.TempDir(), vars)
		if err != nil || !res.OK {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		var got []string
		for _, n := range res.NotChecked {
			if k, ok := strings.CutSuffix(n, " (sealed on Railway, so not returned; assumed set)"); ok {
				got = append(got, k)
			}
		}
		if strings.Join(got, " ") != strings.Join(sealed, " ") {
			t.Fatalf("%s: not checked %q, want %v", name, res.NotChecked, sealed)
		}
	}
	all := prodShaped(t)
	check("every one returned", all, nil)
	none := maps.Clone(all)
	for _, k := range sealedVars {
		delete(none, k)
	}
	check("none returned", none, sealedVars)
	for _, k := range sealedVars {
		vars := maps.Clone(all)
		delete(vars, k)
		check(k+" not returned", vars, []string{k})
		vars = maps.Clone(none)
		vars[k] = all[k]
		check("only "+k+" returned", vars, slices.DeleteFunc(slices.Clone(sealedVars), func(s string) bool { return s == k }))
	}
}

func TestBuildEnvDropsSecrets(t *testing.T) {
	got := strings.Join(buildEnv([]string{"PATH=/bin", "RAILWAY_TOKEN=r", "GITHUB_TOKEN=g", "ACTIONS_RUNTIME_TOKEN=a", "GOFLAGS=-mod=mod", "HOME=/h"}), " ")
	if got != "PATH=/bin GOFLAGS=-mod=mod HOME=/h" {
		t.Fatalf("build env %q", got)
	}
}

func TestCheckEnv(t *testing.T) {
	getenv := func(k string) string { return map[string]string{"PATH": "/bin", "HOME": "/h", "JOB_TOKEN": "x"}[k] }
	got := strings.Join(checkEnv(map[string]string{"A": "1", "HOME": "/data"}, getenv), " ")
	if got != "A=1 HOME=/data PATH=/bin" {
		t.Fatalf("env %q", got)
	}
}
