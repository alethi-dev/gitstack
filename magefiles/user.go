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

// mintToken runs `gitstack-server dev mint-device-token` and returns the token.
func mintToken(ctx context.Context, p Profile, handle string) (string, error) {
	out, err := cmd.Output(ctx,
		cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"),
			"dev", "mint-device-token", "--handle", handle, "--name", handle+"-sandbox"),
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
	caFile, err := sandboxCAFile(ctx, p)
	if err != nil {
		return err
	}
	return cmd.Run(ctx,
		cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"),
			"dev", "persist-gs-creds", "--server", p.BaseURL(), "--token", token,
			"--profile", sandboxProfileName(p, handle), "--handle", handle,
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
	}
	return nil
}

// addUser mints a user, writes its artifacts, mints its auth profile, and
// grants a repo role. The single path shared by the seed and `mage sandbox
// adduser`.
func addUser(ctx context.Context, p Profile, repoName, handle, role string) error {
	token, err := mintToken(ctx, p, handle)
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
	if dir := sandboxProfileDir(p, handle); dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			return errors.Wrapf(err, "remove auth profile for %s", handle)
		}
	}
	return os.RemoveAll(filepath.Join(p.UsersDir, handle))
}
