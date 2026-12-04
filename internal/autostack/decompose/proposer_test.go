package decompose

import (
	"strings"
	"testing"
)

func TestBuildPromptMentionsInputs(t *testing.T) {
	req := ProposeRequest{
		Intent:  "add rate limiting",
		Changed: []FileChange{{Path: "ratelimit.go", Status: Added}, {Path: "login.go", Status: Modified}},
		Diff:    "diff --git a/login.go b/login.go\n",
	}
	prompt := buildPrompt(req)
	for _, must := range []string{"add rate limiting", "ratelimit.go", "login.go", "\"units\"", "compile"} {
		if !strings.Contains(prompt, must) {
			t.Errorf("prompt missing %q", must)
		}
	}
}

func TestParseCutJSON(t *testing.T) {
	cut, err := parseCutJSON([]byte(`{"units":[{"title":"t","files":["a.go"]}]}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cut.Units) != 1 || cut.Units[0].Files[0] != "a.go" {
		t.Fatalf("bad cut: %+v", cut)
	}
}

func TestParseCutJSONRejectsGarbage(t *testing.T) {
	if _, err := parseCutJSON([]byte("not json")); err == nil {
		t.Error("expected error on garbage")
	}
}
