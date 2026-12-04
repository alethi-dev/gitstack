package gshttp

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func trustdErr() error {
	return &tls.CertificateVerificationError{Err: errors.New("x509: OSStatus -26276")}
}

func okResponse() *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}
}

func TestTrustServiceFailed(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"trustd unreachable", trustdErr(), true},
		{"wrapped", fmt.Errorf("Get: %w", trustdErr()), true},
		{"unknown authority", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, false},
		{"other OSStatus", &tls.CertificateVerificationError{Err: errors.New("x509: OSStatus -67820")}, false},
		{"plain error mentioning the status", errors.New("x509: OSStatus -26276"), false},
		{"nil inner error", &tls.CertificateVerificationError{}, false},
	}
	for _, tc := range cases {
		if got := trustServiceFailed(tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTrustFallbackRetriesWithBodyAndSticks(t *testing.T) {
	systemCalls := 0
	var bodies []string
	tf := &trustFallback{
		system: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			systemCalls++
			return nil, trustdErr()
		}),
		bundle: func() (http.RoundTripper, error) {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(b))
				return okResponse(), nil
			}), nil
		},
	}
	client := &http.Client{Transport: tf}
	for _, payload := range []string{"first", "second"} {
		res, err := client.Post("https://gitstack.test/api", "text/plain", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if systemCalls != 1 {
		t.Errorf("system transport called %d times, want 1 (fallback should stick)", systemCalls)
	}
	if strings.Join(bodies, ",") != "first,second" {
		t.Errorf("bundle saw bodies %q, want first,second", bodies)
	}
}

func TestTrustFallbackLeavesOtherErrorsAlone(t *testing.T) {
	verdict := &tls.CertificateVerificationError{
		Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "gitstack.test"},
	}
	tf := &trustFallback{
		system: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, verdict }),
		bundle: func() (http.RoundTripper, error) {
			t.Fatal("bundle used for a certificate verdict")
			return nil, nil
		},
	}
	req, _ := http.NewRequest(http.MethodGet, "https://gitstack.test/", nil)
	if _, err := tf.RoundTrip(req); !errors.Is(err, verdict) {
		t.Fatalf("got %v, want the original verdict", err)
	}
}

func TestTrustFallbackKeepsOriginalErrorWithoutCAFile(t *testing.T) {
	tf := newTrustFallback(&http.Transport{}, filepath.Join(t.TempDir(), "missing.pem"))
	tf.system = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, trustdErr() })
	req, _ := http.NewRequest(http.MethodGet, "https://gitstack.test/", nil)
	if _, err := tf.RoundTrip(req); !trustServiceFailed(err) {
		t.Fatalf("got %v, want the original trustd error", err)
	}
}

func TestTrustFallbackBundleVerifiesAgainstCAFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "cert.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, block, 0o600); err != nil {
		t.Fatal(err)
	}
	tf := newTrustFallback(&http.Transport{}, caFile)
	tf.system = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, trustdErr() })
	res, err := (&http.Client{Transport: tf}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
}
