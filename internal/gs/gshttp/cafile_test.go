package gshttp

import (
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// restoreShared puts the default client back after a test swaps it.
func restoreShared(t *testing.T) {
	t.Helper()
	orig := shared
	t.Cleanup(func() { shared = orig })
}

func writeCertPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rootCA.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sharedBase(t *testing.T) http.RoundTripper {
	t.Helper()
	tr, ok := Client().Transport.(*transport)
	if !ok {
		t.Fatalf("shared client transport is %T, want *transport", Client().Transport)
	}
	return tr.base
}

// The default client (every profile without a CA file) keeps the OS
// verifier with its trustd fallback.
func TestDefaultClientKeepsTrustFallback(t *testing.T) {
	restoreShared(t)
	UseCAFile("")
	if _, ok := sharedBase(t).(*trustFallback); !ok {
		t.Fatalf("default base is %T, want *trustFallback", sharedBase(t))
	}
}

// A profile CA file pins the client to that file's certificates: a server
// whose certificate no OS trust store knows is accepted, and the request
// path holds no trustFallback, so the OS verifier is never consulted (Go
// only calls it when RootCAs is nil).
func TestUseCAFileVerifiesAgainstProfileCA(t *testing.T) {
	restoreShared(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	UseCAFile(writeCertPEM(t, srv))

	ca, ok := sharedBase(t).(*caFileTransport)
	if !ok {
		t.Fatalf("base is %T, want *caFileTransport", sharedBase(t))
	}
	res, err := Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	rt, err := ca.pinned()
	if err != nil {
		t.Fatal(err)
	}
	pinned, ok := rt.(*http.Transport)
	if !ok {
		t.Fatalf("pinned transport is %T, want *http.Transport", rt)
	}
	if pinned.TLSClientConfig == nil || pinned.TLSClientConfig.RootCAs == nil {
		t.Fatal("pinned transport has no RootCAs; Go would fall back to the OS verifier")
	}
}

func TestUseCAFileUnusableFileFailsWithoutFallback(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing": filepath.Join(t.TempDir(), "missing.pem"),
		"empty":   empty,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			restoreShared(t)
			// A server the client could reach, so only the CA file can fail.
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("request reached the server despite an unusable CA file")
			}))
			defer srv.Close()
			UseCAFile(path)

			_, err := Client().Post(srv.URL, "text/plain", strings.NewReader("body"))
			var caErr *CAFileError
			if !errors.As(err, &caErr) {
				t.Fatalf("got %v, want *CAFileError", err)
			}
			msg := err.Error()
			for _, want := range []string{path, "mage sandbox reload"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q missing %q", msg, want)
				}
			}
			if got := WrapConnErr(err, srv.URL, "GET /"); got != err {
				t.Errorf("WrapConnErr rewrote a CA file error: %v", got)
			}
		})
	}
}
