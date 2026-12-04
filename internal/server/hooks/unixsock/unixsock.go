// Package unixsock holds the path-length rule for the hook socket, shared by
// the server that binds it, the hook client that dials it, and the health
// probe.
package unixsock

import (
	"context"
	"net"
	"os"
	"path/filepath"
)

// MaxPath is the longest socket path that bind and dial accept as is on
// every platform we run. macOS sockaddr_un.sun_path is char[104] and Go
// refuses a name that leaves no room for the trailing NUL, so 103; Linux
// (char[108]) allows more. A longer path fails with EINVAL.
const MaxPath = 103

// Fits reports whether path can be bound or dialed directly.
func Fits(path string) bool {
	return len(path) <= MaxPath
}

// Dial connects to the socket at path. A path too long to fit is dialed by
// basename from inside its directory, the same trick the server binds with.
// The chdir is process-wide, so callers must not depend on the working
// directory concurrently.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	if Fits(path) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}
	dir, base := filepath.Split(path)
	oldwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(dir); err != nil {
		return nil, err
	}
	defer os.Chdir(oldwd) //nolint:errcheck
	return (&net.Dialer{}).DialContext(ctx, "unix", base)
}
