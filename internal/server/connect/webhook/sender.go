package webhook

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// Sender is GitStack's signed POST to a URL an owner gave it: the CI
// webhook kind's build requests, and the HTTP issue tracker kind's calls
// to its adapter (connect/httptracker). Every POST is JSON, signed
// X-GitStack-Signature (Sign) with the integration's signing secret, and
// dialed afresh through a dialer that refuses the addresses GitStack never
// calls (refused), after DNS resolves, so a rebinding name cannot reach
// them either. It follows no redirect and takes no proxy from the
// environment.
type Sender struct {
	// AllowPrivate lets a POST reach private addresses (a self-host's own
	// network). Loopback stays refused unless AllowLoopback is set too
	// (tests and the dev sandbox only, beside dev login), which also allows
	// a plain http URL, for a receiver on the same machine. Metadata
	// addresses are always refused.
	AllowPrivate, AllowLoopback bool
	// TLS, when set, is the client's TLS config (tests trust their own
	// certificate with it).
	TLS *tls.Config
	// Now is the clock signatures are stamped with; nil is time.Now.
	Now func() time.Time
	// UserAgent is the User-Agent header.
	UserAgent string
}

// Post is one signed POST.
type Post struct {
	URL, Secret string
	// Event and Delivery are the X-GitStack-Event and X-GitStack-Delivery
	// headers.
	Event, Delivery string
	Body            []byte
	// Timeout bounds the whole exchange, the response body included.
	Timeout time.Duration
	// ReadLimit caps the response body read, in bytes; 0 reads none. A
	// longer body is an error.
	ReadLimit int64
}

// Response is what the URL answered.
type Response struct {
	Status int
	Body   []byte
}

// ErrResponseTooLarge is a response body over Post.ReadLimit.
var ErrResponseTooLarge = errors.New("webhook: the response is over the size limit")

// CheckURL is raw as GitStack stores it, or a *connect.Error naming
// connect field "url" when it is not an HTTPS URL with a host and no
// credentials or fragment, or names an address GitStack never calls.
// what is the URL in the form's words ("the builder's URL, like
// https://ci.example.com/gitstack"). It does not call the URL.
func (s Sender) CheckURL(raw, what string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "":
		return "", &connect.Error{Field: SettingURL, Message: "Enter " + what + "."}
	case u.Scheme != "https" && !(u.Scheme == "http" && s.AllowLoopback):
		return "", &connect.Error{Field: SettingURL, Message: "The URL must use https."}
	case u.User != nil:
		return "", &connect.Error{Field: SettingURL, Message: "Leave credentials out of the URL; check the signature instead."}
	case u.Fragment != "":
		return "", &connect.Error{Field: SettingURL, Message: "Leave the #fragment out of the URL."}
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && s.refused(ip) != "" {
		return "", &connect.Error{Field: SettingURL, Message: "GitStack does not deliver to " + s.refused(ip) + " addresses."}
	}
	return u.String(), nil
}

