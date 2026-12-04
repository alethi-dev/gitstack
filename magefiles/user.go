//go:build mage

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// agentTokenFile is the file under a sandbox user's dir holding the agent
// token `mage sandbox agent` minted for them.
const agentTokenFile = "agent-token"

// agentProfileHandle names the gs auth profile of handle's agent token:
// sandbox-<port>-<handle>-agent, so `gs-as <handle>-agent` acts as it.
func agentProfileHandle(handle string) string { return handle + "-agent" }

// mintToken runs `gitstack-server dev mint-device-token` and returns the
// token; agent mints an agent's token (gs login --agent).
func mintToken(ctx context.Context, p Profile, handle string, agent bool) (string, error) {
	args := []string{"dev", "mint-device-token", "--handle", handle, "--name", handle + "-sandbox"}
	if agent {
		args = []string{"dev", "mint-device-token", "--handle", handle, "--name", handle + "-agent", "--agent"}
	}
	out, err := cmd.Output(ctx,
		cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"), args...),
		cmd.WithEnv("GITSTACK_ENV_FILE="+p.EnvFile))
	if err != nil {
		return "", errors.Wrapf(err, "mint token for %s", handle)
	}
	return strings.TrimSpace(string(out)), nil
}

// persistCreds writes {server, token} into the user's gs auth profile
// (sandbox-<port>-<handle> in the real ~/.config/gs) via the same
// persistence path `gs login --profile` uses, plus the profile's ca_file:
// mkcert's root CA on an https sandbox, cleared on http. With ca_file set,
// gs verifies the sandbox in pure Go and points git at the CA, so neither
// asks the macOS trust service, which agent sandboxes block.
func persistCreds(ctx context.Context, p Profile, handle, token string) error {
	return persistProfile(ctx, p, handle, handle, token)
}

// persistProfile is persistCreds into the profile named for profileHandle
// (sandboxProfileName), signed in as handle: an agent token's profile is
// its user's handle with -agent.
func persistProfile(ctx context.Context, p Profile, profileHandle, handle, token string) error {
	caFile, err := sandboxCAFile(ctx, p)
	if err != nil {
		return err
	}
	return cmd.Run(ctx,
		cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"),
			"dev", "persist-gs-creds", "--server", p.BaseURL(), "--token", token,
			"--profile", sandboxProfileName(p, profileHandle), "--handle", handle,
			"--ca-file", caFile),
		cmd.WithEnv("GITSTACK_ENV_FILE="+p.EnvFile))
}

// sandboxCAFile is the CA file the sandbox's gs auth profiles trust:
// mkcert's root CA when the sandbox serves https, "" on http.
func sandboxCAFile(ctx context.Context, p Profile) (string, error) {
	if p.Scheme != "https" {
		return "", nil
	}
	mk, err := findMkcert(ctx)
	if err != nil {
		return "", errors.Wrap(err, "https sandbox: locate mkcert's root CA for the gs auth profiles")
	}
	return mk.rootCAFile(), nil
}

// refreshUserProfiles rewrites every sandbox user's gs auth profile from its
// token, so the profiles follow the sandbox's current base URL and CA file
// (the scheme may have switched, or mkcert's CAROOT moved). Run on every
// `up` and `reload` of an existing sandbox; the binaries must be built.
func refreshUserProfiles(ctx context.Context, p Profile) error {
	users, err := os.ReadDir(p.UsersDir)
	if err != nil && !os.IsNotExist(err) {
		return errors.Wrap(err, "list sandbox users")
	}
	for _, u := range users {
		tok, err := os.ReadFile(filepath.Join(p.UsersDir, u.Name(), "token"))
		if err != nil {
			continue // not a user dir
		}
		if err := persistCreds(ctx, p, u.Name(), trim(tok)); err != nil {
			return errors.Wrapf(err, "refresh auth profile for %s", u.Name())
		}
		if tok, err := os.ReadFile(filepath.Join(p.UsersDir, u.Name(), agentTokenFile)); err == nil {
			if err := persistProfile(ctx, p, agentProfileHandle(u.Name()), u.Name(), trim(tok)); err != nil {
				return errors.Wrapf(err, "refresh agent auth profile for %s", u.Name())
			}
		}
	}
	return nil
}

// addUser mints a user, writes its artifacts, mints its auth profile, and
// grants a repo role. The single path shared by the seed and `mage sandbox
// adduser`.
func addUser(ctx context.Context, p Profile, repoName, handle, role string) error {
	token, err := mintToken(ctx, p, handle, false)
	if err != nil {
		return err
	}
	if err := writeUserArtifacts(p, handle, token); err != nil {
		return err
	}
	if err := persistCreds(ctx, p, handle, token); err != nil {
		return err
	}
	if role == "owner" {
		return nil // the sandbox repo's owner: dev creates it
	}
	return grantRole(ctx, p, repoName, handle, role)
}

// grantRole gives handle role on the sandbox repo (dev grant), so it
// takes effect on the running server at once. role is the sandbox's
// "writer" or "reader" (or a repo role as the server spells it).
func grantRole(ctx context.Context, p Profile, repoName, handle, role string) error {
	return cmd.Run(ctx,
		cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"),
			"dev", "grant", "--repo", "dev/"+repoName, "--handle", handle, "--role", repoRole(role)),
		cmd.WithEnv("GITSTACK_ENV_FILE="+p.EnvFile))
}

// repoRole maps the sandbox's role names onto the server's.
func repoRole(role string) string {
	switch role {
	case "writer":
		return "write"
	case "reader":
		return "read"
	}
	return role
}

// rmUser removes a user's artifacts and auth profile and their grant on
// the sandbox repo.
func rmUser(ctx context.Context, p Profile, repoName, handle string) error {
	if err := grantRole(ctx, p, repoName, handle, "none"); err != nil {
		return err
	}
	for _, prof := range []string{handle, agentProfileHandle(handle)} {
		if dir := sandboxProfileDir(p, prof); dir != "" {
			if err := os.RemoveAll(dir); err != nil {
				return errors.Wrapf(err, "remove auth profile for %s", prof)
			}
		}
	}
	return os.RemoveAll(filepath.Join(p.UsersDir, handle))
}

// addAgentToken mints an agent token for handle, an existing sandbox user,
// keeps it in users/<handle>/agent-token and signs it in as the auth
// profile sandbox-<port>-<handle>-agent. Minting again replaces the token
// the profile holds; the older token stays valid until it is revoked.
func addAgentToken(ctx context.Context, p Profile, handle string) error {
	if _, err := os.Stat(filepath.Join(p.UsersDir, handle, "token")); err != nil {
		return errors.Errorf("unknown sandbox user %s (run 'mage sandbox adduser %s' first)", handle, handle)
	}
	token, err := mintToken(ctx, p, handle, true)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(p.UsersDir, handle, agentTokenFile), []byte(token+"\n"), 0o600); err != nil {
		return errors.Wrapf(err, "write agent token for %s", handle)
	}
	return persistProfile(ctx, p, agentProfileHandle(handle), handle, token)
}
