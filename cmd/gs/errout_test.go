package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

func TestReportError(t *testing.T) {
	err := repostate.CodedRecoveryErr("manifest_diverged", "local manifest diverged from server", "gs sync")

	var buf bytes.Buffer
	reportError(&buf, err, false)
	if got, want := buf.String(), "gs: local manifest diverged from server\n  next: gs sync\n"; got != want {
		t.Errorf("human: got %q want %q", got, want)
	}

	buf.Reset()
	reportError(&buf, err, true)
	var env struct {
		Error clierr.Detail `json:"error"`
	}
	if jerr := json.Unmarshal(buf.Bytes(), &env); jerr != nil {
		t.Fatalf("not JSON: %v: %s", jerr, buf.String())
	}
	want := clierr.Detail{Code: "manifest_diverged", Message: "local manifest diverged from server", Hint: "gs sync"}
	if env.Error != want {
		t.Errorf("envelope = %+v; want %+v", env.Error, want)
	}

	// An error the command already printed is not printed again, but
	// --json still gets its envelope.
	reported := &clierr.Error{Code: clierr.CodeNotSignedIn, Msg: "Not signed in.", Reported: true}
	buf.Reset()
	reportError(&buf, reported, false)
	if buf.Len() != 0 {
		t.Errorf("reported error printed again: %q", buf.String())
	}
	buf.Reset()
	reportError(&buf, reported, true)
	if !strings.Contains(buf.String(), `"code":"not_signed_in"`) {
		t.Errorf("--json lost a reported error: %q", buf.String())
	}
}

// A server's 426 is reported as the refusal alone, under its own code and
// with no hint for an agent to run.
func TestReportErrorUnwrapsTheServersRefusal(t *testing.T) {
	err := fmt.Errorf("list reviews: %w", &url.Error{Op: "Get", URL: "https://x/api/v1/me", Err: &gshttp.OutdatedError{MinVersion: "0.11.0"}})
	var buf bytes.Buffer
	reportError(&buf, err, true)
	var env struct {
		Error clierr.Detail `json:"error"`
	}
	if jerr := json.Unmarshal(buf.Bytes(), &env); jerr != nil {
		t.Fatalf("not JSON: %v: %s", jerr, buf.String())
	}
	if env.Error.Code != "client_upgrade_required" || env.Error.Hint != "" ||
		!strings.HasPrefix(env.Error.Message, "this server needs gs 0.11.0 or newer") {
		t.Errorf("envelope = %+v", env.Error)
	}
}
