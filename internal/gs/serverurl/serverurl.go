// Package serverurl checks URLs a GitStack server answers with before gs
// hands them to another program: a clone URL to git (clone, remote add), a
// page URL to the system's opener (open, xdg-open). Those programs act on
// far more than web addresses (git runs remote helpers such as ext::, an
// opener launches files and other schemes' handlers, both read a leading
// "-" as an option), so gs accepts only a URL on the server's own host.
package serverurl

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// CheckPage reports why gs should not open raw, a page URL the server at
// server answered with (the login page, an issue's page), or nil when it
// may: an http(s) URL on the server's host (see checkWeb).
func CheckPage(server, raw string) error {
	srv, err := url.Parse(server)
	if err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("it is not a URL")
	}
	return checkWeb(srv, u)
}

// CheckClone reports why gs should not pass raw, a clone URL the server at
// server answered with, to git, or nil when it may: an http(s) URL on the
// server's host (see checkWeb), or an ssh URL (ssh://host/... or the
// host:path form) whose host is the server's.
func CheckClone(server, raw string) error {
	srv, err := url.Parse(server)
	if err != nil {
		return err
	}
	if err := checkClone(srv, raw); err != nil {
		return fmt.Errorf("the server sent the clone URL %q, which gs will not pass to git: %w", raw, err)
	}
	return nil
}

func checkClone(srv *url.URL, raw string) error {
	if raw == "" || strings.HasPrefix(raw, "-") {
		return errors.New("it is not a URL")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("it holds control characters")
	}
	scheme, _, hasScheme := strings.Cut(raw, "://")
	if !hasScheme {
		// git's scp form: [user@]host:path, a colon before any slash.
		host, _, ok := strings.Cut(raw, ":")
		if !ok || strings.Contains(host, "/") || strings.HasPrefix(raw[len(host)+1:], ":") {
			return errors.New("it is not a URL")
		}
		if i := strings.LastIndexByte(host, '@'); i >= 0 {
			host = host[i+1:]
		}
		return sameHost(host, srv)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("it is not a URL")
	}
	switch strings.ToLower(scheme) {
	case "ssh":
		if u.Host == "" {
			return errors.New("it names no host")
		}
		return sameHost(u.Hostname(), srv)
	case "http", "https":
		if u.User != nil {
			return errors.New("it carries a user name")
		}
		return checkWeb(srv, u)
	}
	return fmt.Errorf("git would reach it over %q, not https or ssh", scheme)
}

// checkWeb is the rule for an http(s) URL u from the server srv: on the
// server's host, https, or http when the server itself is plain http or on
// a loopback address; the port is the server's, unless u moves an http
// server to https.
func checkWeb(srv, u *url.URL) error {
	switch {
	case u.Scheme != "https" && u.Scheme != "http":
		return fmt.Errorf("it is not a web address (scheme %q)", u.Scheme)
	case u.Host == "" || u.Opaque != "":
		return errors.New("it names no host")
	case u.User != nil:
		return errors.New("it carries a user name")
	}
	if err := sameHost(u.Hostname(), srv); err != nil {
		return err
	}
	switch {
	case u.Scheme == "http" && !strings.EqualFold(srv.Scheme, "http") && !isLoopback(u.Hostname()):
		return errors.New("it is plain http, but the server is https")
	case strings.EqualFold(u.Scheme, srv.Scheme) && portOf(u) != portOf(srv):
		return fmt.Errorf("it is on port %s, not the server's port %s", portOf(u), portOf(srv))
	}
	return nil
}

func sameHost(host string, srv *url.URL) error {
	if !strings.EqualFold(strings.Trim(host, "[]"), srv.Hostname()) {
		return fmt.Errorf("it is on %s, not on the server's host %s", host, srv.Hostname())
	}
	return nil
}

// portOf is u's port, or its scheme's default.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
