//go:build integration

// Package integration_test is the home for fast end-to-end tests that exercise
// `gs` and `gitstack-server` together. The suite builds the binaries once,
// boots one server, mints the suite users (alice, bob, carol, dave, eve),
// logs alice in, and shares that state across every test. Each test creates
// its own repo + clone so they don't collide.
//
// The suite is build-tagged `integration` so a plain `go test ./...` skips it:
// it spawns hundreds of gs, git and server processes and would otherwise run
// alongside every other package.
//
// Run with:    mage test integration   (or: go test -tags integration ./test/integration/...)
// Run a subset: go test -tags integration ./test/integration/ -run TestAmendMidStack
// Race detector: go test -tags integration -race ./test/integration/...
package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/login"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// Shared across all tests in the package. Populated by TestMain before any
// Test* runs. Read-only after TestMain returns.
var (
	binGS         string
	binServer     string
	serverURL     string // http://127.0.0.1:<port>
	apiRoot       string // serverURL + "/api/v1"
	aliceToken    string
	bobToken      string
	carolToken    string
	daveToken     string // unprivileged user for authz tests
	eveToken      string // unprivileged stranger for authz tests
	rootToken     string // site admin (minted with --admin) for admin-API tests
	aliceULID     string
	bobULID       string
	carolULID     string
	daveULID      string
	eveULID       string
	homeDir       string
	serverProcess *serverProc
)

// reviewDBURL is the suite's review database, which the suite server uses
// (reviewdata_test.go).
var reviewDBURL string

func TestMain(m *testing.M) {
	os.Exit(pgtest.Run(func(url string) int {
		reviewDBURL = url
		code, err := run(m)
		if err != nil {
			fmt.Fprintln(os.Stderr, "integration TestMain:", err)
			code = 1
		}
		return code
	}))
}

func run(m *testing.M) (int, error) {
	repoDir, err := repoRoot()
	if err != nil {
		return 0, err
	}
	var dataDir string

	// 0. One root for everything this run writes; see cleanup_test.go.
	// Sweep what earlier killed runs left behind, then point TMPDIR into the
	// root so t.TempDir and every child process's temp files land inside it.
	for _, dir := range sweepStaleSuiteDirs(os.TempDir(), time.Now()) {
		fmt.Fprintln(os.Stderr, "integration: removed stale suite dir", dir)
	}
	root, err := os.MkdirTemp("", suiteDirPrefix+"run-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(root)
	cleanupOnSignal(root)
	tmpDir := filepath.Join(root, "tmp")
	if err := os.Mkdir(tmpDir, 0o700); err != nil {
		return 0, err
	}
	os.Setenv("TMPDIR", tmpDir)
	outsideRepoDir = filepath.Join(root, "cwd")
	if err := os.Mkdir(outsideRepoDir, 0o700); err != nil {
		return 0, err
	}

	// 1. Build binaries once.
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		return 0, err
	}
	binGS = filepath.Join(binDir, "gs")
	binServer = filepath.Join(binDir, "gitstack-server")
	if out, err := exec.Command("go", "build", "-o", binGS, filepath.Join(repoDir, "cmd/gs")).CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build gs: %w\n%s", err, out)
	}
	if out, err := exec.Command("go", "build", "-o", binServer, filepath.Join(repoDir, "cmd/gitstack-server")).CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build gitstack-server: %w\n%s", err, out)
	}

	// 2. Isolated HOME for the whole suite.
	homeDir = filepath.Join(root, "home")
	if err := os.Mkdir(homeDir, 0o700); err != nil {
		return 0, err
	}
	os.Setenv("HOME", homeDir)
	if err := isolateGlobalGitConfig(homeDir); err != nil {
		return 0, err
	}
	os.Setenv("GIT_TERMINAL_PROMPT", "0")
	// Throwaway repos need no durability. core.fsync=none skips git's flushes
	// in the test-side git and gs processes; the server's own git scrubs GIT_*
	// and still syncs. Env-scoped config beats the GIT_CONFIG_GLOBAL=/dev/null
	// that helpers pin. Left alone if the caller already set one (mage test,
	// CI).
	if os.Getenv("GIT_CONFIG_COUNT") == "" {
		os.Setenv("GIT_CONFIG_COUNT", "1")
		os.Setenv("GIT_CONFIG_KEY_0", "core.fsync")
		os.Setenv("GIT_CONFIG_VALUE_0", "none")
	}
	// Keep binDir off PATH on purpose: hooks must use the absolute server
	// binary stamped into the bare repo, matching production-like installs.

	// 3-5. Reserve a port, write the server env file, mint the suite users and
	// start the server. All of it lives in one closure because losing the race
	// for the reserved port means redoing every step of it on another one; see
	// bootOnFreePort in serverboot_test.go.
	serverProcess, err = bootOnFreePort(func(port int) ([]string, string, error) {
		serverURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		apiRoot = serverURL + "/api/v1"
		envFile := filepath.Join(homeDir, "server.env")
		dataDir = suiteDataDir()
		envBody := strings.Join(append([]string{
			"GITSTACK_PUBLIC_URL=" + serverURL,
			"GITSTACK_LISTEN=" + fmt.Sprintf("127.0.0.1:%d", port),
			"GITSTACK_SOCKET=" + filepath.Join(dataDir, "server.sock"),
			"GITSTACK_SECRET_KEY=integration-test-secret-key",
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			// No demo repo: seeding is most of a cold boot and slows further
			// under load. boot_hook_socket_test.go covers boot-with-seeding.
			"GITSTACK_SEED_DEMO=false",
			// The CI connectors' tests (buildkite_test.go) run against the
			// server's own stand-in for Buildkite, and read lost builds
			// again within seconds rather than minutes.
			"GITSTACK_BUILDKITE_MODE=local",
			"GITSTACK_CI_POLL_INTERVAL=1s",
			// webhook_test.go's builder listens on this machine.
			"GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=true",
		}, append(reviewDataServerEnv(reviewDBURL), storageEnv(dataDir)...)...), "\n")
		if err := os.WriteFile(envFile, []byte(envBody), 0o600); err != nil {
			return nil, "", fmt.Errorf("write server env: %w", err)
		}
		os.Setenv("GITSTACK_ENV_FILE", envFile)

		// Mint users BEFORE serve, so the server sees them at startup. A
		// retry re-mints against the rewritten env file; the handles already
		// exist, so a second device token is simply also valid.
		var err error
		aliceToken, err = userAdd("alice", "alice@gitstack.test")
		if err != nil {
			return nil, "", fmt.Errorf("user add alice: %w", err)
		}
		bobToken, err = userAdd("bob", "bob@gitstack.test")
		if err != nil {
			return nil, "", fmt.Errorf("user add bob: %w", err)
		}
		carolToken, err = userAdd("carol", "carol@gitstack.test")
		if err != nil {
			return nil, "", fmt.Errorf("user add carol: %w", err)
		}
		// dave and eve are unprivileged: not seeded as collaborators by
		// newRepoAndClone, used by the authz tests to verify default-deny.
		daveToken, err = userAdd("dave", "dave@gitstack.test")
		if err != nil {
			return nil, "", fmt.Errorf("user add dave: %w", err)
		}
		eveToken, err = userAdd("eve", "eve@gitstack.test")
		if err != nil {
			return nil, "", fmt.Errorf("user add eve: %w", err)
		}
		// root is a site admin so the suite can exercise /api/v1/admin.
		rootToken, err = userAdd("root", "root@gitstack.test", "--admin")
		if err != nil {
			return nil, "", fmt.Errorf("user add root: %w", err)
		}

		// A nil env inherits this process's environment, which is how the
		// shared suite server is configured (GITSTACK_ENV_FILE, exported above).
		return nil, serverURL, nil
	})
	if err != nil {
		return 0, fmt.Errorf("server not ready: %w", err)
	}
	defer serverProcess.stop()

	// 6. Seed alice's local credentials directly. The integration suite
	//    writes the config file (and credential-helper) the same way
	//    BrowserHandshake would, just without the browser bounce.
	//    skipGitConfig=false so `git push` against the server finds the
	//    credential.
	if err := login.Persist(serverURL, aliceToken, false); err != nil {
		return 0, fmt.Errorf("seed alice creds: %w", err)
	}

	// 6a. Capture each user's ULID by calling /api/v1/me as them; we use the
	// ULIDs in collaborator-grant calls when seeding fixtures.
	aliceULID = fetchMyULID(aliceToken)
	bobULID = fetchMyULID(bobToken)
	carolULID = fetchMyULID(carolToken)
	daveULID = fetchMyULID(daveToken)
	eveULID = fetchMyULID(eveToken)
	if aliceULID == "" || bobULID == "" || carolULID == "" || daveULID == "" || eveULID == "" {
		return 0, fmt.Errorf("dev-minted bearer tokens rejected by /api/v1/me (alice=%q bob=%q carol=%q dave=%q eve=%q)",
			aliceULID, bobULID, carolULID, daveULID, eveULID)
	}

	release, err := useReviewDataHere(reviewDBURL)
	if err != nil {
		return 0, fmt.Errorf("review database: %w", err)
	}
	defer release()
	return m.Run(), nil
}

