package main

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// An upload that ended with no answer keeps its folder and says how to find
// out; one the server refused does not.
func TestUnanswered(t *testing.T) {
	for code, err := range map[string]error{
		"rewrite_interrupted": &url.Error{Op: "Post", URL: "https://example.com", Err: context.Canceled},
		"rewrite_answer_lost": &clierr.Error{Code: "rewrite_answer_lost", Msg: "EOF"},
	} {
		got := unanswered(err, "acme/web", "web-rewrite.git")
		if clierr.Code(got) != code || !strings.Contains(got.Error(), "gs repo rewrite-history status acme/web") || !strings.Contains(got.Error(), "web-rewrite.git") {
			t.Errorf("%s: %v", code, got)
		}
	}
	if got := unanswered(&clierr.Error{Code: "refs_moved", Msg: "moved"}, "acme/web", "web-rewrite.git"); got != nil {
		t.Errorf("a refusal: %v", got)
	}
}
