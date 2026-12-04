package gshttp

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// systemCAFile is the CA bundle macOS ships for OpenSSL-style clients.
// Apple's git and curl verify against it without asking trustd.
const systemCAFile = "/etc/ssl/cert.pem"

// trustdUnreachable is the status macOS's verifier reports when it cannot
// reach trustd (errSecInternalComponent). Go surfaces it only as text.
const trustdUnreachable = "OSStatus -26276"

// trustFallback retries a request whose TLS verification failed because
// the OS trust service could not answer, verifying against the CA file
// instead. On macOS Go verifies through trustd, and agent sandboxes (Claude
// Code's Seatbelt profile, for one) block it, so every API call failed
// with "x509: OSStatus -26276" while git push, which reads the CA file,
// worked. A verifier that did answer (unknown authority, bad hostname,
// expired, revoked) is never second-guessed. After the first successful
// fallback the process skips the doomed system attempt.
type trustFallback struct {
	system    http.RoundTripper
	bundle    func() (http.RoundTripper, error)
	useBundle atomic.Bool
}

func newTrustFallback(system *http.Transport, caFile string) *trustFallback {
	return &trustFallback{
		system: system,
		bundle: sync.OnceValues(func() (http.RoundTripper, error) {
			pem, err := os.ReadFile(caFile)
			if err != nil {
				return nil, err
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("no certificates in %s", caFile)
			}
			t := system.Clone()
			if t.TLSClientConfig == nil {
				t.TLSClientConfig = &tls.Config{}
			}
			t.TLSClientConfig.RootCAs = pool
			return t, nil
		}),
	}
}

func (t *trustFallback) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.useBundle.Load() {
		if bundle, err := t.bundle(); err == nil {
			return bundle.RoundTrip(req)
		}
	}
	res, err := t.system.RoundTrip(req)
	if err == nil || !trustServiceFailed(err) {
		return res, err
	}
	bundle, berr := t.bundle()
	if berr != nil {
		return nil, err
	}
	// The handshake failed before the body was sent, but the transport has
	// closed it; replay from GetBody, or give up with the original error.
	retry := req
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return nil, err
		}
		body, gerr := req.GetBody()
		if gerr != nil {
			return nil, err
		}
		retry = req.Clone(req.Context())
		retry.Body = body
	}
	res, err = bundle.RoundTrip(retry)
	if err == nil {
		t.useBundle.Store(true)
	}
	return res, err
}

// trustServiceFailed reports whether err is a TLS verification failure
// caused by the OS trust service being unreachable, as opposed to a
// verdict on the certificate.
func trustServiceFailed(err error) bool {
	var verr *tls.CertificateVerificationError
	return errors.As(err, &verr) && verr.Err != nil &&
		strings.Contains(verr.Err.Error(), trustdUnreachable)
}
