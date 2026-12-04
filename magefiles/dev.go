//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

func dev(ctx context.Context) error {
	// Resolve the verb before touching git/env so `mage dev help` (and typos)
	// work without a configured dev environment.
	sub, _ := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("dev")
	case "reset", "adduser", "rmuser", "agent", "users":
		return &usageError{
			text: fmt.Sprintf("`%s` is sandbox-only — the dev env uses real GitHub auth and persistent state.\nTry `mage sandbox %s`.", sub, sub),
			code: 2,
		}
	}
	if !knownSub("dev", sub) {
		return unknownSub("dev", sub)
	}

	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	p, err := resolveProfile("dev", root)
	if err != nil {
		return err
	}
	if _, err := os.Stat(p.EnvFile); err != nil {
		return errors.Errorf("dev profile needs %s (real dev GitHub App config); not found", p.EnvFile)
	}
	// Resolve the dev port. Normally the configured one; if it's already taken by
	// another worktree's dev server, scan upward so this worktree can still run a
	// browse-only server. Our own running server (reload) keeps its configured port.
	listen, err := readEnvValue(p.EnvFile, "GITSTACK_LISTEN")
	if err != nil {
		return errors.Wrap(err, "dev profile GITSTACK_LISTEN")
	}
	preferred, err := portFromListen(listen)
	if err != nil {
		return err
	}
	p.Port = preferred
	if !serverAlive(p) && !portIsFree(preferred) {
		p.Port, err = firstFreePort(preferred + 1)
		if err != nil {
			return err
		}
		if sub == "up" || sub == "reload" {
			fmt.Printf("dev: configured port %d is in use; running this worktree on %d "+
				"(browse only — GitHub OAuth/webhooks target the canonical instance)\n", preferred, p.Port)
		}
	}

	// Optional smee webhook proxy so GitHub inbound reaches the local server
	// (GitHub can't POST to localhost). Empty when unset → proxy is skipped.
	smeeURL, _ := readEnvValue(p.EnvFile, "GITSTACK_DEV_SMEE_URL")

	if sub == "up" || sub == "reload" {
		if p, err = devAppDB(ctx, p); err != nil {
			return err
		}
		p = devStorage(p)
	}

	switch sub {
	case "up":
		if serverAlive(p) {
			fmt.Println("dev: already up")
			if err := startProxy(ctx, p, smeeURL); err != nil {
				return err
			}
			if err := startStripeListen(ctx, p); err != nil {
				return err
			}
			return devStatus(p)
		}
		if err := buildBinaries(ctx, root, p.BinDir); err != nil {
			return err
		}
		if err := os.MkdirAll(p.ServerDir, 0o755); err != nil {
			return err
		}
		if err := startServer(ctx, p); err != nil {
			return err
		}
		if err := waitHealthy(ctx, p.Port, p.LogFile, 30*time.Second); err != nil {
			return err
		}
		if err := startProxy(ctx, p, smeeURL); err != nil {
			return err
		}
		if err := startStripeListen(ctx, p); err != nil {
			return err
		}
		return devStatus(p)
	case "down":
		_ = stopProxy(p)
		_ = stopStripeListen(p)
		return stopServer(p)
	case "reload":
		_ = stopProxy(p)
		_ = stopStripeListen(p)
		if err := stopServer(p); err != nil {
			return err
		}
		if err := buildBinaries(ctx, root, p.BinDir); err != nil {
			return err
		}
		if err := startServer(ctx, p); err != nil {
			return err
		}
		if err := waitHealthy(ctx, p.Port, p.LogFile, 30*time.Second); err != nil {
			return err
		}
		if err := startProxy(ctx, p, smeeURL); err != nil {
			return err
		}
		return startStripeListen(ctx, p)
	case "status":
		return devStatus(p)
	case "logs":
		return cmd.Run(ctx, cmd.WithCMD("tail", "-f", p.LogFile))
	}
	return nil // unreachable: knownSub gated the verb above
}

func devStatus(p Profile) error {
	pub, _ := readEnvValue(p.EnvFile, "GITSTACK_PUBLIC_URL")
	fmt.Printf("dev env: %s  (pid file %s, log %s)\n", boolUpDown(serverAlive(p)), p.PIDFile, p.LogFile)
	// When the bind port was overridden off the configured value, GitHub flows
	// (which target the canonical PUBLIC_URL) won't work on this instance.
	preferred := 0
	if listen, lerr := readEnvValue(p.EnvFile, "GITSTACK_LISTEN"); lerr == nil {
		preferred, _ = portFromListen(listen)
	}
	if p.Port != 0 && p.Port != preferred {
		fmt.Printf("  url:  http://127.0.0.1:%d/   (browse only — configured port %d in use elsewhere; GitHub OAuth/webhooks target the canonical instance)\n", p.Port, preferred)
	} else {
		fmt.Printf("  url:  %s/login   (real GitHub OAuth)\n", pub)
	}
	fmt.Printf("  env:  %s\n", p.EnvFile)
	if smeeURL, _ := readEnvValue(p.EnvFile, "GITSTACK_DEV_SMEE_URL"); smeeURL != "" {
		fmt.Printf("  hook: %s  (%s -> /hooks/github, log %s)\n", boolUpDown(proxyAlive(p)), smeeURL, proxyLogFile(p))
	}
	if stripeCreds(p).SecretKey != "" {
		fmt.Printf("  stripe: %s  (forwarder -> /hooks/stripe, log %s)\n", boolUpDown(stripeListenAlive(p)), stripeListenLogFile(p))
	}
	return nil
}

// devDB is the dev env's database on gitstack-pg: its app tables and review
// data (docs/design/2026-10-30-app-tables-to-postgres.md, local dev).
const devDB = "gitstack_dev"

// devAppDB gives the dev server its database: the one its env file names
// in GITSTACK_DATABASE_URL, or else gitstack_dev on gitstack-pg, which it
// starts and creates as needed.
func devAppDB(ctx context.Context, p Profile) (Profile, error) {
	if v, err := readEnvValue(p.EnvFile, "GITSTACK_DATABASE_URL"); err == nil && v != "" {
		return p, nil
	}
	if err := dbUp(ctx); err != nil {
		return p, err
	}
	if err := ensureDatabase(ctx, devDB); err != nil {
		return p, err
	}
	p.ServerEnv = append(p.ServerEnv, "GITSTACK_DATABASE_URL="+devDatabaseURL())
	return p, nil
}

// devDatabaseURL is gitstack_dev's URL on gitstack-pg.
func devDatabaseURL() string {
	return strings.Replace(dbURL, "/gitstack?", "/"+devDB+"?", 1)
}

// devStorage gives the dev server the storage core's settings its env
// file and the shell do not set: a folder store and scratch inside
// dev/devenv, which the server links to gitstack_dev itself at its first
// start (folderStorageEnv). Repos a dev env kept on its data dir before
// the core was the only storage do not show: the core never reads it.
func devStorage(p Profile) Profile {
	var env []string
	for _, kv := range folderStorageEnv(p.ServerDir) {
		env = append(env, kv[0]+"="+kv[1])
	}
	p.ServerEnv = append(p.ServerEnv, unsetEnv(env, p.EnvFile)...)
	return p
}
