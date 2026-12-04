package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeTLSUnsetKeepsPlainHTTP(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", StorageScratch: t.TempDir()}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.TLS.Enabled() {
		t.Errorf("TLS enabled with no cert/key: %+v", rt.Config.TLS)
	}
	if rt.Config.PublicURL != "http://localhost:8080" {
		t.Errorf("PublicURL = %q, want the plain-HTTP localhost fallback", rt.Config.PublicURL)
	}
}

func TestRuntimeTLSBothSet(t *testing.T) {
	dir := t.TempDir()
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", StorageScratch: dir,
		TLSCertFile: " " + filepath.Join(dir, "cert.pem") + " ",
		TLSKeyFile:  filepath.Join(dir, "key.pem"),
	}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	tls := rt.Config.TLS
	if !tls.Enabled() {
		t.Fatalf("TLS not enabled: %+v", tls)
	}
	if tls.CertFile != filepath.Join(dir, "cert.pem") || tls.KeyFile != filepath.Join(dir, "key.pem") {
		t.Errorf("TLS = %+v, want trimmed absolute paths under %s", tls, dir)
	}
	// With no configured public URL the synthesized fallback follows the
	// listener's scheme, so links it builds are reachable.
	if rt.Config.PublicURL != "https://localhost:8080" {
		t.Errorf("PublicURL = %q, want https fallback", rt.Config.PublicURL)
	}
	if rt.Config.CanonicalPublicURL != "" {
		t.Errorf("CanonicalPublicURL = %q, want empty for a synthesized fallback", rt.Config.CanonicalPublicURL)
	}
}

func TestRuntimeTLSRelativePathsResolve(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", StorageScratch: t.TempDir(),
		TLSCertFile: "tls/cert.pem", TLSKeyFile: "tls/key.pem"}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(rt.Config.TLS.CertFile) || !filepath.IsAbs(rt.Config.TLS.KeyFile) {
		t.Errorf("TLS paths not absolute: %+v", rt.Config.TLS)
	}
}

func TestRuntimeTLSHalfConfiguredIsAnError(t *testing.T) {
	for _, tc := range []struct {
		name, cert, key, wantMissing string
	}{
		{"cert only", "/x/cert.pem", "", "GITSTACK_TLS_KEY_FILE is not"},
		{"key only", "", "/x/key.pem", "GITSTACK_TLS_CERT_FILE is not"},
		{"key blank", "/x/cert.pem", "  ", "GITSTACK_TLS_KEY_FILE is not"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", StorageScratch: t.TempDir(),
				TLSCertFile: tc.cert, TLSKeyFile: tc.key}
			_, err := runtimeFromEnv(raw, "")
			if err == nil {
				t.Fatal("expected an error for a half-configured TLS pair")
			}
			if !strings.Contains(err.Error(), tc.wantMissing) {
				t.Errorf("err = %v, want it to name %q", err, tc.wantMissing)
			}
		})
	}
}
