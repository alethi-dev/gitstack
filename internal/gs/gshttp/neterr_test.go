package gshttp

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
)

func dialErr(errno syscall.Errno) error {
	return &url.Error{
		Op:  "Post",
		URL: "http://localhost:8080/api/v1/repos/a/reviews",
		Err: &net.OpError{
			Op:  "dial",
			Net: "tcp",
			Err: os.NewSyscallError("connect", errno),
		},
	}
}

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return true }

func TestWrapConnErrClassifies(t *testing.T) {
	const server = "http://localhost:8080"
	const op = "POST /repos/a/reviews"
	cases := []struct {
		name     string
		err      error
		wantHint string
	}{
		{"refused", dialErr(syscall.ECONNREFUSED), "is the gitstack server running?"},
		{"sandbox EPERM", dialErr(syscall.EPERM), "sandbox or firewall"},
		{"sandbox EACCES", dialErr(syscall.EACCES), "sandbox or firewall"},
		{
			"dns",
			&url.Error{Op: "Post", URL: "http://gs.example.com/api/v1/me", Err: &net.DNSError{Err: "no such host", Name: "gs.example.com", IsNotFound: true}},
			"hostname",
		},
		{
			"timeout",
			&url.Error{Op: "Post", URL: "http://localhost:8080/api/v1/me", Err: timeoutNetErr{}},
			"timed out",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := WrapConnErr(c.err, server, op)
			if got == nil {
				t.Fatal("WrapConnErr returned nil")
			}
			msg := got.Error()
			for _, want := range []string{server, op, c.wantHint, "next: gs status --remote", c.err.Error()} {
				if !strings.Contains(msg, want) {
					t.Errorf("message missing %q:\n%s", want, msg)
				}
			}
		})
	}
}

func TestWrapConnErrPassesThroughNonConnErrors(t *testing.T) {
	if got := WrapConnErr(nil, "http://x", "GET /me"); got != nil {
		t.Errorf("nil err: got %v", got)
	}
	plain := errors.New("server returned 500: boom")
	if got := WrapConnErr(plain, "http://x", "GET /me"); got != plain {
		t.Errorf("non-connection err should pass through unchanged; got %v", got)
	}
}
