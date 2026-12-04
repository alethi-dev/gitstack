//go:build mage

package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// Local HTTPS for the sandbox. Browsers speak HTTP/2 only over TLS, and plain
// HTTP/1.1 caps a browser at six connections per origin: with two SSE streams
// per review page, a third review tab hangs. So the sandbox serves TLS with a
// leaf certificate from mkcert, whose CA `mkcert -install` puts in the OS
// trust store (on macOS the keychain, which Go, Apple git, curl, and Chrome
// all consult).
//
// Like the stripe and smee helpers, everything degrades gracefully: without
// mkcert (Linux CI) the sandbox serves plain http and prints one note.

const (
	// sandboxTLSEnv chooses the sandbox scheme on each `up` / `reload`:
	// unset or "auto" serves https when mkcert is available, "on" requires
	// it, and "off" always serves http.
	sandboxTLSEnv = "GITSTACK_SANDBOX_TLS"

	// certRenewWindow regenerates a sandbox certificate this long before it
	// expires, so a long-lived sandbox never starts with a dead certificate.
	certRenewWindow = 30 * 24 * time.Hour
)

// sandboxCertHosts are the names the sandbox certificate covers: the
// sandbox binds 127.0.0.1, and localhost/::1 keep hand-typed URLs working.
var sandboxCertHosts = []string{"127.0.0.1", "localhost", "::1"}

func tlsDir(p Profile) string      { return filepath.Join(p.ServerDir, "tls") }
func tlsCertFile(p Profile) string { return filepath.Join(tlsDir(p), "cert.pem") }
func tlsKeyFile(p Profile) string  { return filepath.Join(tlsDir(p), "key.pem") }

// mkcertInfo locates the mkcert binary and its CA.
type mkcertInfo struct {
	Bin    string // absolute path to mkcert
	CARoot string // `mkcert -CAROOT`
}

func (m mkcertInfo) rootCAFile() string { return filepath.Join(m.CARoot, "rootCA.pem") }

// findMkcert reports where mkcert and its CA live, or why it can't be used.
// A CA root without rootCA.pem means `mkcert -install` never ran.
func findMkcert(ctx context.Context) (mkcertInfo, error) {
	bin, err := exec.LookPath("mkcert")
	if err != nil {
		return mkcertInfo{}, errors.New("mkcert not found on PATH")
	}
	out, err := exec.CommandContext(ctx, bin, "-CAROOT").Output()
	if err != nil {
		return mkcertInfo{}, errors.Wrap(err, "mkcert -CAROOT")
	}
	m := mkcertInfo{Bin: bin, CARoot: strings.TrimSpace(string(out))}
	if _, err := os.Stat(m.rootCAFile()); err != nil {
		return m, errors.Errorf("no mkcert CA at %s (run `mkcert -install`)", m.rootCAFile())
	}
	return m, nil
}

// sandboxTLSMode parses GITSTACK_SANDBOX_TLS.
func sandboxTLSMode() (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv(sandboxTLSEnv))); v {
	case "", "auto":
		return "auto", nil
	case "on", "1", "true", "yes":
		return "on", nil
	case "off", "0", "false", "no":
		return "off", nil
	default:
		return "", errors.Errorf("%s=%q: want auto, on, or off", sandboxTLSEnv, v)
	}
}

// sandboxWantsTLS decides, on every `up` / `reload`, whether the sandbox
// serves https: mkcert must be installed and its CA trusted by this machine.
// switchSandboxOrigin moves an existing sandbox when the answer changes. note
// is a one-line explanation when the answer is http; err is set only when TLS
// was required ("on") but is unavailable.
func sandboxWantsTLS(ctx context.Context) (on bool, note string, err error) {
	mode, err := sandboxTLSMode()
	if err != nil {
		return false, "", err
	}
	if mode == "off" {
		return false, fmt.Sprintf("tls: off (%s=off); the sandbox serves plain http", sandboxTLSEnv), nil
	}
	mk, merr := findMkcert(ctx)
	if merr == nil {
		merr = caTrusted(mk)
	}
	if merr != nil {
		if mode == "on" {
			return false, "", errors.Wrapf(merr, "%s=on", sandboxTLSEnv)
		}
		return false, "tls: " + merr.Error() + "; the sandbox serves plain http " +
			"(install mkcert and run `mkcert -install` for https + HTTP/2, then `mage sandbox reload`)", nil
	}
	return true, "", nil
}

// caTrusted reports whether this machine's trust store accepts mkcert's CA,
// i.e. whether `mkcert -install` ran for the CA at mk.CARoot. Without that a
// minted certificate would be rejected by gs, git, and browsers alike.
func caTrusted(mk mkcertInfo) error {
	ca, err := loadCert(mk.rootCAFile())
	if err != nil || ca == nil {
		return errors.Errorf("unreadable mkcert CA at %s", mk.rootCAFile())
	}
	if _, err := ca.Verify(x509.VerifyOptions{}); err != nil {
		return errors.Errorf("mkcert CA at %s is not trusted by this machine (run `mkcert -install`)", mk.rootCAFile())
	}
	return nil
}

// loadCert parses the first certificate in a PEM file. A missing file is
// (nil, nil): the caller mints one.
func loadCert(path string) (*x509.Certificate, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.Errorf("%s: no PEM certificate", path)
	}
	return x509.ParseCertificate(block.Bytes)
}

