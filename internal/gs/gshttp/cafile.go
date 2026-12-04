package gshttp

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
)

// UseCAFile makes the process-wide client trust exactly the certificates in
// caFile and verify servers in pure Go. Call it once, before any request,
// when the resolved auth profile names a CA file (a dev sandbox profile
// records mkcert's root CA). "" keeps the default client.
//
// With RootCAs set, Go never calls the macOS verifier. That matters inside
// an agent sandbox: the verifier needs trustd, and when the sandbox blocks
// it, Security.framework falls back to a legacy keychain path that pops a
// "keychain cannot be found" dialog before the trustd fallback below ever
// runs. A missing or empty CA file fails every request with
// *CAFileError; it never falls back to the system verifier, since that
// would bring the dialog back.
func UseCAFile(caFile string) {
	if caFile == "" {
		return
	}
	shared = newClient(newCAFileTransport(http.DefaultTransport.(*http.Transport), caFile))
}

// CAFileError means the auth profile's CA file could not be used.
// Deliberately no Unwrap: a permission error reading the file must not be
// classified as a blocked connection by WrapConnErr.
type CAFileError struct {
	Path string
	Err  error
}

func (e *CAFileError) Error() string {
	return fmt.Sprintf("cannot use CA file %s (ca_file in this gs auth profile): %v; "+
		"for a dev sandbox profile, run `mage sandbox reload` to rewrite it", e.Path, e.Err)
}

// caFileTransport sends every request through a clone of base whose TLS
// roots are the CA file's certificates. The pool is read once, on first
// use, so commands that never reach the server don't need the file.
type caFileTransport struct {
	path   string
	pinned func() (http.RoundTripper, error)
}

func newCAFileTransport(base *http.Transport, caFile string) *caFileTransport {
	return &caFileTransport{
		path: caFile,
		pinned: sync.OnceValues(func() (http.RoundTripper, error) {
			pool, err := loadCAPool(caFile)
			if err != nil {
				return nil, &CAFileError{Path: caFile, Err: err}
			}
			t := base.Clone()
			if t.TLSClientConfig == nil {
				t.TLSClientConfig = &tls.Config{}
			}
			t.TLSClientConfig.RootCAs = pool
			return t, nil
		}),
	}
}

func (t *caFileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt, err := t.pinned()
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return rt.RoundTrip(req)
}

// loadCAPool reads a PEM bundle into a fresh pool (never the system pool).
func loadCAPool(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("no PEM certificates in the file")
	}
	return pool, nil
}
