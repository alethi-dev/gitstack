//go:build mage

package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// The local Postgres for the cloud storage core
// (docs/design/2026-10-17-cloud-storage.md, "Local first"): one postgres:17
// container under the owner's Colima docker, shared by every worktree. Tests
// make a database of their own per package on it (internal/storage/pgtest),
// so worktrees never see each other's rows.
const (
	dbContainer = "gitstack-pg"
	dbVolume    = "gitstack-pg-data"
	dbImage     = "postgres:17"
	dbUser      = "gitstack"
	dbPassword  = "gitstack"
	// dbURL is the default of GITSTACK_TEST_DATABASE_URL and
	// GITSTACK_DATABASE_URL. Keep it in step with pgtest.DefaultURL.
	dbURL = "postgres://gitstack:gitstack@127.0.0.1:5432/gitstack?sslmode=disable"
)

// dbTarget dispatches `mage db <sub>`.
func dbTarget(ctx context.Context) error {
	sub, rest := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("db")
	case "up":
		return dbUp(ctx)
	case "compat":
		return dbCompat(ctx, rest)
	case "down", "reset":
		force := false
		for _, a := range rest {
			if a != "--force" {
				return errors.Errorf("mage db %s: unknown argument %q (the only one is --force)", sub, a)
			}
			force = true
		}
		if !force {
			if err := dbRefuseWithPeers(ctx, sub); err != nil {
				return err
			}
		}
		if sub == "down" {
			return dbDown(ctx)
		}
		return dbReset(ctx)
	default:
		return unknownSub("db", sub)
	}
}

// dbRefuseWithPeers fails while clients are connected to gitstack-pg's
// databases, except this worktree's own sandbox databases: every
// worktree's tests and sandboxes share the container, and stopping it
// takes them all down mid-run. The error names each database in use.
func dbRefuseWithPeers(ctx context.Context, sub string) error {
	if err := dockerReachable(ctx); err != nil {
		return err
	}
	if state, err := dbContainerState(ctx); err != nil || state != "running" {
		return err
	}
	out, err := dockerOutput(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-tA", "-F", "\t", "-c",
		`SELECT datname, count(*) FROM pg_stat_activity
		WHERE backend_type = 'client backend' AND datname IS NOT NULL AND pid <> pg_backend_pid()
		GROUP BY datname ORDER BY count(*) DESC, datname`)
	if err != nil {
		return err
	}
	peers, total := dbPeers(out, ownSandboxDBs(ctx))
	if len(peers) == 0 {
		return nil
	}
	return errors.Errorf("db: refusing to %s %s: %d clients are connected to databases this worktree does not own, "+
		"which other worktrees' tests and sandboxes use: %s. Wait for them to finish, or pass --force to %s it anyway",
		sub, dbContainer, total, strings.Join(peers, ", "), sub)
}

// dbPeers reads psql's "<database>\t<clients>" lines into "<database>
// (<clients>)" entries and their client total, leaving out the databases
// in own.
func dbPeers(out string, own map[string]bool) ([]string, int) {
	var peers []string
	total := 0
	for _, line := range strings.Split(out, "\n") {
		name, count, ok := strings.Cut(line, "\t")
		if !ok || own[name] {
			continue
		}
		n, _ := strconv.Atoi(count)
		total += n
		peers = append(peers, fmt.Sprintf("%s (%s)", name, count))
	}
	return peers, total
}

// ownSandboxDBs is the databases of this worktree's sandbox and first-boot
// sandbox, the ones a `mage db down` from here may cut off.
func ownSandboxDBs(ctx context.Context) map[string]bool {
	own := map[string]bool{}
	root, err := repoRoot(ctx)
	if err != nil {
		return own
	}
	sandbox, err := resolveProfile("sandbox", root)
	if err != nil {
		return own
	}
	for _, p := range []Profile{sandbox, firstBootProfile(root)} {
		if port, err := resolveSandboxPort(p); err == nil && port != 0 {
			p.Port = port
			own[sandboxStorageDB(p)] = true
		}
	}
	return own
}

