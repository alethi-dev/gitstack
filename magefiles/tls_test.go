//go:build mage

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return testCA{cert: cert, key: key, pool: pool}
}

// leaf issues a server certificate for hosts valid over [notBefore, notAfter].
func (ca testCA) leaf(t *testing.T, hosts []string, notBefore, notAfter time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "leaf"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestCertRenewReason(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t)
	other := newTestCA(t)
	fresh := ca.leaf(t, sandboxCertHosts, now.Add(-time.Hour), now.Add(2*365*24*time.Hour))

	for _, tc := range []struct {
		name       string
		cert       *x509.Certificate
		keyPresent bool
		now        time.Time
		roots      *x509.CertPool
		want       string // substring; "" means no renewal
	}{
		{"fresh", fresh, true, now, ca.pool, ""},
		{"fresh without CA check", fresh, true, now, nil, ""},
		{"missing cert", nil, false, now, ca.pool, "no certificate"},
		{"missing key", fresh, false, now, ca.pool, "private key missing"},
		{"inside renew window", ca.leaf(t, sandboxCertHosts, now.Add(-time.Hour), now.Add(29*24*time.Hour)), true, now, ca.pool, "expires"},
		{"expired", ca.leaf(t, sandboxCertHosts, now.Add(-48*time.Hour), now.Add(-time.Hour)), true, now, ca.pool, "expires"},
		{"just outside renew window", ca.leaf(t, sandboxCertHosts, now.Add(-time.Hour), now.Add(31*24*time.Hour)), true, now, ca.pool, ""},
		{"clock after renew point", fresh, true, now.Add(2*365*24*time.Hour - 10*24*time.Hour), nil, "expires"},
		{"not yet valid", ca.leaf(t, sandboxCertHosts, now.Add(time.Hour), now.Add(365*24*time.Hour)), true, now, ca.pool, "not valid until"},
		{"missing a SAN", ca.leaf(t, []string{"127.0.0.1", "localhost"}, now.Add(-time.Hour), now.Add(365*24*time.Hour)), true, now, ca.pool, "want 127.0.0.1 ::1 localhost"},
		{"extra SAN", ca.leaf(t, append([]string{"example.test"}, sandboxCertHosts...), now.Add(-time.Hour), now.Add(365*24*time.Hour)), true, now, ca.pool, "covers"},
		{"SAN order and case do not matter", ca.leaf(t, []string{"::1", "LOCALHOST", "127.0.0.1"}, now.Add(-time.Hour), now.Add(365*24*time.Hour)), true, now, ca.pool, ""},
		{"signed by another CA", other.leaf(t, sandboxCertHosts, now.Add(-time.Hour), now.Add(365*24*time.Hour)), true, now, ca.pool, "not signed by the current mkcert CA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := certRenewReason(tc.cert, tc.keyPresent, tc.now, sandboxCertHosts, tc.roots)
			if tc.want == "" && got != "" {
				t.Fatalf("certRenewReason = %q, want no renewal", got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("certRenewReason = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestLoadCert(t *testing.T) {
	dir := t.TempDir()
	if cert, err := loadCert(filepath.Join(dir, "missing.pem")); cert != nil || err != nil {
		t.Fatalf("missing file: got (%v, %v), want (nil, nil)", cert, err)
	}
	ca := newTestCA(t)
	leaf := ca.leaf(t, sandboxCertHosts, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	path := filepath.Join(dir, "cert.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loadCert(path)
	if err != nil || got == nil || !got.Equal(leaf) {
		t.Fatalf("loadCert = (%v, %v), want the written leaf", got, err)
	}
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCert(bad); err == nil {
		t.Fatal("expected an error for a non-PEM file")
	}
}

func TestSandboxTLSMode(t *testing.T) {
	for in, want := range map[string]string{
		"": "auto", "auto": "auto", "on": "on", "ON": "on", "1": "on",
		"off": "off", " Off ": "off", "0": "off", "false": "off",
	} {
		t.Setenv(sandboxTLSEnv, in)
		got, err := sandboxTLSMode()
		if err != nil || got != want {
			t.Errorf("%s=%q: got (%q, %v), want %q", sandboxTLSEnv, in, got, err, want)
		}
	}
	t.Setenv(sandboxTLSEnv, "maybe")
	if _, err := sandboxTLSMode(); err == nil {
		t.Error("expected an error for an unknown mode")
	}
}

func TestSandboxWantsTLSOff(t *testing.T) {
	t.Setenv(sandboxTLSEnv, "off")
	on, note, err := sandboxWantsTLS(t.Context())
	if err != nil || on || !strings.Contains(note, "plain http") {
		t.Fatalf("off: got (%v, %q, %v), want http with a note", on, note, err)
	}
}

func TestSandboxWantsTLSWithoutMkcert(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no mkcert on PATH
	t.Setenv(sandboxTLSEnv, "")
	on, note, err := sandboxWantsTLS(t.Context())
	if err != nil || on || !strings.Contains(note, "mkcert not found") {
		t.Fatalf("auto without mkcert: got (%v, %q, %v), want http fallback with a note", on, note, err)
	}
	t.Setenv(sandboxTLSEnv, "on")
	if _, _, err := sandboxWantsTLS(t.Context()); err == nil {
		t.Fatal("on without mkcert: expected an error")
	}
}
