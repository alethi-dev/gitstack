//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

const (
	sandboxRepo   = "sandbox"
	sandboxBranch = "feature-sandbox-stack"
)

func sandbox(ctx context.Context) error {
	sub, rest := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("sandbox")
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "firstboot":
		return sandboxFirstBoot(ctx, root, rest)
	case "gc":
		return sandboxGC(ctx, root, rest)
	}
	p, err := resolveProfile("sandbox", root)
	if err != nil {
		return err
	}
	// Resolve the port baked into the env file at first `up`. 0 means the sandbox
	// has never been brought up in this worktree, so derive this worktree's port.
	port, err := resolveSandboxPort(p)
	if err != nil {
		return err
	}
	if port == 0 {
		if port, err = sandboxPort(root); err != nil {
			return err
		}
	}
	p.Port = port
	if p.Scheme, err = resolveSandboxScheme(p); err != nil {
		return err
	}
	if p.Host, err = resolveSandboxHost(p); err != nil {
		return err
	}
	var flags sandboxFlags
	if sub == "up" || sub == "reload" {
		if flags, err = parseSandboxFlags(rest); err != nil {
			return err
		}
	}
	switch sub {
	case "up":
		return sandboxUp(ctx, root, p, flags)
	case "down":
		_ = stopStripeListen(p)
		// A Linux perf run's server container too; its data volume stays
		// for the next start to copy back (putBackLinuxPerf).
		dropLinuxPerf(ctx, p, false)
		return stopServer(p)
	case "reload":
		if err := checkSandboxPort(p); err != nil {
			return err
		}
		want, err := sandboxDesiredScheme(ctx)
		if err != nil {
			return err
		}
		_ = stopStripeListen(p)
		if err := stopServer(p); err != nil {
			return err
		}
		if err := buildBinaries(ctx, root, p.BinDir); err != nil {
			return err
		}
		if err := switchSandboxOrigin(ctx, &p, want, flags.wantHost(p.Host)); err != nil {
			return err
		}
		if err := refreshUserProfiles(ctx, p); err != nil {
			return err
		}
		if err := applySandboxStorage(ctx, p); err != nil {
			return err
		}
		if err := applySandboxReviewData(ctx, p); err != nil {
			return err
		}
		if err := startSandboxServer(ctx, p); err != nil {
			return err
		}
		return finishSandboxStorage(ctx, root, p)
	case "reset":
		// A reset keeps the host choice.
		if p.Host == sandboxHostName {
			flags.localhost = 1
		}
		if err := sandboxDestroy(p); err != nil {
			return err
		}
		// The env is wiped, so re-derive the port (a legacy or overridden one
		// moves) and let sandboxUp choose the scheme afresh.
		if p.Port, err = sandboxPort(root); err != nil {
			return err
		}
		p.Scheme, p.Host = "", ""
		return sandboxUp(ctx, root, p, flags)
	case "destroy":
		if err := sandboxDestroy(p); err != nil {
			return err
		}
		fmt.Println("sandbox destroyed")
		return nil
	case "status":
		return sandboxStatus(p)
	case "logs":
		return cmd.Run(ctx, cmd.WithCMD("tail", "-f", p.LogFile))
	case "adduser":
		return sandboxAddUser(ctx, p, rest)
	case "rmuser":
		return sandboxRmUser(ctx, p, rest)
	case "agent":
		return sandboxAgent(ctx, p, rest)
	case "users":
		return sandboxStatus(p)
	case "perf":
		return sandboxPerf(ctx, root, p, rest)
	case "fixture":
		return sandboxFixture(ctx, root, p, rest)
	default:
		return unknownSub("sandbox", sub)
	}
}