// dbUp starts the container, creating it and its volume on first use, and
// waits until Postgres accepts connections. Idempotent.
func dbUp(ctx context.Context) error {
	if err := dockerReachable(ctx); err != nil {
		return err
	}
	state, err := dbContainerState(ctx)
	if err != nil {
		return err
	}
	switch state {
	case "running":
	case "":
		// fsync and friends are off: this database holds test and sandbox
		// rows only, and losing them on a VM crash costs a rerun.
		err = docker(ctx, "run", "--detach", "--name", dbContainer,
			"--publish", "127.0.0.1:5432:5432",
			"--volume", dbVolume+":/var/lib/postgresql/data",
			"--env", "POSTGRES_USER="+dbUser,
			"--env", "POSTGRES_PASSWORD="+dbPassword,
			"--env", "POSTGRES_DB="+dbUser,
			dbImage,
			"-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off",
			"-c", "max_connections=300")
	default:
		err = docker(ctx, "start", dbContainer)
	}
	if err != nil {
		return err
	}
	if err := waitForPostgres(ctx); err != nil {
		return err
	}
	fmt.Printf("db: %s is up (%s)\n  GITSTACK_TEST_DATABASE_URL / GITSTACK_DATABASE_URL default: %s\n", dbContainer, dbImage, dbURL)
	return nil
}

// dbDown stops and removes the container. The volume, and so the data,
// stays; `mage db reset` removes it too.
func dbDown(ctx context.Context) error {
	if err := dockerReachable(ctx); err != nil {
		return err
	}
	state, err := dbContainerState(ctx)
	if err != nil {
		return err
	}
	if state == "" {
		fmt.Printf("db: %s is not running\n", dbContainer)
		return nil
	}
	if err := docker(ctx, "rm", "--force", dbContainer); err != nil {
		return err
	}
	fmt.Printf("db: %s stopped (volume %s kept)\n", dbContainer, dbVolume)
	return nil
}

// dbReset removes the container and its volume, then starts a fresh one.
func dbReset(ctx context.Context) error {
	if err := dbDown(ctx); err != nil {
		return err
	}
	if out, err := dockerOutput(ctx, "volume", "ls", "--quiet", "--filter", "name=^"+dbVolume+"$"); err != nil {
		return err
	} else if out != "" {
		if err := docker(ctx, "volume", "rm", dbVolume); err != nil {
			return err
		}
	}
	return dbUp(ctx)
}

// dockerReachable fails with the fix when the docker daemon (Colima's VM)
// is not answering.
func dockerReachable(ctx context.Context) error {
	if _, err := dockerOutput(ctx, "info", "--format", "{{.ServerVersion}}"); err != nil {
		return errors.Errorf("docker is not reachable (%v): run `colima start`, then retry", err)
	}
	return nil
}

// dbContainerState is the Postgres container's docker state.
func dbContainerState(ctx context.Context) (string, error) { return containerState(ctx, dbContainer) }

// containerState is a container's docker state ("running", "exited",
// ...), or "" when there is no such container.
func containerState(ctx context.Context, name string) (string, error) {
	out, err := dockerOutput(ctx, "ps", "--all", "--filter", "name=^"+name+"$", "--format", "{{.State}}")
	if err != nil {
		return "", err
	}
	return out, nil
}

// waitForPostgres polls pg_isready inside the container. A first start
// initializes the data directory, which takes a few seconds.
func waitForPostgres(ctx context.Context) error {
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, err := dockerOutput(ctx, "exec", dbContainer, "pg_isready", "--quiet", "--host", "127.0.0.1", "--username", dbUser)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.Errorf("postgres in %s not ready after 60s: %v (see `docker logs %s`)", dbContainer, err, dbContainer)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func docker(ctx context.Context, args ...string) error {
	_, err := dockerOutput(ctx, args...)
	return err
}

// dockerOutput runs docker and returns its trimmed stdout; a failure
// carries docker's stderr.
func dockerOutput(ctx context.Context, args ...string) (string, error) {
	var stderr strings.Builder
	c := cmd.CMD(ctx, cmd.WithCMD("docker", args...))
	c.Stdin = nil
	c.Stderr = &stderr
	c.Stdout = nil
	out, err := c.Output()
	if err != nil {
		return "", errors.Errorf("docker %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
