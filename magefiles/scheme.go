//go:build mage

package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// A sandbox's scheme follows the machine: every `up` and `reload` resolves
// the scheme it should serve (https when mkcert and its trusted CA are
// available and GITSTACK_SANDBOX_TLS is not off) and, when that differs from
// the one baked into an existing sandbox, switches the sandbox in place.
// Its host follows --localhost / --no-localhost the same way. Repos, users,
// and reviews are untouched; only the values built from the origin move,
// and URLs of the old origin stop working.

// originEnvKeys are the sandbox.env entries whose values depend on the
// scheme or the host. Everything else in the file (secret key, port,
// paths) is kept.
var originEnvKeys = map[string]bool{
	"GITSTACK_PUBLIC_URL":       true,
	"GITSTACK_GH_APP_SETUP_URL": true,
	"GITSTACK_TLS_CERT_FILE":    true,
	"GITSTACK_TLS_KEY_FILE":     true,
}

// sandboxDesiredScheme resolves the scheme this sandbox should serve now,
// printing sandboxWantsTLS's note when the answer is http.
func sandboxDesiredScheme(ctx context.Context) (string, error) {
	on, note, err := sandboxWantsTLS(ctx)
	if err != nil {
		return "", err
	}
	if note != "" {
		fmt.Println(note)
	}
	if on {
		return "https", nil
	}
	return "http", nil
}

// envKey returns the key of a dotenv line, or "" for blanks and comments.
func envKey(line string) string {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return ""
	}
	k, _, ok := strings.Cut(t, "=")
	if !ok {
		return ""
	}
	return strings.TrimSpace(k)
}

// rewriteEnvOrigin returns an existing sandbox.env with its origin-dependent
// entries re-rendered for p.Scheme and p.Host: values renderSandboxEnv produces replace
// the old ones in place, keys the new scheme doesn't use (the TLS files on
// http) are dropped, and keys it newly needs are appended. Every other line is
// kept verbatim, above all GITSTACK_SECRET_KEY, which must never change.
func rewriteEnvOrigin(content string, p Profile) string {
	fresh := map[string]string{}
	var order []string
	for _, line := range strings.Split(renderSandboxEnv(p, ""), "\n") {
		if k := envKey(line); originEnvKeys[k] {
			fresh[k] = line
			order = append(order, k)
		}
	}
	var b strings.Builder
	written := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		k := envKey(line)
		if !originEnvKeys[k] {
			b.WriteString(line + "\n")
			continue
		}
		if repl, ok := fresh[k]; ok && !written[k] {
			b.WriteString(repl + "\n")
			written[k] = true
		}
	}
	for _, k := range order {
		if !written[k] {
			b.WriteString(fresh[k] + "\n")
		}
	}
	return b.String()
}

// switchSandboxOrigin moves an existing sandbox to wantScheme and wantHost
// in place: it rewrites sandbox.env, re-points the seeded clones' origin at
// the new base URL, and updates state.json. The users' gs auth profiles (and
// their git credential helper) are the caller's: refreshUserProfiles after
// the switch, which `up` and `reload` run every time. The server must be
// stopped. A sandbox that has no env yet (p.Scheme == "") or already serves
// both is left alone; wantHost "" keeps the host.
func switchSandboxOrigin(ctx context.Context, p *Profile, wantScheme, wantHost string) error {
	if wantHost == "" {
		wantHost = p.host()
	}
	if p.Scheme == "" || (p.Scheme == wantScheme && p.host() == wantHost) {
		return nil
	}
	oldScheme, oldBase := p.Scheme, p.BaseURL()
	p.Scheme, p.Host = wantScheme, wantHost
	if wantScheme == "https" {
		if _, err := ensureSandboxCert(ctx, *p, false); err != nil {
			return err
		}
	}
	raw, err := os.ReadFile(p.EnvFile)
	if err != nil {
		return errors.Wrap(err, "read sandbox env")
	}
	if err := os.WriteFile(p.EnvFile, []byte(rewriteEnvOrigin(string(raw), *p)), 0o600); err != nil {
		return errors.Wrap(err, "rewrite sandbox env")
	}
	if err := repointCheckouts(ctx, p.CheckoutDir, oldBase, p.BaseURL()); err != nil {
		return err
	}
	if st, err := readState(p.StateFile); err == nil {
		st.UIURL = p.BaseURL()
		if err := writeState(p.StateFile, st); err != nil {
			return err
		}
	}
	if oldScheme != wantScheme {
		fmt.Printf("sandbox: now serving %s (was %s); %s/ URLs stop working, `mage sandbox status` prints the new one\n",
			wantScheme, oldScheme, oldBase)
	} else {
		fmt.Printf("sandbox: now at %s (was %s); %s/ URLs stop working\n", p.BaseURL(), oldBase, oldBase)
	}
	return nil
}

// repointCheckouts rewrites the origin of each clone the seed made under dir
// from oldBase to newBase. Clones elsewhere are the user's to update.
func repointCheckouts(ctx context.Context, dir, oldBase, newBase string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.Wrap(err, "list sandbox checkouts")
	}
	for _, e := range entries {
		clone := filepath.Join(dir, e.Name())
		out, err := cmd.Output(ctx, cmd.WithCMD("git", "-C", clone, "remote", "get-url", "origin"), cmd.WithSilent())
		if err != nil {
			continue // not a clone, or no origin
		}
		url := strings.TrimSpace(string(out))
		if !strings.HasPrefix(url, oldBase+"/") {
			continue
		}
		if err := cmd.Run(ctx, cmd.WithCMD("git", "-C", clone, "remote", "set-url", "origin",
			newBase+strings.TrimPrefix(url, oldBase))); err != nil {
			return errors.Wrapf(err, "re-point %s origin", clone)
		}
	}
	return nil
}
