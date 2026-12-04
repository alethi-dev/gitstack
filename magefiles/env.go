//go:build mage

package main

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// renderSandboxEnv produces the GITSTACK_* env file for the sandbox server.
// Mirrors the SANDBOX_ENV heredoc in the former scripts/sandbox-up.sh. secretKey
// is the (required) GITSTACK_SECRET_KEY — the server refuses to start without it.
func renderSandboxEnv(p Profile, secretKey string) string {
	data := sandboxDataDir(p)
	port := strconv.Itoa(p.Port)
	var b strings.Builder
	w := func(k, v string) { fmt.Fprintf(&b, "%s=%s\n", k, v) }
	w("GITSTACK_PUBLIC_URL", `"`+p.BaseURL()+`"`)
	w("GITSTACK_LISTEN", `"127.0.0.1:`+port+`"`)
	if p.Scheme == "https" {
		// startServer keeps these files fresh (ensureSandboxCert) before
		// every start; `mage tls renew` regenerates them on demand.
		w("GITSTACK_TLS_CERT_FILE", `"`+tlsCertFile(p)+`"`)
		w("GITSTACK_TLS_KEY_FILE", `"`+tlsKeyFile(p)+`"`)
	}
	w("GITSTACK_SOCKET", `"`+filepath.Join(data, "server.sock")+`"`)
	w("GITSTACK_SECRET_KEY", `"`+secretKey+`"`)
	w("GITSTACK_DEV_AUTH", "true")
	w("GITSTACK_SIGNUP_MODE", "open")
	w("GITSTACK_GH_APP_MODE", "local")
	w("GITSTACK_GH_APP_LOCAL_REPO_ROOT", `"`+p.GitHubDir+`"`)
	w("GITSTACK_GH_APP_SETUP_URL", `"`+p.BaseURL()+`/github/install/callback"`)
	return b.String()
}

// sandboxDataDir is the folder of a sandbox's hook socket, in its server
// folder. It was the server's data dir before the core was the only
// storage, and holds the old repos and SQLite file of a sandbox from then.
func sandboxDataDir(p Profile) string { return filepath.Join(p.ServerDir, "data") }

// newSecretKey returns 32 bytes of base64url-encoded randomness for
// GITSTACK_SECRET_KEY (the Go equivalent of `openssl rand -base64 32`).
func newSecretKey() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", errors.Wrap(err, "generate secret key")
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// readEnvValue returns the value of key from a dotenv-style file, stripping
// surrounding double quotes. Used to discover the dev profile's port.
func readEnvValue(path, key string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", errors.Wrapf(err, "open %s", path)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		if strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"`), nil
		}
	}
	return "", errors.Errorf("%s not found in %s", key, path)
}

// portFromListen parses "127.0.0.1:18481" → 18481.
func portFromListen(listen string) (int, error) {
	_, p, ok := strings.Cut(listen, ":")
	if !ok {
		return 0, errors.Errorf("no port in %q", listen)
	}
	return strconv.Atoi(strings.TrimSpace(p))
}

// resolveSandboxScheme reads the scheme baked into the sandbox env file's
// public URL. It returns "" when the env file does not exist yet: the
// sandbox has never been brought up, so sandboxUp decides (sandboxWantsTLS).
func resolveSandboxScheme(p Profile) (string, error) {
	if _, err := os.Stat(p.EnvFile); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	u, err := readEnvValue(p.EnvFile, "GITSTACK_PUBLIC_URL")
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(u, "https://") {
		return "https", nil
	}
	return "http", nil
}

// resolveSandboxHost reads the host baked into the sandbox env file's public
// URL: sandboxHostName for a sandbox brought up with --localhost, else
// sandboxHostIP. It returns "" when the env file does not exist yet, so
// sandboxUp decides.
func resolveSandboxHost(p Profile) (string, error) {
	if _, err := os.Stat(p.EnvFile); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	raw, err := readEnvValue(p.EnvFile, "GITSTACK_PUBLIC_URL")
	if err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.Wrapf(err, "parse GITSTACK_PUBLIC_URL %q", raw)
	}
	if u.Hostname() == sandboxHostName {
		return sandboxHostName, nil
	}
	return sandboxHostIP, nil
}

// resolveSandboxPort reads the port baked into the sandbox env file. It returns
// (0, nil) when the env file does not exist yet — the sandbox has never been
// brought up, so the caller (sandboxUp) scans for a fresh free port.
func resolveSandboxPort(p Profile) (int, error) {
	if _, err := os.Stat(p.EnvFile); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	listen, err := readEnvValue(p.EnvFile, "GITSTACK_LISTEN")
	if err != nil {
		return 0, err
	}
	return portFromListen(listen)
}
