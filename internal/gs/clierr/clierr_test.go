package clierr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type coded struct{ code string }

func (c coded) Error() string     { return "coded" }
func (c coded) ErrorCode() string { return c.code }

func TestCodeWalksTheChain(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"plain", errors.New("boom"), CodeGeneric},
		{"direct", coded{"no_lgtm"}, "no_lgtm"},
		{"wrapped", fmt.Errorf("submit: %w", coded{"behind_base"}), "behind_base"},
		{"empty code keeps looking", fmt.Errorf("x: %w", wrapper{coded{""}, coded{"inner"}}), "inner"},
		{"joined", errors.Join(errors.New("a"), coded{"second"}), "second"},
	}
	for _, tc := range cases {
		if got := Code(tc.err); got != tc.want {
			t.Errorf("%s: Code = %q; want %q", tc.name, got, tc.want)
		}
	}
}

// wrapper has an empty code of its own and wraps an error that has one.
type wrapper struct {
	coded
	inner error
}

func (w wrapper) Unwrap() error { return w.inner }

func TestAPICode(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   string
	}{
		{401, "", CodeTokenRejected},
		{401, "unauthorized", CodeTokenRejected},
		{401, "handshake_proof_mismatch", "handshake_proof_mismatch"},
		{409, "no_lgtm", "no_lgtm"},
		{404, "", "not_found"},
		{403, "", "forbidden"},
		{502, "", "server_error"},
		{400, "", "request_failed"},
	}
	for _, tc := range cases {
		if got := APICode(tc.status, tc.code); got != tc.want {
			t.Errorf("APICode(%d, %q) = %q; want %q", tc.status, tc.code, got, tc.want)
		}
	}
}

// The hint is the error's next: line (and any or: alternative after it);
// the message is everything else.
func TestDescribeSplitsTheHint(t *testing.T) {
	err := fmt.Errorf("%w", &Error{Code: "remote_moved", Msg: "remote moved under you", Hint: "gs sync"})
	d := Describe(err)
	if d.Code != "remote_moved" || d.Message != "remote moved under you" || d.Hint != "gs sync" {
		t.Errorf("Describe = %+v", d)
	}

	multi := errors.New("checks missing\nThe GitHub mirror is behind.\nnext: gs submit R3   (CI passed)\n  or: gs repo resync-github\ntrailing note")
	d = Describe(multi)
	if d.Message != "checks missing\nThe GitHub mirror is behind.\ntrailing note" {
		t.Errorf("message = %q", d.Message)
	}
	if d.Hint != "gs submit R3   (CI passed)\nor: gs repo resync-github" {
		t.Errorf("hint = %q", d.Hint)
	}
	if d := Describe(errors.New("plain")); d.Hint != "" || d.Code != CodeGeneric {
		t.Errorf("plain error described as %+v", d)
	}
}

func TestWriteJSONIsOneEnvelopeLine(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, &Error{Code: "not_signed_in", Msg: "Not signed in.", Hint: "gs login"}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Errorf("envelope is not one line: %q", buf.String())
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"code": "not_signed_in", "message": "Not signed in.", "hint": "gs login"}
	for k, v := range want {
		if got["error"][k] != v {
			t.Errorf("error.%s = %q; want %q", k, got["error"][k], v)
		}
	}
	// The hint key is always present, so callers can rely on the shape.
	buf.Reset()
	_ = WriteJSON(&buf, errors.New("boom"))
	if !strings.Contains(buf.String(), `"hint":""`) {
		t.Errorf("envelope without a hint dropped the key: %s", buf.String())
	}
}

// A command that created a review before it failed names the review in the
// envelope, beside the inner error's code and hint.
func TestWriteJSONCarriesTheCreatedReview(t *testing.T) {
	type created struct {
		ReviewID string `json:"review_id"`
		URL      string `json:"url"`
	}
	err := fmt.Errorf("push: %w", &WithReview{
		Err:    &Error{Code: "uncommitted_changes", Msg: "the review was created, but pushing it failed", Hint: "gs push"},
		Review: &created{ReviewID: "R7", URL: "https://gs.example/reviews/R7"},
	})
	var buf bytes.Buffer
	if werr := WriteJSON(&buf, err); werr != nil {
		t.Fatal(werr)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Errorf("envelope is not one line: %q", buf.String())
	}
	var got struct {
		Error  Detail  `json:"error"`
		Review created `json:"review"`
	}
	if uerr := json.Unmarshal(buf.Bytes(), &got); uerr != nil {
		t.Fatal(uerr)
	}
	if got.Error.Code != "uncommitted_changes" || got.Error.Hint != "gs push" {
		t.Errorf("error = %+v", got.Error)
	}
	if got.Review.ReviewID != "R7" || got.Review.URL != "https://gs.example/reviews/R7" {
		t.Errorf("review = %+v", got.Review)
	}

	// Without a created review the key is absent.
	buf.Reset()
	_ = WriteJSON(&buf, errors.New("boom"))
	if strings.Contains(buf.String(), `"review"`) {
		t.Errorf("envelope without a review carries one: %s", buf.String())
	}
}

func TestIsReported(t *testing.T) {
	if IsReported(errors.New("x")) {
		t.Error("a plain error is not reported")
	}
	if !IsReported(fmt.Errorf("w: %w", &Error{Reported: true})) {
		t.Error("a wrapped reported error is reported")
	}
}
