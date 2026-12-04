// Package clierr gives gs errors a stable machine code and renders them as
// the --json error envelope:
//
//	{"error":{"code":"no_lgtm","message":"...","hint":"gs review approve R3"}}
//
// Error types across gs opt in by implementing Coder. The envelope's hint is
// the error's "next:" line, which every recovery error already carries.
package clierr

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Coder is implemented by errors that carry a stable snake_case code. An
// empty code means "no code here"; Code keeps looking down the chain.
type Coder interface {
	ErrorCode() string
}

// Codes gs itself assigns. Server refusals keep the server's own code
// (no_lgtm, behind_base, branch_not_found, ...).
const (
	// CodeGeneric is the fallback for an error nothing classified.
	CodeGeneric = "error"
	// CodeNotSignedIn: no credentials for the active profile.
	CodeNotSignedIn = "not_signed_in"
	// CodeTokenRejected: the server refused the profile's token (HTTP 401).
	CodeTokenRejected = "token_rejected"
	// CodeServerUnreachable: gs could not connect to the server.
	CodeServerUnreachable = "server_unreachable"
)

// Error is an error with a code, a message, and an optional hint (the
// command that fixes it). Reported marks an error whose message the command
// already printed in human mode, so gs exits non-zero without printing it
// again; under --json the envelope is still written.
type Error struct {
	Code     string
	Msg      string
	Hint     string
	Reported bool
}

func (e *Error) Error() string {
	if e.Hint == "" {
		return e.Msg
	}
	return e.Msg + "\n  next: " + e.Hint
}

// ErrorCode implements Coder.
func (e *Error) ErrorCode() string { return e.Code }

// IsReported reports whether err (or an error it wraps) was already printed
// by the command that returned it.
func IsReported(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Reported
}

// APICode is the code for a refused API call: the server's own code when it
// sent one, else one derived from the HTTP status. A 401 always reads as
// token_rejected, since that is what it means to a gs user.
func APICode(status int, code string) string {
	switch {
	case status == http.StatusUnauthorized && (code == "" || code == "unauthorized"):
		return CodeTokenRejected
	case code != "":
		return code
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusForbidden:
		return "forbidden"
	case status >= 500:
		return "server_error"
	}
	return "request_failed"
}

// Code is the first non-empty code in err's chain, or CodeGeneric.
func Code(err error) string {
	if c := findCode(err); c != "" {
		return c
	}
	return CodeGeneric
}

func findCode(err error) string {
	if err == nil {
		return ""
	}
	if c, ok := err.(Coder); ok {
		if code := c.ErrorCode(); code != "" {
			return code
		}
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return findCode(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if c := findCode(e); c != "" {
				return c
			}
		}
	}
	return ""
}

// Detail is the body of the error envelope.
type Detail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

// Describe splits err into its envelope fields. The hint is every "next:"
// line in the error's text (with the "or:" alternatives that follow one),
// and the message is the rest.
func Describe(err error) Detail {
	var msg, hint []string
	inHint := false
	for _, line := range strings.Split(err.Error(), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "next:"):
			hint = append(hint, strings.TrimSpace(strings.TrimPrefix(trimmed, "next:")))
			inHint = true
		case inHint && strings.HasPrefix(trimmed, "or:"):
			hint = append(hint, trimmed)
		default:
			inHint = false
			msg = append(msg, line)
		}
	}
	return Detail{
		Code:    Code(err),
		Message: strings.TrimSpace(strings.Join(msg, "\n")),
		Hint:    strings.Join(hint, "\n"),
	}
}

// WithReview is an error from a command that created a review before it failed.
type WithReview struct {
	Err    error
	Review any
}

func (e *WithReview) Error() string { return e.Err.Error() }

// Unwrap returns the error the command failed with.
func (e *WithReview) Unwrap() error { return e.Err }

// WriteJSON writes err as one line of the error envelope. An error wrapping
// a *WithReview also carries the review it created.
func WriteJSON(w io.Writer, err error) error {
	env := struct {
		Error  Detail `json:"error"`
		Review any    `json:"review,omitempty"`
	}{Error: Describe(err)}
	var wr *WithReview
	if errors.As(err, &wr) {
		env.Review = wr.Review
	}
	return json.NewEncoder(w).Encode(env)
}
