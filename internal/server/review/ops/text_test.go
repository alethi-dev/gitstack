package ops

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckOpText(t *testing.T) {
	for _, tc := range []struct {
		name, op, want string // want: "" for accepted, else the message after "invalid text: "
	}{
		{"plain", `{"op":"comment_created","body":"hello"}`, ""},
		{"unicode", `{"body":"caf\u00e9 \ud83d\ude00 é"}`, ""},
		{"escaped backslash before u0000", `{"body":"C:\\u0000 is a path"}`, ""},
		{"nul in body", `{"op":"comment_created","body":"a\u0000b"}`, "body cannot contain a NUL character"},
		{"uppercase hex", `{"body":"\uDC00"}`, "body is not valid UTF-8"},
		{"nested field", `{"anchor":{"kind":"line","path":"a\u0000"}}`, "anchor.path cannot contain a NUL character"},
		{"in an array", `{"tags":["ok","x\u0000"]}`, "tags[1] cannot contain a NUL character"},
		{"in a key", `{"bo\u0000dy":"x"}`, "a field name cannot contain a NUL character"},
		{"after other fields", `{"a": 1, "b": [true, null], "c" : "\u0000"}`, "c cannot contain a NUL character"},
		{"lone low surrogate", `{"body":"\udc00"}`, "body is not valid UTF-8"},
		{"lone high surrogate", `{"body":"\ud800x"}`, "body is not valid UTF-8"},
		{"high surrogate at the end", `{"body":"\ud800"}`, "body is not valid UTF-8"},
		{"two highs", `{"body":"\ud800\ud800"}`, "body is not valid UTF-8"},
		{"raw invalid bytes", "{\"body\":\"\xff\"}", "the op is not valid UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckOpText([]byte(tc.op))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidText) {
				t.Fatalf("err = %v, want ErrInvalidText", err)
			}
			if got := strings.TrimPrefix(err.Error(), "invalid text: "); got != tc.want {
				t.Errorf("message = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckString(t *testing.T) {
	if err := CheckString("description", "fine, café"); err != nil {
		t.Errorf("refused valid text: %v", err)
	}
	if err := CheckString("description", "a\x00b"); !errors.Is(err, ErrInvalidText) || err.Error() != "invalid text: description cannot contain a NUL character" {
		t.Errorf("NUL: err = %v", err)
	}
	if err := CheckString("description", "a\xffb"); !errors.Is(err, ErrInvalidText) || err.Error() != "invalid text: description is not valid UTF-8" {
		t.Errorf("invalid UTF-8: err = %v", err)
	}
}

// Every op the API takes passes ApplyServerOverrides, which refuses text
// review data cannot store before anything is written.
func TestApplyServerOverridesRefusesNUL(t *testing.T) {
	_, _, err := ApplyServerOverrides([]byte(`{"op":"comment_created","body":"a\u0000b"}`), OverrideArgs{
		AuthorULID: "01HV0000000000000000000AAA",
	})
	if !errors.Is(err, ErrInvalidText) {
		t.Fatalf("err = %v, want ErrInvalidText", err)
	}
	if !strings.Contains(err.Error(), "body cannot contain a NUL character") {
		t.Errorf("message %q does not name the field", err)
	}
}