// --- bootstrap helpers ------------------------------------------------------

// isolateGlobalGitConfig points GIT_CONFIG_GLOBAL at home/.gitconfig, so
// every `git config --global` the suite runs (login.Persist below, `gs
// logout`, and the persist-gs-creds calls of tests that boot their own
// server) writes a file inside the suite root, never the developer's own
// global config. Each of those writes adds a credential.<url>.helper entry
// for a server that dies with the run. A config the caller already chose
// (mage test points GIT_CONFIG_GLOBAL at a test identity) is copied in, so
// what test-side git reads is unchanged.
func isolateGlobalGitConfig(home string) error {
	path := filepath.Join(home, ".gitconfig")
	var body []byte
	if src := os.Getenv("GIT_CONFIG_GLOBAL"); src != "" && src != os.DevNull {
		b, err := os.ReadFile(src)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read caller's GIT_CONFIG_GLOBAL: %w", err)
		}
		body = b
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("write suite global git config: %w", err)
	}
	return os.Setenv("GIT_CONFIG_GLOBAL", path)
}

// repoRoot is the main module's directory as go sees it. It is not git's
// top level: git resolves symlinks, and go keeps the path it was run from,
// so on CI, where the checkout is reached through a symlink, go build of a
// path under git's top level is "outside main module".
func repoRoot() (string, error) {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", fmt.Errorf("go env GOMOD: not in a module")
	}
	return filepath.Dir(gomod), nil
}

func userAdd(handle, email string, extra ...string) (string, error) {
	if email != "" {
		extra = append([]string{"--email", email}, extra...)
	}
	return mintToken(append(os.Environ(), "HOME="+homeDir), handle, extra...)
}

// fetchMyULID hits /api/v1/me with the supplied token and returns the
// authenticated user's ULID, or "" on any failure.
func fetchMyULID(token string) string {
	req, _ := http.NewRequest("GET", serverURL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return ""
	}
	var me struct {
		ULID string `json:"ulid"`
	}
	if json.NewDecoder(res.Body).Decode(&me) != nil {
		return ""
	}
	return me.ULID
}