func sandboxUp(ctx context.Context, root string, p Profile, flags sandboxFlags) error {
	want, err := sandboxDesiredScheme(ctx)
	if err != nil {
		return err
	}
	wantHost := flags.wantHost(p.Host)
	// Idempotent: already running → reprint and return. A running sandbox whose
	// scheme no longer matches (mkcert installed or removed, TLS toggled), whose
	// host is asked to change (--localhost), or whose storage lines are out of
	// date (a server started before the core was the only storage), is stopped
	// here and restarted below.
	storageSwitch := !sandboxStorageLinesCurrent(p)
	hostSwitch := p.Host != "" && p.Host != wantHost
	if serverAlive(p) {
		if (p.Scheme == "" || p.Scheme == want) && !storageSwitch && !hostSwitch {
			if err := refreshUserProfiles(ctx, p); err != nil {
				return err
			}
			fmt.Println("sandbox already up")
			return sandboxStatus(p)
		}
		_ = stopStripeListen(p)
		if err := stopServer(p); err != nil {
			return err
		}
	}
	// Check before anything mints users: those write the port-named auth
	// profiles, which would clobber the identities of whoever holds the port.
	if err := checkSandboxPort(p); err != nil {
		return err
	}
	for _, d := range []string{p.ServerDir, p.GitHubDir, p.UsersDir, p.CheckoutDir, p.BinDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := buildBinaries(ctx, root, p.BinDir); err != nil {
		return err
	}
	// Write the env file once (fresh up / reset). Preserve an existing one so its
	// generated GITSTACK_SECRET_KEY stays stable across restarts — a new key would
	// not decrypt data already written under the old one. The chosen port is baked
	// into GITSTACK_LISTEN / PUBLIC_URL / GH_APP_SETUP_URL here, and so is the
	// scheme: https (with mkcert certificate paths) when TLS is available. An
	// existing env whose scheme no longer matches is switched in place.
	if _, err := os.Stat(p.EnvFile); os.IsNotExist(err) {
		p.Scheme, p.Host = want, wantHost
		if want == "https" {
			if _, err := ensureSandboxCert(ctx, p, false); err != nil {
				return err
			}
		}
		key, kerr := newSecretKey()
		if kerr != nil {
			return kerr
		}
		if err := os.WriteFile(p.EnvFile, []byte(renderSandboxEnv(p, key)), 0o600); err != nil {
			return errors.Wrap(err, "write sandbox env")
		}
	} else if err := switchSandboxOrigin(ctx, &p, want, wantHost); err != nil {
		return err
	}
	if err := applySandboxStorage(ctx, p); err != nil {
		return err
	}
	if err := applySandboxReviewData(ctx, p); err != nil {
		return err
	}
	// Already seeded (brought `down`, or its server died): restart it with its
	// state intact. Re-seeding would fail at `gs repo create` on the existing
	// repo, and the users and their profiles are already minted (refreshed
	// here, so they follow the current base URL and mkcert CA).
	if _, err := os.Stat(p.StateFile); err == nil {
		if err := refreshUserProfiles(ctx, p); err != nil {
			return err
		}
		if err := writeWrappers(p); err != nil {
			return err
		}
		if err := startSandboxServer(ctx, p); err != nil {
			return err
		}
		if err := finishSandboxStorage(ctx, root, p); err != nil {
			return err
		}
		return sandboxStatus(p)
	}
	if err := seedFakeGitHub(ctx, p); err != nil {
		return err
	}
	if err := writeWrappers(p); err != nil {
		return err
	}
	// Default user first (owner), so persist-gs-creds + repo create run as dev.
	if err := addUser(ctx, p, sandboxRepo, "dev", "owner"); err != nil {
		return err
	}
	if err := startSandboxServer(ctx, p); err != nil {
		return err
	}
	if err := finishSandboxStorage(ctx, root, p); err != nil {
		return err
	}
	// Create the repo as dev, make it public, seed main + stack.
	if err := gsAs(ctx, p, "dev", p.CheckoutDir, "repo", "create", sandboxRepo); err != nil {
		return errors.Wrap(err, "gs repo create")
	}
	devTok, _ := os.ReadFile(filepath.Join(p.UsersDir, "dev", "token"))
	api := newAPIClient(p.BaseURL(), trim(devTok))
	if err := api.setVisibility(ctx, "dev", sandboxRepo, "public"); err != nil {
		return err
	}
	if err := pushSeedMain(ctx, p, sandboxRepo); err != nil {
		return err
	}
	// dev2 (writer) + dev3 (reader) via the shared path.
	if err := addUser(ctx, p, sandboxRepo, "dev2", "writer"); err != nil {
		return err
	}
	if err := addUser(ctx, p, sandboxRepo, "dev3", "reader"); err != nil {
		return err
	}
	bottomID, topID, err := seedStack(ctx, p, sandboxRepo, sandboxBranch)
	if err != nil {
		return err
	}
	// dev2 as reviewer on both reviews.
	dev2Tok, _ := os.ReadFile(filepath.Join(p.UsersDir, "dev2", "token"))
	dev2ULID, err := newAPIClient(api.baseURL, trim(dev2Tok)).me(ctx)
	if err != nil {
		return err
	}
	for _, id := range []string{bottomID, topID} {
		if err := api.addReviewer(ctx, "dev", sandboxRepo, id, dev2ULID); err != nil {
			return err
		}
	}
	if err := smokeCheckRefs(ctx, p, sandboxRepo, sandboxBranch, bottomID, topID); err != nil {
		return err
	}
	st := State{
		Port: p.Port, Repo: sandboxRepo, Branch: sandboxBranch,
		ServerPID: mustPID(p), UIURL: p.BaseURL(),
		Users: []UserInfo{
			{Handle: "dev", Role: "owner"}, {Handle: "dev2", Role: "writer"}, {Handle: "dev3", Role: "reader"},
		},
	}
	if err := writeState(p.StateFile, st); err != nil {
		return err
	}
	return sandboxStatus(p)
}

// startSandboxServer starts the sandbox server and its sidecars and waits
// until it answers: the shared tail of `up` and `reload`.
func startSandboxServer(ctx context.Context, p Profile) error {
	if err := startServer(ctx, p); err != nil {
		return err
	}
	if err := waitHealthy(ctx, p.Port, p.LogFile, 30*time.Second); err != nil {
		return err
	}
	if err := checkSandboxTLSTrust(ctx, p); err != nil {
		return err
	}
	return startStripeListen(ctx, p)
}

// checkSandboxPort refuses to start this sandbox while another process holds
// its port. waitHealthy only dials the port, so starting anyway would report a
// peer's server as healthy and then seed and drive the wrong sandbox.
func checkSandboxPort(p Profile) error {
	if serverAlive(p) || portIsFree(p.Port) {
		return nil
	}
	return errors.Errorf("sandbox port %d is held by another process (a stale server or another "+
		"worktree's sandbox); stop it, or move this sandbox with `%s=<port> mage sandbox reset`",
		p.Port, sandboxPortEnv)
}

// sandboxDestroy stops the server and removes everything this sandbox created:
// its state tree under dev/sandbox, its auth profiles in ~/.config/gs, and
// the git credential helpers those profiles added to the global git config.
func sandboxDestroy(p Profile) error {
	_ = stopStripeListen(p)
	if err := stopServer(p); err != nil {
		return err
	}
	dropLinuxPerf(context.Background(), p, true)
	if err := dropSandboxStorage(context.Background(), p); err != nil {
		return err
	}
	if err := removeSandboxProfiles(p); err != nil {
		return err
	}
	if err := removeSandboxGitHelpers(p); err != nil {
		return errors.Wrap(err, "remove the sandbox's git credential helpers")
	}
	return errors.Wrap(os.RemoveAll(p.Root), "wipe sandbox state")
}

func mustPID(p Profile) int { pid, _ := readPID(p.PIDFile); return pid }

func sandboxStatus(p Profile) error {
	st, err := readState(p.StateFile)
	if err != nil {
		fmt.Println("sandbox: not up (run `mage sandbox up`)")
		return nil
	}
	alive := serverAlive(p)
	// Prefer the live pid from the pid file (reload restarts the server without
	// rewriting state.json); fall back to the last-known pid when stopped.
	pid := st.ServerPID
	if livePID, perr := readPID(p.PIDFile); perr == nil {
		pid = livePID
	}
	fmt.Printf("sandbox: %s  (server %s, pid %d)\n", boolUpDown(alive), p.LogFile, pid)
	fmt.Printf("  url:    %s/login\n", st.UIURL)
	fmt.Printf("  repo:   dev/%s  branch %s\n", st.Repo, st.Branch)
	fmt.Println("  users:")
	for _, u := range st.Users {
		fmt.Printf("    %-6s %-7s profile: %-20s token: %s\n", u.Handle, u.Role,
			sandboxProfileName(p, u.Handle), filepath.Join(p.UsersDir, u.Handle, "token"))
	}
	fmt.Printf("  act as a user: ./dev/sandbox/gs-as <handle> <gs args...>\n")
	if sandboxReviewDataOn(p) {
		fmt.Printf("  review data: postgres (database %s)\n", sandboxStorageDB(p))
	}
	fmt.Printf("  storage: core, Postgres and the bucket are the truth (database %s, s3://%s/%s); "+
		"./dev/sandbox/gsadmin storage status\n",
		sandboxStorageDB(p), sandboxBucket, sandboxStoragePrefix(p))
	if stripeCreds(p).SecretKey != "" {
		fmt.Printf("  stripe: %s  (forwarder -> /hooks/stripe, log %s)\n",
			boolUpDown(stripeListenAlive(p)), stripeListenLogFile(p))
	}
	return nil
}

func sandboxAddUser(ctx context.Context, p Profile, rest []string) error {
	if len(rest) < 1 {
		return errors.New("usage: mage sandbox adduser <handle> [role]")
	}
	handle := rest[0]
	role := "writer"
	if len(rest) > 1 {
		role = rest[1]
	}
	if err := addUser(ctx, p, sandboxRepo, handle, role); err != nil {
		return err
	}
	// Update state.json users list.
	st, _ := readState(p.StateFile)
	st.Users = append(st.Users, UserInfo{Handle: handle, Role: role})
	if err := writeState(p.StateFile, st); err != nil {
		return err
	}
	fmt.Printf("added %s (%s); token: %s\n", handle, role, filepath.Join(p.UsersDir, handle, "token"))
	return nil
}

func sandboxAgent(ctx context.Context, p Profile, rest []string) error {
	if len(rest) < 1 {
		return errors.New("usage: mage sandbox agent <handle>")
	}
	handle := rest[0]
	if err := addAgentToken(ctx, p, handle); err != nil {
		return err
	}
	fmt.Printf("agent token for %s: %s\n  act as it: ./dev/sandbox/gs-as %s <gs args...>\n",
		handle, filepath.Join(p.UsersDir, handle, agentTokenFile), agentProfileHandle(handle))
	return nil
}

func sandboxRmUser(ctx context.Context, p Profile, rest []string) error {
	if len(rest) < 1 {
		return errors.New("usage: mage sandbox rmuser <handle>")
	}
	handle := rest[0]
	if err := rmUser(ctx, p, sandboxRepo, handle); err != nil {
		return err
	}
	st, _ := readState(p.StateFile)
	kept := st.Users[:0]
	for _, u := range st.Users {
		if u.Handle != handle {
			kept = append(kept, u)
		}
	}
	st.Users = kept
	return writeState(p.StateFile, st)
}

// removeSandboxProfiles deletes every auth profile this sandbox instance
// minted (sandbox-<port>-*) from the real ~/.config/gs/profiles, so a reset
// doesn't strand dead identities in `gs auth list`. A sandbox that never
// came up (port 0) has minted nothing.
func removeSandboxProfiles(p Profile) error {
	if p.Port == 0 {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	dir := filepath.Join(home, ".config", "gs", "profiles")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.Wrap(err, "list gs profiles")
	}
	prefix := fmt.Sprintf("sandbox-%d-", p.Port)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return errors.Wrapf(err, "remove auth profile %s", e.Name())
		}
	}
	return nil
}
