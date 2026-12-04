package server

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// trustedBaseURL returns the base used for URLs that leave GitStack, such as
// invite links and Stripe return URLs. PublicURL is the canonical deployment
// trust boundary, not the runtime's effective localhost fallback. The request
// Host is accepted only for loopback development, where there is no external
// hostname for an operator to configure.
func (s *Server) trustedBaseURL(r *http.Request) (string, error) {
	if base := strings.TrimRight(s.opts.PublicURL, "/"); base != "" {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", fmt.Errorf("invalid configured public URL")
		}
		return base, nil
	}

	u, err := url.Parse("http://" + r.Host)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("public URL is required for non-local requests")
	}
	hostname := u.Hostname()
	isLoopback := strings.EqualFold(hostname, "localhost")
	if ip := net.ParseIP(hostname); ip != nil {
		isLoopback = ip.IsLoopback()
	}
	if !isLoopback {
		return "", fmt.Errorf("public URL is required for non-local host %q", r.Host)
	}

	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host, nil
}

func (s *Server) absoluteURL(r *http.Request, path string) (string, error) {
	base, err := s.trustedBaseURL(r)
	if err != nil {
		return "", err
	}
	return base + path, nil
}