// Post sends p and answers the status and up to p.ReadLimit bytes of the
// body, whatever the status. A missing secret or a URL that is not
// https is a broken *connect.Error; a failed exchange is a *ReachError,
// whose text carries neither the URL nor the address it resolved to.
func (s Sender) Post(ctx context.Context, p Post) (Response, error) {
	if p.Secret == "" {
		return Response{}, &connect.Error{Message: "the integration has no signing secret", Broken: true}
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(p.Body))
	if err != nil {
		return Response{}, &connect.Error{Message: "the URL is not valid", Broken: true}
	}
	if req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && s.AllowLoopback) {
		return Response{}, &connect.Error{Message: "the URL must use https", Broken: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", s.UserAgent)
	req.Header.Set("X-GitStack-Event", p.Event)
	req.Header.Set("X-GitStack-Delivery", p.Delivery)
	req.Header.Set("X-GitStack-Signature", Sign(p.Body, p.Secret, s.now()))
	res, err := s.client(p.Timeout).Do(req)
	if err != nil {
		return Response{}, reachErr(ctx, req.URL, "could not reach the URL's host", err)
	}
	defer res.Body.Close()
	out := Response{Status: res.StatusCode}
	if p.ReadLimit > 0 {
		body, err := io.ReadAll(io.LimitReader(res.Body, p.ReadLimit+1))
		if err != nil {
			return Response{}, reachErr(ctx, req.URL, "could not read the answer", err)
		}
		if int64(len(body)) > p.ReadLimit {
			return Response{}, ErrResponseTooLarge
		}
		out.Body = body
	}
	return out, nil
}

func (s Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ReachError is a POST that got no answer: the dial, the TLS handshake,
// or the exchange failed. Its text goes to people (a land refusal, an
// error on the settings page, a broken integration's status), so it says
// why in a few words and never carries the URL, whose path or query may
// carry a secret, nor the address the host resolved to, which Go's own
// error names. The detail is in the server's log (reachErr); errors.Is
// and errors.As still see the error underneath.
type ReachError struct {
	// What is what failed ("could not reach the URL's host").
	What string
	// Reason is why, in a few words ("connection refused", "timed out").
	Reason string
	err    error
}

func (e *ReachError) Error() string { return "webhook: " + e.What + " (" + e.Reason + ")" }
func (e *ReachError) Unwrap() error { return e.err }

// reachErr is err as a *ReachError, after logging its detail with the
// URL's host only, never its path or query.
func reachErr(ctx context.Context, u *url.URL, what string, err error) error {
	inner := err
	var ue *url.Error
	if errors.As(err, &ue) {
		// url.Error's text is the whole URL; what it wraps is not.
		inner = ue.Err
	}
	log.WarnContext(ctx, "webhook: "+what, "host", u.Host, "err", inner)
	return &ReachError{What: what, Reason: reachReason(err), err: err}
}

// reachReason is why a POST got no answer, in a few words.
func reachReason(err error) string {
	var (
		dns   *net.DNSError
		ne    net.Error
		cert  *tls.CertificateVerificationError
		rec   tls.RecordHeaderError
		alert tls.AlertError
	)
	switch {
	case errors.Is(err, ErrRefusedAddress):
		return "GitStack does not deliver to that address"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.As(err, &dns):
		return "the host name did not resolve"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset"
	case errors.As(err, &cert), errors.As(err, &rec), errors.As(err, &alert):
		return "TLS error"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "the connection failed"
}

// ErrRefusedAddress is a dial to an address GitStack never calls.
var ErrRefusedAddress = errors.New("webhook: refusing to deliver to that address")

// client is the POST's client: the dialer refuses addresses GitStack
// never calls (refused) after DNS resolves, no proxy from the
// environment, no redirects, timeout. Every POST dials afresh: the client
// is built per POST, so a kept-alive connection would only sit idle in a
// pool nothing reuses.
func (s Sender) client(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return ErrRefusedAddress
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || s.refused(ip) != "" {
			return ErrRefusedAddress
		}
		return nil
	}}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       s.TLS,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	return &http.Client{Transport: tr, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// metadata are cloud metadata addresses outside the link-local range.
var metadata = []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}

// refused names the kind of address ip is when GitStack never calls it,
// "" when it may.
func (s Sender) refused(ip netip.Addr) string {
	ip = ip.Unmap()
	switch {
	case !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast():
		return "unroutable"
	case ip.IsLoopback() && !s.AllowLoopback:
		return "loopback"
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		// 169.254.169.254, the usual metadata address, is link-local.
		return "link-local"
	}
	for _, m := range metadata {
		if ip == m {
			return "metadata"
		}
	}
	if (ip.IsPrivate() || cgnat.Contains(ip)) && !s.AllowPrivate {
		return "private"
	}
	return ""
}

// cgnat is the shared address space (RFC 6598), private in practice.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")
