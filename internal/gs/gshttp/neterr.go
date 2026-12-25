package gshttp

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// WrapConnErr converts a connection-level error from an API call into a
// gs-level message that names the server it tried to reach, the operation,
// and the likely fix, while keeping the underlying error visible. Errors
// that aren't connection-level (HTTP status handling, JSON decoding, an
// *OutdatedError, ...) pass through unchanged so callers can keep matching
// on them.
func WrapConnErr(err error, server, op string) error {
	if err == nil {
		return nil
	}
	hint := connHint(err)
	if hint == "" {
		return err
	}
	return &ConnError{msg: fmt.Sprintf("cannot reach the gitstack server at %s (%s): %s\n  (%v)\n  next: gs status --remote", server, op, hint, err)}
}

// ConnError is WrapConnErr's error: the server could not be reached. It
// does not unwrap to the transport error, as before it had a type.
type ConnError struct{ msg string }

func (e *ConnError) Error() string { return e.msg }

// ErrorCode is the --json error code.
func (e *ConnError) ErrorCode() string { return clierr.CodeServerUnreachable }

// connHint classifies err into a human hint, or "" when err isn't a
// connection-level failure.
func connHint(err error) string {
	// The profile's CA file is a local problem with its own fix; a read
	// error inside it must not read as a blocked connection.
	var caErr *CAFileError
	if errors.As(err, &caErr) {
		return ""
	}
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused - is the gitstack server running?"
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES),
		strings.Contains(err.Error(), "operation not permitted"):
		return "connection blocked - a sandbox or firewall may be blocking the connection"
	case errors.As(err, &dnsErr):
		return "cannot resolve the server's hostname - check the server URL in your gs config"
	}
	// url.Error itself implements net.Error, so As always matches on HTTP
	// transport errors; only the Timeout() value is meaningful here.
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "the connection timed out - the server may be unreachable"
	}
	return ""
}