// loadCAPool reads mkcert's root CA into a pool for certRenewReason's
// issuer check.
func loadCAPool(path string) (*x509.CertPool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, errors.Errorf("%s: no PEM certificate", path)
	}
	return pool, nil
}

// certSANs returns the certificate's DNS and IP subject alternative names,
// normalized and sorted.
func certSANs(cert *x509.Certificate) []string {
	var out []string
	for _, d := range cert.DNSNames {
		out = append(out, strings.ToLower(d))
	}
	for _, ip := range cert.IPAddresses {
		out = append(out, ip.String())
	}
	sort.Strings(out)
	return out
}

func normalizeHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			out = append(out, ip.String())
			continue
		}
		out = append(out, strings.ToLower(h))
	}
	sort.Strings(out)
	return out
}

// certRenewReason is the regenerate decision: "" when cert is usable as-is,
// otherwise why it must be minted again. It is pure (clock, certificate, and
// CA passed in) so the policy is unit-testable. roots, when non-nil, is the
// current mkcert CA: a certificate it did not sign (the CA was reinstalled,
// or CAROOT changed) is replaced, since browsers would reject it.
func certRenewReason(cert *x509.Certificate, keyPresent bool, now time.Time, hosts []string, roots *x509.CertPool) string {
	switch {
	case cert == nil:
		return "no certificate yet"
	case !keyPresent:
		return "private key missing"
	case now.Before(cert.NotBefore):
		return "certificate not valid until " + cert.NotBefore.Format(time.DateOnly)
	case !now.Add(certRenewWindow).Before(cert.NotAfter):
		return "certificate expires " + cert.NotAfter.Format(time.DateOnly)
	}
	if got, want := certSANs(cert), normalizeHosts(hosts); strings.Join(got, ",") != strings.Join(want, ",") {
		return fmt.Sprintf("certificate covers %s, want %s", strings.Join(got, " "), strings.Join(want, " "))
	}
	if roots != nil {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now}); err != nil {
			return "certificate not signed by the current mkcert CA"
		}
	}
	return ""
}

// ensureSandboxCert makes sure the sandbox's certificate exists and is fresh,
// minting it with mkcert when missing, expiring within certRenewWindow,
// covering the wrong names, or signed by a different CA. force regenerates
// unconditionally (`mage tls renew`). It reports whether it minted.
func ensureSandboxCert(ctx context.Context, p Profile, force bool) (bool, error) {
	certFile, keyFile := tlsCertFile(p), tlsKeyFile(p)
	cert, err := loadCert(certFile)
	if err != nil {
		// Unparseable: treat as missing and mint over it.
		cert = nil
	}
	_, kerr := os.Stat(keyFile)
	mk, merr := findMkcert(ctx)
	var roots *x509.CertPool
	if merr == nil {
		roots, _ = loadCAPool(mk.rootCAFile())
	}
	reason := certRenewReason(cert, kerr == nil, time.Now(), sandboxCertHosts, roots)
	if force {
		reason = "renew requested"
	}
	if reason == "" {
		return false, nil
	}
	if merr != nil {
		return false, errors.Errorf("sandbox TLS certificate needs minting (%s) but %v; "+
			"install mkcert, or switch this sandbox to http with `%s=off mage sandbox reload`",
			reason, merr, sandboxTLSEnv)
	}
	if err := os.MkdirAll(tlsDir(p), 0o700); err != nil {
		return false, err
	}
	args := append([]string{"-cert-file", certFile, "-key-file", keyFile}, sandboxCertHosts...)
	if out, err := exec.CommandContext(ctx, mk.Bin, args...).CombinedOutput(); err != nil {
		return false, errors.Wrapf(err, "mkcert: %s", strings.TrimSpace(string(out)))
	}
	fmt.Printf("tls: minted sandbox certificate (%s) -> %s\n", reason, certFile)
	return true, nil
}

// systemTrusts reports whether this machine's trust store (the verifier Go
// uses; on macOS the keychain, as for Apple git, curl, and Chrome) accepts
// cert for host (the sandbox's: 127.0.0.1, or localhost under
// --localhost). nil means trusted.
func systemTrusts(cert *x509.Certificate, host string) error {
	_, err := cert.Verify(x509.VerifyOptions{DNSName: host})
	return err
}

// checkSandboxTLSTrust makes one request to a TLS sandbox right after it comes
// up, so an untrusted certificate fails here with the fix spelled out rather
// than later as an opaque x509 error from gs or the seed's API calls.
func checkSandboxTLSTrust(ctx context.Context, p Profile) error {
	if p.Scheme != "https" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, p.BaseURL()+"/login", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		var uerr x509.UnknownAuthorityError
		var herr x509.HostnameError
		var cerr x509.CertificateInvalidError
		if errors.As(err, &uerr) || errors.As(err, &herr) || errors.As(err, &cerr) {
			return errors.Errorf("the sandbox serves https but this machine does not trust its certificate (%v); "+
				"run `mkcert -install`, or switch this sandbox to http with `%s=off mage sandbox reload`",
				err, sandboxTLSEnv)
		}
		return errors.Wrapf(err, "reach sandbox at %s", p.BaseURL())
	}
	_ = resp.Body.Close()
	return nil
}
