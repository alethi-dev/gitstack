package main

import (
	"errors"
	"io"
	"os"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// wantJSONOutput reports whether a failed command's error is printed as the
// --json envelope instead of the "gs: ..." line: the parsed flag when the
// command read it, else a scan of the raw args (a command that failed
// before reading its flags, or a usage error).
func wantJSONOutput() bool {
	if resolvedOutputSet {
		return resolvedOutput.JSON
	}
	for _, a := range os.Args[1:] {
		if a == "--" {
			return false
		}
		switch strings.ToLower(a) {
		case "--json", "-json", "--json=true", "-json=true":
			return true
		}
	}
	return false
}

// reportError prints a failed command's error: the --json envelope on
// stderr, or the "gs: ..." line unless the command already printed it. A
// server's refusal of this gs as too old is reported as itself, without
// the request URL the HTTP client wraps around it.
func reportError(w io.Writer, err error, asJSON bool) {
	var outdated *gshttp.OutdatedError
	if errors.As(err, &outdated) {
		err = outdated
	}
	switch {
	case asJSON:
		_ = clierr.WriteJSON(w, err)
	case !clierr.IsReported(err):
		// Errors carry the server's own words (a refusal's message, a
		// name it sent), so terminal control characters are escaped.
		_, _ = io.WriteString(w, "gs: "+render.Safe(err.Error())+"\n")
	}
}
